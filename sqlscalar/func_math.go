package sqlscalar

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"strconv"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibeexpr/pginput"
	"github.com/thesyncim/vibeexpr/sqldecimal"
)

func (r *State) requireNumberPair(name string, argIdx []int32) (float64, float64, error) {
	if len(argIdx) != 2 {
		return 0, 0, fmt.Errorf("%w: %s requires 2 arguments", ErrScalarType, name)
	}
	a, err := requireNumberArg(name, r.Values[argIdx[0]])
	if err != nil {
		return 0, 0, err
	}
	b, err := requireNumberArg(name, r.Values[argIdx[1]])
	return a, b, err
}

func finiteFloatResult(arena *[]byte, res float64) (ScalarValue, error) {
	if math.IsNaN(res) || math.IsInf(res, 0) {
		return ScalarValue{}, ErrScalarNumericRange
	}
	return ScalarValue{Value: arenaFloatScalar(arena, res)}, nil
}

type scalarMathDomainError struct {
	code string
	msg  string
}

func (e *scalarMathDomainError) Error() string    { return e.msg }
func (e *scalarMathDomainError) SQLState() string { return e.code }
func (e *scalarMathDomainError) Unwrap() error    { return ErrScalarNumericRange }

var (
	errZeroNegPower    = &scalarMathDomainError{code: "2201F", msg: "zero raised to a negative power is undefined"}
	errLogOfZero       = &scalarMathDomainError{code: "2201E", msg: "cannot take logarithm of zero"}
	errLogOfNegative   = &scalarMathDomainError{code: "2201E", msg: "cannot take logarithm of a negative number"}
	errInputOutOfRange = &scalarMathDomainError{code: "22003", msg: "input is out of range"}
	errValueOverflow   = &scalarMathDomainError{code: "22003", msg: "value out of range: overflow"}
	errValueUnderflow  = &scalarMathDomainError{code: "22003", msg: "value out of range: underflow"}
)

func (r *State) requireFloatArg(name string, argIdx []int32) (float64, error) {
	if len(argIdx) != 1 {
		return 0, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
	}
	v := r.Values[argIdx[0]].Value
	f, ok := scalarFloat64(v)
	if !ok {
		return 0, &ScalarTypeError{Operation: name, Left: valueTypeOfScalar(v), Right: TypeAny}
	}
	return f, nil
}

func pgFloatResult(arena *[]byte, res float64) ScalarValue {
	return pgFloatTypedResult(arena, res, false)
}

func pgFloatTypedResult(arena *[]byte, res float64, isFloat4 bool) ScalarValue {
	start := len(*arena)
	if isFloat4 {
		*arena = pginput.AppendFloat4(*arena, float32(res))
	} else {
		*arena = pginput.AppendFloat8(*arena, res)
	}
	raw := (*arena)[start:len(*arena):len(*arena)]
	return ScalarValue{Value: Scalar{Kind: KindNumber, Num: raw, Raw: raw}}
}

func (r *State) isFloatScalarArg(idx int32) bool {
	return r.Nodes[idx].SQLType.IsFloat() || isNonFiniteFloat(r.Values[idx].Value)
}

func (r *State) requireMathScalarArg(name string, argIdx []int32) (float64, bool, error) {
	if r.isFloatScalarArg(argIdx[0]) {
		n, err := r.requireFloatArg(name, argIdx)
		return n, true, err
	}
	n, err := r.requireOneNumber(name, argIdx)
	return n, false, err
}

