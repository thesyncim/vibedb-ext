// Package scalardec implements reusable, bounded, arbitrary-precision decimal
// arithmetic matching PostgreSQL's numeric +, -, *, /, %, and integer division
// semantics (including display-scale preservation and half-away-from-zero
// division rounding).
//
// Warmed Decimal instances reuse all math/big.Int receivers and scratch slices
// to avoid per-operation heap allocations.
package scalardec

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"sync/atomic"

	"github.com/thesyncim/vibedb-ext/filterterm"
)

var (
	// ErrDivisionByZero reports / or % with a numeric zero divisor.
	ErrDivisionByZero = errors.New("scalardec: scalar division by zero")
	// ErrNumericRange reports an exact-decimal workspace exceeding representable bounds.
	ErrNumericRange = errors.New("scalardec: scalar numeric range exceeded")
	// ErrBudget reports an exact-decimal operation exceeding the configured Budget limit.
	ErrBudget = errors.New("scalardec: exact decimal budget exceeded")
)

// DivisionByZeroError records the UTF-8 byte position of the offending operator.
type DivisionByZeroError struct{ Pos int }

func (e *DivisionByZeroError) Error() string {
	return fmt.Sprintf("scalardec: division or modulo by zero at byte %d: %v", e.Pos, ErrDivisionByZero)
}
func (e *DivisionByZeroError) Unwrap() error { return ErrDivisionByZero }
func (e *DivisionByZeroError) Position() int { return e.Pos }

// NumericRangeError reports an exact-decimal operation whose required workspace
// cannot be represented or admitted. It never substitutes float64 or infinity.
type NumericRangeError struct {
	Pos       int
	Operation string
	Requested int64
	Limit     int64
}

func (e *NumericRangeError) Error() string {
	return fmt.Sprintf(
		"scalardec: scalar %s at byte %d needs %d exact-decimal bytes with limit %d: %v",
		e.Operation, e.Pos, e.Requested, e.Limit, ErrNumericRange,
	)
}
func (e *NumericRangeError) Unwrap() error { return ErrNumericRange }
func (e *NumericRangeError) Position() int { return e.Pos }

// BudgetError positions an exact-decimal budget failure at the operator that
// requested the storage.
type BudgetError struct {
	Pos       int
	Operation string
	Err       error
}

func (e *BudgetError) Error() string {
	if e == nil {
		return ErrBudget.Error()
	}
	return fmt.Sprintf("scalardec: scalar %s at byte %d: %v", e.Operation, e.Pos, e.Err)
}
func (e *BudgetError) Unwrap() error {
	if e == nil {
		return ErrBudget
	}
	return e.Err
}
func (e *BudgetError) Position() int {
	if e == nil {
		return 0
	}
	return e.Pos
}

// Budget tracks exact-decimal workspace bytes across operations in one execution.
// A nil *Budget disables byte limiting.
type Budget struct {
	limit int64
	epoch uint64
	used  atomic.Int64
}

// NewBudget creates a Budget bounded to limit bytes.
func NewBudget(limit int64) *Budget {
	b := &Budget{}
	b.Begin(limit)
	return b
}

// Begin starts a new execution epoch with the specified byte limit.
func (b *Budget) Begin(limit int64) {
	if b == nil {
		return
	}
	b.limit = limit
	b.epoch++
	if b.epoch == 0 {
		b.epoch = 1
	}
	b.used.Store(0)
}

// Limit returns the configured byte limit, or 0 when b is nil.
func (b *Budget) Limit() int64 {
	if b == nil {
		return 0
	}
	return b.limit
}

type lease struct {
	epoch    uint64
	reserved int64
}

func (l *lease) reserve(b *Budget, need int64) error {
	if b == nil {
		return nil
	}
	if need < 0 {
		return ErrBudget
	}
	if l.epoch != b.epoch {
		l.epoch = b.epoch
		l.reserved = 0
	}
	if need <= l.reserved {
		return nil
	}
	delta := need - l.reserved
	for {
		used := b.used.Load()
		if delta > b.limit-used {
			return fmt.Errorf("%w: need %d more bytes with %d of %d used", ErrBudget, delta, used, b.limit)
		}
		if b.used.CompareAndSwap(used, used+delta) {
			l.reserved = need
			return nil
		}
	}
}

// Op selects the exact-decimal binary arithmetic operator.
type Op uint8

const (
	Add Op = iota
	Subtract
	Multiply
	Divide
	Modulo
	IntegerDivide
)

func (o Op) String() string {
	switch o {
	case Add:
		return "addition"
	case Subtract:
		return "subtraction"
	case Multiply:
		return "multiplication"
	case Divide, IntegerDivide:
		return "division"
	default:
		return "modulo"
	}
}

