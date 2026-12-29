package scalardec

import (
	"errors"
	"testing"

	"github.com/thesyncim/vibedb-ext/filterterm"
)

func TestDecimalOperations(t *testing.T) {
	var d Decimal
	budget := NewBudget(1 << 20)
	cases := []struct {
		op    Op
		left  string
		right string
		want  string
	}{
		{Add, "1.50", "2.50", "4.00"},
		{Subtract, "1.50", "1.50", "0.00"},
		{Multiply, "12.5", "0.40", "5.000"},
		{Divide, "1", "3", "0.33333333333333333333"},
		{Modulo, "10.5", "3.0", "1.5"},
		{IntegerDivide, "10", "3", "3"},
	}
	for _, tc := range cases {
		budget.Begin(1 << 20)
		out, start, err := d.Binary(tc.op, []byte(tc.left), []byte(tc.right), 7, nil, budget)
		if err != nil {
			t.Fatalf("%s(%s,%s): %v", tc.op, tc.left, tc.right, err)
		}
		got := out[start:]
		if filterterm.CompareValidatedJSONNumbers(got, []byte(tc.want)) != 0 {
			t.Fatalf("%s(%s,%s) = %q, want %q", tc.op, tc.left, tc.right, got, tc.want)
		}
	}

	// Division by zero retains exact operator byte position.
	budget.Begin(1 << 20)
	_, _, err := d.Binary(Divide, []byte("5"), []byte("0"), 42, nil, budget)
	var dz *DivisionByZeroError
	if !errors.As(err, &dz) || dz.Position() != 42 {
		t.Fatalf("want DivisionByZeroError at 42, got %v", err)
	}

	// Budget exhaustion returns BudgetError wrapping ErrBudget.
	tight := NewBudget(64)
	_, _, err = d.Binary(Add, []byte("1"), []byte("2"), 9, nil, tight)
	if !errors.Is(err, ErrBudget) {
		t.Fatalf("want ErrBudget, got %v", err)
	}
}

func TestDecimalScratchExports(t *testing.T) {
	var d Decimal
	budget := NewBudget(1 << 20)
	if err := d.Reserve(BaseBytes, 0, "scratch", budget); err != nil {
		t.Fatal(err)
	}
	ls, err := d.ParseNumber(d.A(), []byte("10.00"))
	if err != nil {
		t.Fatal(err)
	}
	rs, err := d.ParseNumber(d.B(), []byte("4"))
	if err != nil {
		t.Fatal(err)
	}
	d.SetLeftScale(ls)
	d.SetRightScale(rs)
	if d.LeftScale() != ls || d.RightScale() != rs {
		t.Fatal("scale getter/setter mismatch")
	}
	qscale, err := d.Divide(0, budget)
	if err != nil {
		t.Fatal(err)
	}
	out, err := d.AppendNumber(nil, d.Result(), qscale, 0, "division", budget)
	if err != nil {
		t.Fatal(err)
	}
	if filterterm.CompareValidatedJSONNumbers(out, []byte("2.5")) != 0 {
		t.Fatalf("got %q, want 2.5", out)
	}
	if err := d.MulPow10(d.A(), 2); err != nil {
		t.Fatal(err)
	}
	if DigitsUpper(d.A()) <= 0 {
		t.Fatal("expected positive DigitsUpper")
	}
	if sum, err := CheckedScale(2, 3); err != nil || sum != 5 {
		t.Fatalf("CheckedScale(2,3) = (%d,%v)", sum, err)
	}
	if d.Pow() == nil || d.Rem() == nil || d.Aux() == nil || d.Lease() == nil {
		t.Fatal("expected non-nil scratch pointers")
	}
	digits := d.AppendBigDecimal(d.Digits()[:0], d.A())
	d.SetDigits(digits)
	if string(d.Digits()) != "100000" {
		t.Fatalf("AppendBigDecimal got %q, want 100000", d.Digits())
	}
}

func FuzzDecimalBinary(f *testing.F) {
	f.Add([]byte("1.25"), []byte("2.5"), uint8(Add))
	f.Add([]byte("100"), []byte("3"), uint8(Divide))
	f.Add([]byte("999999999999999999999"), []byte("1"), uint8(Multiply))
	f.Fuzz(func(t *testing.T, left, right []byte, op uint8) {
		var d Decimal
		b := NewBudget(1 << 20)
		_, _, _ = d.Binary(Op(op%6), left, right, 0, nil, b)
	})
}