func (r *State) evalMathFunc(
	name string,
	argIdx []int32,
	argc int,
	arena *[]byte,
) (ScalarValue, error) {
	switch name {
	case "ceil", "ceiling", "floor", "round", "trunc":
		return r.evalMathRounding(name, argIdx, argc, arena)
	case "power", "pow":
		return r.evalMathPower(name, argIdx, argc, arena)
	case "sqrt":
		n, isFloat, err := r.requireMathScalarArg(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		if isFloat && math.IsNaN(n) {
			return pgFloatResult(arena, math.NaN()), nil
		}
		if n < 0 {
			return ScalarValue{}, errInputOutOfRange
		}
		if isFloat && math.IsInf(n, 1) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		return ScalarValue{Value: arenaFloatScalar(arena, math.Sqrt(n))}, nil
	case "gcd", "lcm":
		return r.evalMathGCDLCM(name, argIdx, argc, arena)
	case "mod":
		return r.evalMathMod(name, argIdx, argc, arena)
	case "sign":
		return r.evalMathSign(name, argIdx, argc, arena)
	case "ln", "log", "log10":
		return r.evalMathLog(name, argIdx, argc, arena)
	case "exp", "sinh", "cosh", "tanh", "asinh", "acosh", "atanh",
		"gamma", "lgamma", "erf", "erfc":
		return r.evalMathHyperbolicSpecial(name, argIdx, arena)
	case "sind", "cosd", "tand", "asind", "acosd", "atand":
		return r.evalMathDegTrig(name, argIdx, arena)
	case "atan2d":
		if argc != 2 {
			return ScalarValue{}, fmt.Errorf("%w: atan2d requires 2 arguments", ErrScalarType)
		}
		y, okY := scalarFloat64(r.Values[argIdx[0]].Value)
		x, okX := scalarFloat64(r.Values[argIdx[1]].Value)
		if !okY || !okX {
			return ScalarValue{}, fmt.Errorf("%w: atan2d requires numeric arguments", ErrScalarType)
		}
		return pgFloatResult(arena, math.Atan2(y, x)*180/math.Pi), nil
	default:
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}
}

func (r *State) evalMathRounding(name string, argIdx []int32, argc int, arena *[]byte) (ScalarValue, error) {
	hasScale := name == "round" || name == "trunc"
	if hasScale && argc == 2 {
		if !r.isFloatScalarArg(argIdx[0]) {
			arg0, arg1 := r.Values[argIdx[0]], r.Values[argIdx[1]]
			if arg0.Value.Kind != KindNumber || arg1.Value.Kind != KindNumber {
				return ScalarValue{}, fmt.Errorf("%w: %s requires numeric arguments", ErrScalarType, name)
			}
			sc, ok := scalarInt64(arg1.Value)
			if !ok {
				f, okF := scalarFloat64(arg1.Value)
				if !okF {
					return ScalarValue{}, fmt.Errorf("%w: %s requires numeric arguments", ErrScalarType, name)
				}
				if math.IsNaN(f) {
					return ScalarValue{}, ErrScalarNumericRange
				}
				if f >= float64(math.MaxInt64) {
					return arg0, nil
				}
				if f <= float64(math.MinInt64) {
					return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: 0}}, nil
				}
				sc = int64(math.Trunc(f))
			}
			var numBuf [24]byte
			raw := scalarIntNum(arg0.Value, &numBuf)
			val, unchanged, err := r.Decimal.roundOrTruncNumeric(raw, sc, name == "round", arena)
			if err != nil {
				return ScalarValue{}, err
			}
			if unchanged {
				return arg0, nil
			}
			return ScalarValue{Value: val}, nil
		}
		n, scale, err := r.requireNumberPair(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		res, err := roundOrTruncScale(n, scale, name == "round")
		if err != nil {
			return ScalarValue{}, err
		}
		return ScalarValue{Value: arenaFloatScalar(arena, res)}, nil
	}
	if argc == 1 {
		if arg0 := r.Values[argIdx[0]]; arg0.Value.Kind == KindNumber && arg0.Value.IsInt {
			return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: arg0.Value.IVal}}, nil
		}
	} else if hasScale {
		return ScalarValue{}, fmt.Errorf("%w: %s takes 1 or 2 arguments", ErrScalarType, name)
	}
	n, isFloat, err := r.requireMathScalarArg(name, argIdx)
	if err != nil {
		return ScalarValue{}, err
	}
	if isFloat && (math.IsNaN(n) || math.IsInf(n, 0)) {
		return pgFloatResult(arena, n), nil
	}
	switch name {
	case "floor":
		n = math.Floor(n)
	case "round":
		if isFloat {
			n = math.RoundToEven(n)
		} else {
			n = math.Round(n)
		}
	case "trunc":
		n = math.Trunc(n)
	default:
		n = math.Ceil(n)
	}
	return ScalarValue{Value: arenaFloatScalar(arena, n)}, nil
}