const (
	baseBytes              = int64(768)
	numericMinSigDigits    = 16
	numericMaxDisplayScale = 1000
	numericDecDigits       = 4
)

var (
	bigTen            = big.NewInt(10)
	bigOne            = big.NewInt(1)
	bigPow10          [65]big.Int
	scalarDecimalBase = big.NewInt(1_000_000_000_000_000_000)
)

func init() {
	bigPow10[0].SetInt64(1)
	for i := 1; i < len(bigPow10); i++ {
		bigPow10[i].Mul(&bigPow10[i-1], bigTen)
	}
}

// Decimal holds reusable math/big scratch buffers for exact decimal arithmetic.
// It is not safe for concurrent use.
type Decimal struct {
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
	lease      lease
	leftScale  int64
	rightScale int64
}

// Binary evaluates left <op> right at UTF-8 byte offset pos, appending the
// canonical decimal JSON spelling to dst and returning (dst, start, err).
func (d *Decimal) Binary(
	op Op,
	left, right []byte,
	pos int,
	dst []byte,
	budget *Budget,
) ([]byte, int, error) {
	need := baseBytes + 12*int64(len(left)+len(right)+64)
	if err := d.reserve(need, pos, op.String(), budget); err != nil {
		return dst, 0, err
	}
	var err error
	d.leftScale, err = d.parseNumber(&d.a, left)
	if err != nil {
		return dst, 0, d.rangeError(pos, op.String(), math.MaxInt64, budget)
	}
	d.rightScale, err = d.parseNumber(&d.b, right)
	if err != nil {
		return dst, 0, d.rangeError(pos, op.String(), math.MaxInt64, budget)
	}

	if (op == Divide || op == Modulo || op == IntegerDivide) && d.b.Sign() == 0 {
		return dst, 0, &DivisionByZeroError{Pos: pos}
	}
	var scale int64
	switch op {
	case Add, Subtract:
		scale, err = d.addSub(op == Subtract, pos, budget)
	case Multiply:
		scale, err = d.multiply(pos, budget)
	case Divide:
		scale, err = d.divide(pos, budget)
	case Modulo:
		scale, err = d.modulo(pos, budget)
	case IntegerDivide:
		scale, err = d.integerDivide(pos, budget)
	default:
		err = fmt.Errorf("scalardec: invalid scalar arithmetic operation %d", op)
	}
	if err != nil {
		return dst, 0, err
	}
	var dscale int64
	switch op {
	case Add, Subtract, Modulo:
		dscale = max(-min(d.leftScale, 0), -min(d.rightScale, 0))
	case Multiply:
		dscale, err = checkedScale(-min(d.leftScale, 0), -min(d.rightScale, 0))
		if err != nil {
			return dst, 0, d.rangeError(pos, op.String(), math.MaxInt64, budget)
		}
	}
	if scale > -dscale {
		shift := scale + dscale
		if err := d.reserve(baseBytes+8*(digitsUpper(&d.result)+shift+64), pos, op.String(), budget); err != nil {
			return dst, 0, err
		}
		if err := d.mulPow10(&d.result, shift); err != nil {
			return dst, 0, d.rangeError(pos, op.String(), math.MaxInt64, budget)
		}
		scale = -dscale
	}
	start := len(dst)
	dst, err = d.appendNumber(dst, &d.result, scale, pos, op.String(), budget)
	if err != nil {
		return dst[:start], 0, err
	}
	return dst, start, nil
}

func (d *Decimal) parseNumber(dst *big.Int, raw []byte) (int64, error) {
	i := 0
	neg := i < len(raw) && raw[i] == '-'
	if neg {
		i++
	}
	d.parse = d.parse[:0]
	for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
		d.parse = append(d.parse, raw[i])
		i++
	}
	frac := int64(0)
	if i < len(raw) && raw[i] == '.' {
		i++
		for i < len(raw) && raw[i] >= '0' && raw[i] <= '9' {
			d.parse = append(d.parse, raw[i])
			frac++
			i++
		}
	}
	if len(d.parse) == 0 {
		return 0, ErrNumericRange
	}
	lead := 0
	for lead < len(d.parse)-1 && d.parse[lead] == '0' {
		lead++
	}
	digits := d.parse[lead:]
	zero := len(digits) == 1 && digits[0] == '0'
	var exp int64
	if i < len(raw) && (raw[i] == 'e' || raw[i] == 'E') {
		i++
		expNeg := false
		if i < len(raw) && (raw[i] == '+' || raw[i] == '-') {
			expNeg = raw[i] == '-'
			i++
		}
		for i < len(raw) && raw[i] == '0' {
			i++
		}
		if len(raw)-i > 18 {
			if zero && !expNeg {
				dst.SetInt64(0)
				return 0, nil
			}
			return 0, ErrNumericRange
		}
		for ; i < len(raw); i++ {
			if raw[i] < '0' || raw[i] > '9' {
				return 0, ErrNumericRange
			}
			exp = exp*10 + int64(raw[i]-'0')
		}
		if expNeg {
			exp = -exp
		}
	}
	if zero {
		dst.SetInt64(0)
	} else {
		d.parseBigDigits(dst, digits)
		if neg {
			dst.Neg(dst)
		}
	}
	return checkedScale(exp, -frac)
}

