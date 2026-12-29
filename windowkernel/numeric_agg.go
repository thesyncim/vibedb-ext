package windowkernel

import (
	"errors"
	"math"
	"math/big"
	"strconv"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibedb-ext/qcell"
	"github.com/thesyncim/vibeexpr/pginput"
	"github.com/thesyncim/vibejson/x/byteview"
)

const (
	aggregateAccBaseBytes  int64 = 512
	scalarDecimalBaseBytes int64 = 768
	maxFixedAggregateJSON  int64 = 4096
	numericMinSigDigits    int64 = 16
	numericMaxDisplayScale int64 = 1000
	numericDecDigits       int64 = 4
)

var (
	aggregateBigTen   = big.NewInt(10)
	aggregateBigOne   = big.NewInt(1)
	aggregateBigPow10 [65]big.Int
	scalarDecBase     = big.NewInt(1_000_000_000_000_000_000)

	ErrFloat8Overflow     = errors.New("value out of range: overflow")
	ErrScalarNumericRange = errors.New("windowkernel: scalar numeric range exceeded")
)

func init() {
	aggregateBigPow10[0].SetInt64(1)
	for i := 1; i < len(aggregateBigPow10); i++ {
		aggregateBigPow10[i].Mul(&aggregateBigPow10[i-1], aggregateBigTen)
	}
}

type decimalSum struct {
	set        bool
	big        bool
	smallCoeff int64
	smallScale int64
	coeff      big.Int
	scale      big.Int
	termCoeff  big.Int
	termScale  big.Int
	pow        big.Int
	tmp        big.Int
	rem        big.Int
	aux        big.Int
	exp        big.Int
	parse      []byte
	digits     int
}

func (s *decimalSum) Reset() {
	s.set = false
	s.big = false
	s.smallCoeff = 0
	s.smallScale = 0
	s.coeff.SetInt64(0)
	s.scale.SetInt64(0)
	s.digits = 0
	s.parse = s.parse[:0]
}

type numberAcc struct {
	n   int
	sum decimalSum
}

func (a *numberAcc) Reset() {
	a.n = 0
	a.sum.Reset()
}

type sqlScalarDecimal struct {
	a, b       big.Int
	left       big.Int
	right      big.Int
	result     big.Int
	den        big.Int
	rem        big.Int
	aux        big.Int
	tmp        big.Int
	pow        big.Int
	chunk      big.Int
	digits     []byte
	parse      []byte
	chunks     []uint64
	lease      qcell.AggregateLease
	leftScale  int64
	rightScale int64
}

func numericDisplayScale(raw []byte) int32 { return pginput.NumericScale(raw) }

func scalarDisplayScale(value qcell.Scalar) int32 {
	if len(value.Num) == 0 {
		return 0
	}
	return numericDisplayScale(value.Num)
}

func scalarFloat8(value qcell.Scalar) (float64, error) {
	if value.IsInt {
		return float64(value.Ival), nil
	}
	f, err := strconv.ParseFloat(byteview.String(value.Num), 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, err
	}
	return f, nil
}

func scalarDecimalDigitsUpper(value *big.Int) int64 {
	b := int64(value.BitLen())
	if b == 0 {
		return 1
	}
	return (b*1233)/4096 + 1
}

func (d *sqlScalarDecimal) mulPow10(value *big.Int, shift int64) error {
	if shift < 0 || shift > math.MaxInt32 {
		return ErrScalarNumericRange
	}
	if shift == 0 || value.Sign() == 0 {
		return nil
	}
	for shift > 0 {
		step := min(shift, int64(len(aggregateBigPow10)-1))
		d.pow.Mul(value, &aggregateBigPow10[step])
		value.Set(&d.pow)
		shift -= step
	}
	return nil
}

func (d *sqlScalarDecimal) splitBigDecimal(value *big.Int) []uint64 {
	d.chunks = d.chunks[:0]
	d.tmp.Abs(value)
	for d.tmp.Sign() != 0 {
		d.tmp.QuoRem(&d.tmp, scalarDecBase, &d.rem)
		d.chunks = append(d.chunks, d.rem.Uint64())
	}
	return d.chunks
}

