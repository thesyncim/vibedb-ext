package qcell

import (
	"hash/maphash"
	"testing"
)

func TestSpoolRoundTripAndOrder(t *testing.T) {
	var s Spool
	cells := []Cell{
		IntCell(42),
		NumberCell([]byte("42.0")),
		TextCell("hello"),
		TextCell("a\"b"),
		NullCell(),
		MissingCell(),
		BoolCell(true),
	}
	var payload int64
	for _, c := range cells {
		payload += int64(EncodedCellJSONBytes(c))
		if c.Kind == KindString && c.Text != "hello" {
			payload += int64(len(c.Text))
		}
	}
	if err := s.Begin(len(cells), 1, payload); err != nil {
		t.Fatal(err)
	}
	for i, c := range cells {
		sc, err := s.OwnCell(c, nil)
		if err != nil {
			t.Fatalf("OwnCell(%d): %v", i, err)
		}
		s.Columns[0].Cells[i] = sc
	}
	if s.CompareCells(s.Columns[0].Cells[0], &s, s.Columns[0].Cells[1]) != 0 {
		t.Fatal("42 and 42.0 must compare equal")
	}
	seed := maphash.MakeSeed()
	if HashValue(seed, s.ScalarAt(0, 0)) != HashValue(seed, s.ScalarAt(0, 1)) {
		t.Fatal("42 and 42.0 must hash equal")
	}
	if got := s.ScalarAt(0, 3).Sval; got != "a\"b" {
		t.Fatalf("escaped string mismatch: got %q", got)
	}
	if !s.MissingAtOrFalse(0, 5) || s.MissingAtOrFalse(0, 4) {
		t.Fatal("missing vs explicit null mismatch")
	}
	s.Release()
}

func TestSwissMatchAndBudget(t *testing.T) {
	var ctrl [1][16]byte
	FillSwissCtrlEmpty(ctrl[:])
	ctrl[0][3] = 0x2a
	ctrl[0][11] = 0x2a
	if m := SwissMatchH2(&ctrl[0], 0x2a); m != (1<<3)|(1<<11) {
		t.Fatalf("SwissMatchH2 = 0x%x, want 0x808", m)
	}
	if m := SwissMatchEmpty(&ctrl[0]); m != 0xffff^((1<<3)|(1<<11)) {
		t.Fatalf("SwissMatchEmpty = 0x%x", m)
	}

	var ib IntermediateBudget
	ib.Begin(100)
	if err := ib.Reserve("test", 60); err != nil {
		t.Fatal(err)
	}
	if err := ib.Reserve("test", 50); err == nil {
		t.Fatal("expected IntermediateBudgetError")
	}
	ib.Release(60)
	if ib.Used() != 0 {
		t.Fatalf("expected Used=0, got %d", ib.Used())
	}
}

func TestCompareExtremeTimeTZ(t *testing.T) {
	// PostgreSQL timetz_cmp orders by UTC instant, then by zone west of UTC.
	if c := CompareExtremeText(ExtremeTimeTZ, "10:00:00+02", "09:00:00+01"); c >= 0 {
		t.Fatalf("CompareExtremeText(10:00:00+02, 09:00:00+01) = %d, want < 0", c)
	}
	if c := CompareExtremeText(ExtremeTimeTZ, "09:00:00+01", "08:00:00+00"); c >= 0 {
		t.Fatalf("CompareExtremeText(09:00:00+01, 08:00:00+00) = %d, want < 0", c)
	}
	if c := CompareExtremeText(ExtremeTimeTZ, "10:00:00+02", "08:00:00+00"); c >= 0 {
		t.Fatalf("CompareExtremeText(10:00:00+02, 08:00:00+00) = %d, want < 0", c)
	}
}