func (r *State) evalMathPower(name string, argIdx []int32, argc int, arena *[]byte) (ScalarValue, error) {
	if argc != 2 {
		return ScalarValue{}, fmt.Errorf("%w: %s requires 2 arguments", ErrScalarType, name)
	}
	a, okA := scalarFloat64(r.Values[argIdx[0]].Value)
	b, okB := scalarFloat64(r.Values[argIdx[1]].Value)
	if !okA || !okB {
		return ScalarValue{}, fmt.Errorf("%w: %s requires numeric arguments", ErrScalarType, name)
	}
	if a == 1 || b == 0 {
		return pgFloatResult(arena, 1), nil
	}
	if math.IsNaN(a) || math.IsNaN(b) {
		return pgFloatResult(arena, math.NaN()), nil
	}
	if a == 0 && b < 0 {
		return ScalarValue{}, errZeroNegPower
	}
	if math.IsInf(b, 0) {
		if a == -1 {
			return pgFloatResult(arena, 1), nil
		}
		if (math.Abs(a) < 1) == math.IsInf(b, 1) {
			return pgFloatResult(arena, 0), nil
		}
		return pgFloatResult(arena, math.Inf(1)), nil
	}
	res := math.Pow(a, b)
	if math.IsNaN(res) || (math.IsInf(res, 0) && !math.IsInf(a, 0)) {
		return ScalarValue{}, ErrScalarNumericRange
	}
	return pgFloatResult(arena, res), nil
}

func (r *State) evalMathGCDLCM(name string, argIdx []int32, argc int, arena *[]byte) (ScalarValue, error) {
	if argc != 2 {
		return ScalarValue{}, fmt.Errorf("%w: %s requires 2 arguments", ErrScalarType, name)
	}
	a, okA := scalarInt64(r.Values[argIdx[0]].Value)
	b, okB := scalarInt64(r.Values[argIdx[1]].Value)
	if !okA || !okB {
		return ScalarValue{}, fmt.Errorf("%w: %s requires integer arguments", ErrScalarType, name)
	}
	isInt8 := r.Nodes[argIdx[0]].SQLType == sqlast.SQLTypeInt8 || r.Nodes[argIdx[1]].SQLType == sqlast.SQLTypeInt8 ||
		a > math.MaxInt32 || a < math.MinInt32 || b > math.MaxInt32 || b < math.MinInt32
	errType, maxPos, minNeg := sqlast.SQLTypeInt4, uint64(math.MaxInt32), int64(math.MinInt32)
	if isInt8 {
		errType, maxPos, minNeg = sqlast.SQLTypeInt8, math.MaxInt64, math.MinInt64
	}
	absU64 := func(x int64) uint64 {
		if x < 0 {
			return uint64(-(x + 1)) + 1
		}
		return uint64(x)
	}
	if name == "gcd" && ((a == minNeg && (b == 0 || b == minNeg)) || (b == minNeg && a == 0)) {
		return ScalarValue{}, &ScalarIntegerRangeError{Type: errType}
	}
	if name == "lcm" && (a == 0 || b == 0) {
		return ScalarValue{Value: arenaIntScalar(arena, 0)}, nil
	}
	ua, ub := absU64(a), absU64(b)
	u, v := ua, ub
	for v != 0 {
		u, v = v, u%v
	}
	if name == "gcd" {
		if u > maxPos {
			return ScalarValue{}, &ScalarIntegerRangeError{Type: errType}
		}
		return ScalarValue{Value: arenaIntScalar(arena, int64(u))}, nil
	}
	q := ua / u
	if q > maxPos/ub {
		return ScalarValue{}, &ScalarIntegerRangeError{Type: errType}
	}
	return ScalarValue{Value: arenaIntScalar(arena, int64(q*ub))}, nil
}