func (d *Decimal) parseBigDigits(dst *big.Int, digits []byte) {
	first := true
	for len(digits) != 0 {
		width := min(len(digits), 18)
		var value, base uint64
		base = 1
		for _, digit := range digits[:width] {
			value = value*10 + uint64(digit-'0')
			base *= 10
		}
		if first {
			dst.SetUint64(value)
			first = false
		} else {
			d.chunk.SetUint64(base)
			dst.Mul(dst, &d.chunk)
			d.chunk.SetUint64(value)
			dst.Add(dst, &d.chunk)
		}
		digits = digits[width:]
	}
}

func checkedScale(a, b int64) (int64, error) {
	value, ok := filterterm.AddInt64(a, b)
	if !ok {
		return 0, ErrNumericRange
	}
	return value, nil
}

func (d *Decimal) alignOperands(pos int, op string, budget *Budget) (int64, error) {
	scale := min(d.leftScale, d.rightScale)
	leftShift, rightShift := d.leftScale-scale, d.rightScale-scale
	need, ok := alignedNeed(&d.a, &d.b, leftShift, rightShift)
	if !ok {
		return 0, d.rangeError(pos, op, math.MaxInt64, budget)
	}
	if err := d.reserve(need, pos, op, budget); err != nil {
		return 0, err
	}
	d.left.Set(&d.a)
	d.right.Set(&d.b)
	if err := d.mulPow10(&d.left, leftShift); err != nil {
		return 0, d.rangeError(pos, op, need, budget)
	}
	if err := d.mulPow10(&d.right, rightShift); err != nil {
		return 0, d.rangeError(pos, op, need, budget)
	}
	return scale, nil
}

func (d *Decimal) addSub(subtract bool, pos int, budget *Budget) (int64, error) {
	scale, err := d.alignOperands(pos, "addition", budget)
	if err != nil {
		return 0, err
	}
	if subtract {
		d.result.Sub(&d.left, &d.right)
	} else {
		d.result.Add(&d.left, &d.right)
	}
	return scale, nil
}

func alignedNeed(a, b *big.Int, leftShift, rightShift int64) (int64, bool) {
	if leftShift < 0 || rightShift < 0 || leftShift > math.MaxInt32 || rightShift > math.MaxInt32 {
		return 0, false
	}
	digits := digitsUpper(a) + digitsUpper(b)
	if digits > math.MaxInt64-leftShift-rightShift-256 {
		return 0, false
	}
	return baseBytes + 8*(digits+leftShift+rightShift+256), true
}

func digitsUpper(value *big.Int) int64 {
	b := int64(value.BitLen())
	if b == 0 {
		return 1
	}
	return (b*1233)/4096 + 1
}

func (d *Decimal) multiply(pos int, budget *Budget) (int64, error) {
	scale, err := checkedScale(d.leftScale, d.rightScale)
	if err != nil {
		return 0, d.rangeError(pos, "multiplication", math.MaxInt64, budget)
	}
	need := baseBytes + 8*int64((d.a.BitLen()+d.b.BitLen())/3+256)
	if err := d.reserve(need, pos, "multiplication", budget); err != nil {
		return 0, err
	}
	d.result.Mul(&d.a, &d.b)
	return scale, nil
}

func (d *Decimal) modulo(pos int, budget *Budget) (int64, error) {
	scale, err := d.alignOperands(pos, "modulo", budget)
	if err != nil {
		return 0, err
	}
	// Rem discards the quotient buffer. Keep it in the same scratch that
	// division uses for rounding, preserving truncation toward zero.
	d.aux.QuoRem(&d.left, &d.right, &d.result)
	return scale, nil
}

func (d *Decimal) integerDivide(pos int, budget *Budget) (int64, error) {
	if _, err := d.alignOperands(pos, "division", budget); err != nil {
		return 0, err
	}
	d.result.QuoRem(&d.left, &d.right, &d.rem)
	return 0, nil
}

