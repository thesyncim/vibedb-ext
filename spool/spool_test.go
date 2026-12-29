package spool

import (
	"fmt"
	"testing"
)

type sliceCursor struct {
	rows [][]Cell
	idx  int
}

func (c *sliceCursor) NextWithCancel(_ *CancelFlag) (bool, error) {
	if c.idx >= len(c.rows) {
		return false, nil
	}
	c.idx++
	return true, nil
}
func (c *sliceCursor) Cell(col int) Cell     { return c.rows[c.idx-1][col] }
func (c *sliceCursor) RowHint() (int, int64) { return len(c.rows), 64 }

func TestRelationSpoolMaterializeAndCompare(t *testing.T) {
	var sp relationSpool
	defer sp.release()
	cur := &sliceCursor{rows: [][]Cell{
		{{kind: TypeNumber, flag: cellInteger, word: 42}, {kind: TypeString, text: "hello"}},
		{{kind: TypeNumber, flag: cellInteger, word: 7}, {kind: TypeString, text: "world"}},
	}}
	frame := &statementFrame{intermediate: intermediateBudget{limit: 1 << 20}}
	charge, err := sp.materialize(cur, 2, frame, nil, "test")
	if err != nil || charge <= 0 || sp.rows != 2 {
		t.Fatalf("materialize charge=%d rows=%d err=%v", charge, sp.rows, err)
	}
	s0 := sp.scalarAt(0, 0)
	if s0.kind != kindNumber || !s0.isInt || s0.ival != 42 {
		t.Fatalf("scalarAt(0,0) = %+v, want int 42", s0)
	}
	s1 := sp.scalarAt(1, 1)
	if s1.kind != kindString || s1.sval != "world" {
		t.Fatalf("scalarAt(1,1) = %+v, want string world", s1)
	}
	if sp.dataBytes() == 0 {
		t.Fatal("expected non-zero dataBytes")
	}
	if c := sp.compareCells(sp.columns[0].cells[0], &sp, sp.columns[0].cells[1]); c <= 0 {
		t.Fatalf("expected 42 > 7, got cmp=%d", c)
	}

	var pub RelationSpool
	defer pub.Release()
	pubFrame := NewStatementFrame(1 << 20)
	if _, err := pub.Materialize(&sliceCursor{rows: cur.rows}, 2, pubFrame, nil, "pub"); err != nil {
		t.Fatal(err)
	}
	if pub.Rows() != 2 || pub.Columns() != 2 || pub.DataBytes() <= 0 || pub.DataCapacity() < pub.DataBytes() {
		t.Fatalf("RelationSpool mismatch: rows=%d cols=%d bytes=%d cap=%d", pub.Rows(), pub.Columns(), pub.DataBytes(), pub.DataCapacity())
	}
	if pub.KindAt(0, 0) != TypeNumber || pub.KindAt(1, 1) != TypeString || pub.IsMissingAt(0, 0) {
		t.Fatal("RelationSpool cell metadata mismatch")
	}
	if RetainedBytes(2, 2, int64(pub.DataBytes())) <= 0 {
		t.Fatal("expected positive RetainedBytes")
	}
	pub.Reset()
	if pub.Rows() != 0 {
		t.Fatalf("expected Rows()==0 after Reset, got %d", pub.Rows())
	}
}

func ExampleCompareJSONNumbers() {
	fmt.Println(CompareJSONNumbers([]byte("1.50"), []byte("1.5")))
	// Output: 0
}