func (d *sqlScalarDecimal) appendBigDecimal(dst []byte, value *big.Int) []byte {
	negative := value.Sign() < 0
	chunks := d.splitBigDecimal(value)
	if negative {
		dst = append(dst, '-')
	}
	if len(chunks) == 0 {
		return append(dst, '0')
	}
	dst = strconv.AppendUint(dst, chunks[len(chunks)-1], 10)
	for index := len(chunks) - 2; index >= 0; index-- {
		v := chunks[index]
		start := len(dst)
		dst = append(dst, "000000000000000000"...)
		for pos := start + 17; pos >= start; pos-- {
			dst[pos] = byte(v%10) + '0'
			v /= 10
		}
	}
	return dst
}

func (d *sqlScalarDecimal) loadAggregateSum(
	smallCoeff, smallScale int64,
	sum *decimalSum,
	dscale int32,
	lease *qcell.AggregateLease,
	budget *qcell.AggregateBudget,
) error {
	scale := smallScale
	switch {
	case sum == nil:
		d.a.SetInt64(smallCoeff)
	case !sum.big:
		d.a.SetInt64(sum.smallCoeff)
		scale = sum.smallScale
	default:
		if !sum.scale.IsInt64() {
			return budget.BudgetError(math.MaxInt64)
		}
		d.a.Set(&sum.coeff)
		scale = sum.scale.Int64()
	}
	if dscale > 0 && scale > -int64(dscale) {
		shift := scale + int64(dscale)
		need := aggregateAccBaseBytes + 8*(scalarDecimalDigitsUpper(&d.a)+shift+64)
		if err := lease.Reserve(budget, need); err != nil {
			return err
		}
		if err := d.mulPow10(&d.a, shift); err != nil {
			return budget.BudgetError(math.MaxInt64)
		}
		scale = -int64(dscale)
	}
	for scale < -int64(dscale) && d.a.Sign() != 0 {
		step := min(-int64(dscale)-scale, int64(len(aggregateBigPow10)-1))
		d.pow.QuoRem(&d.a, &aggregateBigPow10[step], &d.rem)
		if d.rem.Sign() != 0 {
			break
		}
		d.a.Set(&d.pow)
		scale += step
	}
	if d.a.Sign() == 0 && scale < -int64(dscale) {
		scale = -int64(dscale)
	}
	d.leftScale = scale
	return nil
}

func (d *sqlScalarDecimal) nbaseLead(v *big.Int, scale int64) (int64, int64) {
	if v.Sign() == 0 {
		return 0, 0
	}
	d.digits = d.appendBigDecimal(d.digits[:0], v)
	mag := d.digits
	if mag[0] == '-' {
		mag = mag[1:]
	}
	e := scale + int64(len(mag)) - 1
	weight := e / numericDecDigits
	if e < 0 && e%numericDecDigits != 0 {
		weight--
	}
	width := e - weight*numericDecDigits + 1
	var first int64
	for i := int64(0); i < width; i++ {
		first *= 10
		if i < int64(len(mag)) {
			first += int64(mag[i] - '0')
		}
	}
	return weight, first
}

func (d *sqlScalarDecimal) selectDivScale() int64 {
	w1, f1 := d.nbaseLead(&d.a, d.leftScale)
	w2, f2 := d.nbaseLead(&d.b, d.rightScale)
	qw := w1 - w2
	if f1 <= f2 {
		qw--
	}
	rs := numericMinSigDigits - qw*numericDecDigits
	rs = max(rs, -min(d.leftScale, 0), -min(d.rightScale, 0), 0)
	return min(rs, numericMaxDisplayScale)
}