func (r *State) evalMathMod(name string, argIdx []int32, argc int, arena *[]byte) (ScalarValue, error) {
	if argc != 2 {
		return ScalarValue{}, fmt.Errorf("%w: mod requires 2 arguments", ErrScalarType)
	}
	arg0, arg1 := r.Values[argIdx[0]], r.Values[argIdx[1]]
	if arg0.Value.Kind == KindNumber && arg0.Value.IsInt && arg1.Value.Kind == KindNumber && arg1.Value.IsInt {
		if arg1.Value.IVal == 0 {
			return ScalarValue{}, ErrScalarDivisionByZero
		}
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: arg0.Value.IVal % arg1.Value.IVal}}, nil
	}
	a, b, err := r.requireNumberPair(name, argIdx)
	if err != nil {
		return ScalarValue{}, err
	}
	if b == 0 {
		return ScalarValue{}, ErrScalarDivisionByZero
	}
	return finiteFloatResult(arena, math.Mod(a, b))
}

func (r *State) evalMathSign(name string, argIdx []int32, argc int, arena *[]byte) (ScalarValue, error) {
	if argc == 1 {
		if arg0 := r.Values[argIdx[0]]; arg0.Value.Kind == KindNumber && arg0.Value.IsInt {
			return ScalarValue{Value: arenaIntScalar(arena, int64(cmp.Compare(arg0.Value.IVal, 0)))}, nil
		}
	}
	n, isFloat, err := r.requireMathScalarArg(name, argIdx)
	if err != nil {
		return ScalarValue{}, err
	}
	if isFloat && math.IsNaN(n) {
		return pgFloatResult(arena, math.NaN()), nil
	}
	return ScalarValue{Value: arenaIntScalar(arena, int64(cmp.Compare(n, 0)))}, nil
}