func (d *Decimal) divide(pos int, budget *Budget) (int64, error) {
	rscale := d.selectDivScale()
	k, err := checkedScale(d.leftScale, -d.rightScale)
	if err == nil {
		k, err = checkedScale(k, rscale)
	}
	if err != nil || k > math.MaxInt32 || k < -math.MaxInt32 {
		return 0, d.rangeError(pos, "division", math.MaxInt64, budget)
	}
	need := baseBytes + 8*(digitsUpper(&d.a)+digitsUpper(&d.b)+int64(filterterm.AbsInt64(k))+256)
	if err := d.reserve(need, pos, "division", budget); err != nil {
		return 0, err
	}
	sign := d.a.Sign() * d.b.Sign()
	d.left.Abs(&d.a)
	d.den.Abs(&d.b)
	if k >= 0 {
		if err := d.mulPow10(&d.left, k); err != nil {
			return 0, d.rangeError(pos, "division", need, budget)
		}
	} else if err := d.mulPow10(&d.den, -k); err != nil {
		return 0, d.rangeError(pos, "division", need, budget)
	}
	d.result.QuoRem(&d.left, &d.den, &d.rem)
	d.aux.Lsh(&d.rem, 1)
	if d.aux.Cmp(&d.den) >= 0 {
		d.result.Add(&d.result, bigOne)
	}
	if sign < 0 {
		d.result.Neg(&d.result)
	}
	return -rscale, nil
}

func (d *Decimal) selectDivScale() int64 {
	weight1, first1 := d.nbaseLead(&d.a, d.leftScale)
	weight2, first2 := d.nbaseLead(&d.b, d.rightScale)
	qweight := weight1 - weight2
	if first1 <= first2 {
		qweight--
	}
	rscale := numericMinSigDigits - qweight*numericDecDigits
	rscale = max(rscale, -min(d.leftScale, 0), -min(d.rightScale, 0), 0)
	return min(rscale, numericMaxDisplayScale)
}

func (d *Decimal) nbaseLead(v *big.Int, scale int64) (int64, int64) {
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

func (d *Decimal) splitBigDecimal(value *big.Int) []uint64 {
	d.chunks = d.chunks[:0]
	d.tmp.Abs(value)
	for d.tmp.Sign() != 0 {
		d.tmp.QuoRem(&d.tmp, scalarDecimalBase, &d.rem)
		d.chunks = append(d.chunks, d.rem.Uint64())
	}
	return d.chunks
}

func (d *Decimal) mulPow10(value *big.Int, shift int64) error {
	if shift < 0 || shift > math.MaxInt32 {
		return ErrNumericRange
	}
	if shift == 0 || value.Sign() == 0 {
		return nil
	}
	for shift > 0 {
		step := min(shift, int64(len(bigPow10)-1))
		d.pow.Mul(value, &bigPow10[step])
		value.Set(&d.pow)
		shift -= step
	}
	return nil
}

func (d *Decimal) appendNumber(
	dst []byte,
	coefficient *big.Int,
	scale int64,
	pos int,
	operation string,
	budget *Budget,
) ([]byte, error) {
	if coefficient.Sign() == 0 {
		dst = append(dst, '0')
		if scale < 0 && scale >= -numericMaxDisplayScale-1 {
			dst = append(dst, '.')
			for range -scale {
				dst = append(dst, '0')
			}
		}
		return dst, nil
	}
	d.digits = d.appendBigDecimal(d.digits[:0], coefficient)
	negative := d.digits[0] == '-'
	magnitude := d.digits
	if negative {
		magnitude = magnitude[1:]
	}
	exponent, ok := filterterm.AddInt64(scale, int64(len(magnitude)-1))
	if !ok {
		return dst, d.rangeError(pos, operation, math.MaxInt64, budget)
	}
	if negative {
		dst = append(dst, '-')
	}
	dst = append(dst, magnitude[0])
	if len(magnitude) > 1 {
		dst = append(dst, '.')
		dst = append(dst, magnitude[1:]...)
	}
	if exponent != 0 {
		dst = append(dst, 'e')
		dst = strconv.AppendInt(dst, exponent, 10)
	}
	return dst, nil
}

func (d *Decimal) appendBigDecimal(dst []byte, value *big.Int) []byte {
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

func (d *Decimal) reserve(need int64, pos int, operation string, budget *Budget) error {
	if need < 0 {
		return d.rangeError(pos, operation, math.MaxInt64, budget)
	}
	if err := d.lease.reserve(budget, need); err != nil {
		return &BudgetError{Pos: pos, Operation: operation, Err: err}
	}
	return nil
}

func (d *Decimal) rangeError(pos int, operation string, requested int64, budget *Budget) error {
	return &NumericRangeError{Pos: pos, Operation: operation, Requested: requested, Limit: budget.Limit()}
}
