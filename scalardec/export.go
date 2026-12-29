package scalardec

import "math/big"

// Lease tracks a reusable per-owner reservation against a Budget epoch.
type Lease = lease

// Reserve grows l's reservation on b to at least need bytes.
func (l *Lease) Reserve(b *Budget, need int64) error {
	return l.reserve(b, need)
}

// BaseBytes is the fixed baseline workspace byte charge per decimal operation.
const BaseBytes = baseBytes

// A returns the reusable left-operand scratch big.Int.
func (d *Decimal) A() *big.Int { return &d.a }

// B returns the reusable right-operand scratch big.Int.
func (d *Decimal) B() *big.Int { return &d.b }

// Result returns the reusable output-coefficient scratch big.Int.
func (d *Decimal) Result() *big.Int { return &d.result }

// Pow returns the reusable power-of-10 scratch big.Int.
func (d *Decimal) Pow() *big.Int { return &d.pow }

// Rem returns the reusable remainder scratch big.Int.
func (d *Decimal) Rem() *big.Int { return &d.rem }

// Aux returns the reusable auxiliary scratch big.Int.
func (d *Decimal) Aux() *big.Int { return &d.aux }

// LeftScale returns the scale of the operand loaded into A.
func (d *Decimal) LeftScale() int64 { return d.leftScale }

// SetLeftScale sets the scale of the operand loaded into A.
func (d *Decimal) SetLeftScale(scale int64) { d.leftScale = scale }

// RightScale returns the scale of the operand loaded into B.
func (d *Decimal) RightScale() int64 { return d.rightScale }

// SetRightScale sets the scale of the operand loaded into B.
func (d *Decimal) SetRightScale(scale int64) { d.rightScale = scale }

// Digits returns the reusable formatted digit buffer.
func (d *Decimal) Digits() []byte { return d.digits }

// SetDigits replaces the retained formatted digit buffer after reuse.
func (d *Decimal) SetDigits(digits []byte) { d.digits = digits }

// Lease returns d's embedded Budget lease.
func (d *Decimal) Lease() *Lease { return &d.lease }

// Reserve charges need workspace bytes against budget for operation at pos.
func (d *Decimal) Reserve(need int64, pos int, operation string, budget *Budget) error {
	return d.reserve(need, pos, operation, budget)
}

// ParseNumber reads a validated JSON number spelling into dst * 10^scale.
func (d *Decimal) ParseNumber(dst *big.Int, raw []byte) (int64, error) {
	return d.parseNumber(dst, raw)
}

// AppendNumber appends coefficient * 10^scale in canonical PostgreSQL numeric
// JSON spelling to dst.
func (d *Decimal) AppendNumber(
	dst []byte,
	coefficient *big.Int,
	scale int64,
	pos int,
	operation string,
	budget *Budget,
) ([]byte, error) {
	return d.appendNumber(dst, coefficient, scale, pos, operation, budget)
}

// AppendBigDecimal appends value's base-10 digits to dst using d's scratch buffers.
func (d *Decimal) AppendBigDecimal(dst []byte, value *big.Int) []byte {
	return d.appendBigDecimal(dst, value)
}

// MulPow10 multiplies value by 10^shift in place using d's scratch buffers.
func (d *Decimal) MulPow10(value *big.Int, shift int64) error {
	return d.mulPow10(value, shift)
}

// Divide divides A (at LeftScale) by B (at RightScale), leaving the rounded
// quotient in Result and returning its scale.
func (d *Decimal) Divide(pos int, budget *Budget) (int64, error) {
	return d.divide(pos, budget)
}

// DigitsUpper returns an upper bound on the base-10 digit count of value.
func DigitsUpper(value *big.Int) int64 {
	return digitsUpper(value)
}

// CheckedScale adds two decimal scales with overflow checking.
func CheckedScale(a, b int64) (int64, error) {
	return checkedScale(a, b)
}
