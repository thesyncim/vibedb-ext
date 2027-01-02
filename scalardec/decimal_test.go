package scalardec

import (
	"errors"
	"testing"

	"github.com/thesyncim/vibedb-ext/alloctest"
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

func TestDecimalModuloReuse(t *testing.T) {
	var d Decimal
	budget := NewBudget(1 << 20)
	dst := make([]byte, 0, 64)
	for _, tc := range []struct{ left, right, want string }{
		{"-10.500", "3.0", "-1.500"},
		{"10.50", "-3", "1.50"},
		{"-9", "-3.00", "0.00"},
		{"1.5", "2", "1.5"},
		{"1000000000000000000000000000123", "1000000000000000000000000000000", "1.23e2"},
	} {
		out, start, err := d.Binary(Modulo, []byte(tc.left), []byte(tc.right), 0, dst, budget)
		if err != nil || string(out[start:]) != tc.want {
			t.Fatalf("%s %% %s = %s, %v, want %s", tc.left, tc.right, out[start:], err, tc.want)
		}
	}
	_, _, err := d.Binary(Modulo, []byte("5"), []byte("0.00"), 17, dst, budget)
	var zero *DivisionByZeroError
	if !errors.As(err, &zero) || zero.Position() != 17 {
		t.Fatalf("want zero divisor at byte 17, got %v", err)
	}
	// Division and modulo use the same scratch. Exercise both after an error.
	left, right := []byte("16383"), []byte("2")
	run := func() {
		out, start, err := d.Binary(Modulo, left, right, 0, dst, budget)
		if err != nil || string(out[start:]) != "1" {
			t.Fatalf("remainder = %q, %v", out[start:], err)
		}
	}
	if _, _, err := d.Binary(Divide, left, right, 0, dst, budget); err != nil {
		t.Fatal(err)
	}
	if n := alloctest.PerRun(100, run); n != 0 {
		t.Fatalf("warm modulo allocated %v times per call", n)
	}
}

func BenchmarkDecimalModulo(b *testing.B) {
	for _, tc := range []struct{ name, left, right string }{
		{"integer", "16383", "2"},
		{"fractional", "-12345.6789", "3.50"},
		{"wide", "99999999999999999999999999999999999999", "97"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var d Decimal
			left, right := []byte(tc.left), []byte(tc.right)
			budget := NewBudget(1 << 20)
			dst, _, err := d.Binary(Modulo, left, right, 0, nil, budget)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				dst, _, err = d.Binary(Modulo, left, right, 0, dst[:0], budget)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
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
	f.Add([]byte("-10.500"), []byte("3.0"), uint8(Modulo))
	f.Fuzz(func(t *testing.T, left, right []byte, op uint8) {
		var d Decimal
		b := NewBudget(1 << 20)
		_, _, _ = d.Binary(Op(op%6), left, right, 0, nil, b)
	})
}