func (r *State) evalMathLog(name string, argIdx []int32, argc int, arena *[]byte) (ScalarValue, error) {
	if argc == 1 {
		n, isFloat, err := r.requireMathScalarArg(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		if isFloat && math.IsNaN(n) {
			return pgFloatResult(arena, math.NaN()), nil
		}
		if n == 0 {
			return ScalarValue{}, errLogOfZero
		}
		if n < 0 {
			return ScalarValue{}, errLogOfNegative
		}
		if isFloat && math.IsInf(n, 1) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		if name == "ln" {
			return finiteFloatResult(arena, math.Log(n))
		}
		return finiteFloatResult(arena, math.Log10(n))
	}
	if argc == 2 && name == "log" {
		base, val, err := r.requireNumberPair(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		if base == 0 || val == 0 {
			return ScalarValue{}, errLogOfZero
		}
		if base < 0 || val < 0 {
			return ScalarValue{}, errLogOfNegative
		}
		if base == 1 {
			return ScalarValue{}, ErrScalarNumericRange
		}
		return finiteFloatResult(arena, math.Log(val)/math.Log(base))
	}
	return ScalarValue{}, fmt.Errorf("%w: %s invalid argument count", ErrScalarType, name)
}

func (r *State) evalMathHyperbolicSpecial(name string, argIdx []int32, arena *[]byte) (ScalarValue, error) {
	n, err := r.requireFloatArg(name, argIdx)
	if err != nil {
		return ScalarValue{}, err
	}
	if math.IsNaN(n) {
		return pgFloatResult(arena, math.NaN()), nil
	}
	var res float64
	switch name {
	case "exp":
		if math.IsInf(n, 1) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		if math.IsInf(n, -1) {
			return pgFloatResult(arena, 0), nil
		}
		if res = math.Exp(n); res == 0 {
			return ScalarValue{}, errValueUnderflow
		}
	case "sinh", "asinh":
		if math.IsInf(n, 0) {
			return pgFloatResult(arena, n), nil
		}
		if name == "sinh" {
			res = math.Sinh(n)
		} else {
			res = math.Asinh(n)
		}
	case "cosh":
		if math.IsInf(n, 0) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		res = math.Cosh(n)
	case "tanh":
		return pgFloatResult(arena, math.Tanh(n)), nil
	case "acosh":
		if n < 1 {
			return ScalarValue{}, errInputOutOfRange
		}
		if math.IsInf(n, 1) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		res = math.Acosh(n)
	case "atanh":
		if math.Abs(n) > 1 {
			return ScalarValue{}, errInputOutOfRange
		}
		if math.Abs(n) == 1 {
			return pgFloatResult(arena, math.Copysign(math.Inf(1), n)), nil
		}
		res = math.Atanh(n)
	case "gamma":
		if math.IsInf(n, 1) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		if math.IsInf(n, -1) {
			return ScalarValue{}, errValueOverflow
		}
		if n == 0 {
			return pgFloatResult(arena, math.Copysign(math.Inf(1), n)), nil
		}
		res = math.Gamma(n)
		if math.IsNaN(res) {
			return ScalarValue{}, errValueOverflow
		}
		if math.IsInf(res, 0) {
			return pgFloatResult(arena, res), nil
		}
	case "lgamma":
		if math.IsInf(n, 0) {
			return pgFloatResult(arena, math.Inf(1)), nil
		}
		res, _ = math.Lgamma(n)
	case "erf":
		return pgFloatResult(arena, math.Erf(n)), nil
	case "erfc":
		return pgFloatResult(arena, math.Erfc(n)), nil
	}
	if math.IsInf(res, 0) {
		return ScalarValue{}, errValueOverflow
	}
	return finiteFloatResult(arena, res)
}

func (r *State) evalMathDegTrig(name string, argIdx []int32, arena *[]byte) (ScalarValue, error) {
	n, err := r.requireFloatArg(name, argIdx)
	if err != nil {
		return ScalarValue{}, err
	}
	if math.IsNaN(n) {
		return pgFloatResult(arena, math.NaN()), nil
	}
	if name == "atand" {
		return pgFloatResult(arena, math.Atan(n)*180/math.Pi), nil
	}
	if name == "asind" || name == "acosd" {
		if math.Abs(n) > 1 {
			return ScalarValue{}, errInputOutOfRange
		}
		if n == -1 || n == -0.5 || n == 0 || n == 0.5 || n == 1 {
			deg := 90 * n
			if n == -0.5 || n == 0.5 {
				deg = 60 * n
			}
			if name == "acosd" {
				deg = 90 - deg
			}
			return pgFloatResult(arena, deg), nil
		}
		if name == "asind" {
			return pgFloatResult(arena, math.Asin(n)*180/math.Pi), nil
		}
		return pgFloatResult(arena, math.Acos(n)*180/math.Pi), nil
	}
	if math.IsInf(n, 0) {
		return ScalarValue{}, errInputOutOfRange
	}
	rem := math.Mod(n, 360)
	if rem < 0 {
		rem += 360
	}
	if name == "cosd" {
		rem = math.Mod(rem+90, 360)
		name = "sind"
	}
	if name == "sind" {
		switch rem {
		case 0, 180:
			return pgFloatResult(arena, 0), nil
		case 30, 150:
			return pgFloatResult(arena, 0.5), nil
		case 90:
			return pgFloatResult(arena, 1), nil
		case 210, 330:
			return pgFloatResult(arena, -0.5), nil
		case 270:
			return pgFloatResult(arena, -1), nil
		}
		return pgFloatResult(arena, math.Sin(rem*math.Pi/180)), nil
	}
	switch rem {
	case 0, 180:
		return pgFloatResult(arena, 0), nil
	case 45, 225:
		return pgFloatResult(arena, 1), nil
	case 90, 270:
		return pgFloatResult(arena, math.Inf(1)), nil
	case 135, 315:
		return pgFloatResult(arena, -1), nil
	}
	return pgFloatResult(arena, math.Tan(rem*math.Pi/180)), nil
}

func (d *Decimal) roundOrTruncNumeric(raw []byte, scale int64, doRound bool, arena *[]byte) (Scalar, bool, error) {
	a := d.inner.A()
	exp10, err := d.inner.ParseNumber(a, raw)
	if err != nil {
		return Scalar{}, false, ErrScalarNumericRange
	}
	if a.Sign() == 0 {
		return Scalar{Kind: KindNumber, IsInt: true, IVal: 0}, false, nil
	}
	if scale == math.MinInt64 {
		return Scalar{Kind: KindNumber, IsInt: true, IVal: 0}, false, nil
	}
	outScale := -scale
	drop, ok := checkedSubInt64(outScale, exp10)
	if !ok {
		if outScale > 0 && exp10 < 0 {
			return Scalar{Kind: KindNumber, IsInt: true, IVal: 0}, false, nil
		}
		return Scalar{}, true, nil
	}
	if drop <= 0 {
		return Scalar{}, true, nil
	}
	d.inner.SetDigits(d.inner.AppendBigDecimal(d.inner.Digits()[:0], a))
	digits := d.inner.Digits()
	if len(digits) > 0 && digits[0] == '-' {
		digits = digits[1:]
	}
	if drop > int64(len(digits)) {
		return Scalar{Kind: KindNumber, IsInt: true, IVal: 0}, false, nil
	}
	den := d.inner.B()
	den.SetInt64(1)
	if err := d.inner.MulPow10(den, drop); err != nil {
		return Scalar{}, false, ErrScalarNumericRange
	}
	neg := a.Sign() < 0
	absA := d.inner.Pow()
	absA.Abs(a)
	result := d.inner.Result()
	rem := d.inner.Rem()
	result.QuoRem(absA, den, rem)
	if doRound {
		aux := d.inner.Aux()
		aux.Lsh(rem, 1)
		if aux.Cmp(den) >= 0 {
			result.Add(result, bigOne)
		}
	}
	if result.Sign() == 0 {
		return Scalar{Kind: KindNumber, IsInt: true, IVal: 0}, false, nil
	}
	if neg {
		result.Neg(result)
	}
	d.inner.SetDigits(d.inner.AppendBigDecimal(d.inner.Digits()[:0], result))
	rd := d.inner.Digits()
	start := len(*arena)
	if len(rd) > 0 && rd[0] == '-' {
		*arena = append(*arena, '-')
		rd = rd[1:]
	}
	const maxPositionalPad = 1024
	if outScale > maxPositionalPad || (outScale < 0 && -outScale-int64(len(rd)) > maxPositionalPad) {
		*arena = append(*arena, rd...)
		*arena = append(*arena, 'e')
		*arena = strconv.AppendInt(*arena, outScale, 10)
	} else if outScale >= 0 {
		*arena = append(*arena, rd...)
		for range outScale {
			*arena = append(*arena, '0')
		}
	} else {
		fracDigits := -outScale
		if fracDigits >= int64(len(rd)) {
			*arena = append(*arena, '0', '.')
			for range fracDigits - int64(len(rd)) {
				*arena = append(*arena, '0')
			}
			*arena = append(*arena, rd...)
		} else {
			split := int64(len(rd)) - fracDigits
			*arena = append(*arena, rd[:split]...)
			*arena = append(*arena, '.')
			*arena = append(*arena, rd[split:]...)
		}
		end := len(*arena)
		for end > start && (*arena)[end-1] == '0' {
			end--
		}
		if end > start && (*arena)[end-1] == '.' {
			end--
		}
		*arena = (*arena)[:end]
	}
	return classifyComputedNumber((*arena)[start:len(*arena):len(*arena)]), false, nil
}

func roundOrTruncScale(n, scale float64, doRound bool) (float64, error) {
	res, err := sqldecimal.RoundOrTruncScale(n, scale, doRound)
	if err != nil {
		if errors.Is(err, sqldecimal.ErrNumericRange) {
			return 0, ErrScalarNumericRange
		}
		return 0, err
	}
	return res, nil
}

func parseASCIIInt64(raw []byte) (int64, bool) {
	return sqldecimal.ParseASCIIInt64(raw)
}

func parseASCIIInt(s string) (int, bool) {
	return sqldecimal.ParseASCIIInt(s)
}

func parseScalarFloat64(raw []byte) (float64, bool) {
	return sqldecimal.ParseScalarFloat64(raw)
}