func (d *sqlScalarDecimal) divide(_ int, budget *qcell.AggregateBudget) (int64, error) {
	rscale := d.selectDivScale()
	k, ok := filterterm.AddInt64(d.leftScale, -d.rightScale)
	if ok {
		k, ok = filterterm.AddInt64(k, rscale)
	}
	if !ok || k > math.MaxInt32 || k < -math.MaxInt32 {
		return 0, ErrScalarNumericRange
	}
	need := scalarDecimalBaseBytes + 8*(scalarDecimalDigitsUpper(&d.a)+scalarDecimalDigitsUpper(&d.b)+int64(filterterm.AbsInt64(k))+256)
	if err := d.lease.Reserve(budget, need); err != nil {
		return 0, err
	}
	sign := d.a.Sign() * d.b.Sign()
	d.left.Abs(&d.a)
	d.den.Abs(&d.b)
	if k >= 0 {
		if err := d.mulPow10(&d.left, k); err != nil {
			return 0, ErrScalarNumericRange
		}
	} else if err := d.mulPow10(&d.den, -k); err != nil {
		return 0, ErrScalarNumericRange
	}
	d.result.QuoRem(&d.left, &d.den, &d.rem)
	d.aux.Lsh(&d.rem, 1)
	if d.aux.Cmp(&d.den) >= 0 {
		d.result.Add(&d.result, aggregateBigOne)
	}
	if sign < 0 {
		d.result.Neg(&d.result)
	}
	return -rscale, nil
}

func (d *sqlScalarDecimal) average(count int, budget *qcell.AggregateBudget) (int64, error) {
	d.b.SetInt64(int64(count))
	d.rightScale = 0
	return d.divide(0, budget)
}

func (d *sqlScalarDecimal) aggregateNumberLen(coefficient *big.Int, scale int64) (int64, bool) {
	d.digits = d.appendBigDecimal(d.digits[:0], coefficient)
	negative := d.digits[0] == '-'
	digits := len(d.digits)
	if negative {
		digits--
	}
	if width, fixed := fixedJSONWidth(digits, negative, scale); fixed {
		return width, true
	}
	return int64(len(d.digits) + 24), false
}

func (d *sqlScalarDecimal) appendAggregateNumber(dst []byte, scale int64, fixed bool) []byte {
	start := len(dst)
	dst = append(dst, d.digits...)
	if fixed {
		return finishFixedJSON(dst, start, scale)
	}
	magnitude := start
	if dst[magnitude] == '-' {
		magnitude++
	}
	for scale >= 0 && len(dst)-magnitude > 1 && dst[len(dst)-1] == '0' {
		dst = dst[:len(dst)-1]
		scale++
	}
	if scale != 0 {
		dst = append(dst, 'e')
		dst = strconv.AppendInt(dst, scale, 10)
	}
	return dst
}

func (d *sqlScalarDecimal) float64Value(coefficient *big.Int, scale int64) (float64, error) {
	d.digits = d.appendBigDecimal(d.digits[:0], coefficient)
	if scale != 0 {
		d.digits = append(d.digits, 'e')
		d.digits = strconv.AppendInt(d.digits, scale, 10)
	}
	f, err := strconv.ParseFloat(byteview.String(d.digits), 64)
	if err != nil && !math.IsInf(f, 0) && f != 0 {
		return 0, err
	}
	return f, nil
}

func aggregateNumberInt64(coefficient *big.Int, scale int64) (int64, bool) {
	if scale < 0 || !coefficient.IsInt64() {
		return 0, false
	}
	return multiplyPow10Int64(coefficient.Int64(), scale)
}

func (d *sqlScalarDecimal) appendWideExponentSum(dst []byte, sum *decimalSum, lease *qcell.AggregateLease, budget *qcell.AggregateBudget) ([]byte, error) {
	d.digits = d.appendBigDecimal(d.digits[:0], &sum.coeff)
	trailing := 0
	for len(d.digits)-trailing > 1 && d.digits[len(d.digits)-1-trailing] == '0' {
		trailing++
	}
	digits := d.digits[:len(d.digits)-trailing]
	d.aux.SetInt64(int64(trailing))
	d.aux.Add(&d.aux, &sum.scale)
	width := int64(len(digits)) + 2 + int64(d.aux.BitLen()/3) + 2
	if err := lease.Reserve(budget, int64(len(dst))+width); err != nil {
		return dst, err
	}
	dst = append(dst, digits...)
	dst = append(dst, 'e')
	return d.aux.Append(dst, 10), nil
}

func ensureSliceCap[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}

func fillCtrlEmptyBytes(ctrl []byte) {
	for i := range ctrl {
		ctrl[i] = 0x80
	}
}

func nextPow2Deque(n int) int {
	p := 1
	for p < n {
		p <<= 1
	}
	return p
}
