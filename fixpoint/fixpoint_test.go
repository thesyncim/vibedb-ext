package fixpoint

import (
	"fmt"
	"testing"
)

type counterProg struct {
	limit int64
	dups  bool
}

func (p counterProg) Anchor(emit *RecursiveAppender) error {
	return emit.AppendRow([]Cell{IntCell(1)})
}

func (p counterProg) Step(delta RecursiveDelta, emit *RecursiveAppender) error {
	for i := range delta.Rows() {
		v, ok := parseInt64Text(delta.Cell(i, 0).Raw())
		if !ok || v >= p.limit {
			continue
		}
		if err := emit.AppendRow([]Cell{IntCell(v + 1)}); err != nil {
			return err
		}
		if p.dups {
			if err := emit.AppendRow([]Cell{IntCell(v)}); err != nil {
				return err
			}
		}
	}
	return nil
}

func TestRecursiveFixpointUnionAllAndDistinct(t *testing.T) {
	var fp RecursiveFixpoint
	defer fp.Release()
	res, err := fp.Run(counterProg{limit: 4, dups: true}, RecursiveFixpointOptions{
		Columns:       1,
		Union:         RecursiveUnionDistinct,
		MaxIterations: 10,
		MaxRows:       100,
		MaxBytes:      1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	var seen []int64
	for i := range res.Rows() {
		v, _ := parseInt64Text(res.Cell(i, 0).Raw())
		seen = append(seen, v)
	}
	if len(seen) != 4 || seen[0] != 1 || seen[3] != 4 {
		t.Fatalf("unexpected fixpoint result: %v", seen)
	}
}

type memoProg struct {
	calls int
}

func (p *memoProg) Bind(left ApplyLeftRow, binder *ApplyParameterBinder) error {
	return binder.Append(left.Cell(0))
}

func (p *memoProg) Right(params ApplyParameters, emit *ApplyRightAppender) error {
	p.calls++
	v, _ := parseInt64Text(params.Cell(0).Raw())
	if v == 1 {
		return emit.AppendRow([]Cell{IntCell(10)})
	}
	return nil
}

type leftSource []Cell

func (s leftSource) Rows() int          { return len(s) }
func (s leftSource) Columns() int       { return 1 }
func (s leftSource) Cell(r, _ int) Cell { return s[r] }

func TestApplyKernelOuterAndMemo(t *testing.T) {
	left := leftSource{IntCell(1), IntCell(2), IntCell(1)}
	var k ApplyKernel
	defer k.Release()
	prog := &memoProg{}
	res, err := k.Run(left, prog, ApplyOptions{
		Kind:             ApplyLeft,
		RightColumns:     1,
		ParameterColumns: 1,
		Memoization:      ApplyMemoizationExact,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows() != 3 || prog.calls != 2 {
		t.Fatalf("outRows=%d calls=%d want outRows=3 calls=2", res.Rows(), prog.calls)
	}
}

func TestCellConstructorsAndRecursiveAccessors(t *testing.T) {
	if !MissingCell().IsMissing() || MissingCell().ValueKind() != TypeNull {
		t.Fatal("MissingCell mismatch")
	}
	num := NumberCell([]byte("1.2500"))
	if num.ValueKind() != TypeNumber || string(num.Raw()) != "1.2500" {
		t.Fatalf("NumberCell mismatch: kind=%v raw=%q", num.ValueKind(), num.Raw())
	}
	numInt := NumberIntCell(42, []byte("42"))
	if numInt.ValueKind() != TypeNumber || string(numInt.Raw()) != "42" {
		t.Fatalf("NumberIntCell mismatch: kind=%v raw=%q", numInt.ValueKind(), numInt.Raw())
	}
	str := StringRawCell("a\nb", []byte(`"a\nb"`))
	if text, ok := str.Text(); !ok || text != "a\nb" || string(str.Raw()) != `"a\nb"` {
		t.Fatalf("StringRawCell mismatch: text=%q ok=%v raw=%q", text, ok, str.Raw())
	}

	var fp RecursiveFixpoint
	defer fp.Release()
	res, err := fp.RunStopAfter(counterProg{limit: 5}, RecursiveFixpointOptions{
		Columns: 1, Union: RecursiveUnionAll, MaxIterations: 10, MaxRows: 100, MaxBytes: 1 << 20,
	}, 3)
	if err != nil || res.Rows() != 3 {
		t.Fatalf("RunStopAfter rows=%d err=%v, want 3", res.Rows(), err)
	}
	if fp.RetainedBytes() <= 0 || fp.MaxBytes() != 1<<20 {
		t.Fatalf("RetainedBytes=%d MaxBytes=%d", fp.RetainedBytes(), fp.MaxBytes())
	}
	if fp.ResultCellsCap() == 0 {
		t.Fatal("expected non-zero ResultCellsCap")
	}
	fp.SetMaxBytes(2 << 20)
	if fp.MaxBytes() != 2<<20 {
		t.Fatalf("SetMaxBytes got %d", fp.MaxBytes())
	}
	fp.Reset()
	if fp.MaxBytes() != 0 {
		t.Fatalf("expected MaxBytes()==0 after Reset, got %d", fp.MaxBytes())
	}
}

func ExampleRecursiveFixpoint() {
	var fp RecursiveFixpoint
	defer fp.Release()
	res, err := fp.Run(counterProg{limit: 3}, RecursiveFixpointOptions{
		Columns: 1, Union: RecursiveUnionAll, MaxIterations: 5, MaxRows: 10,
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Rows())
	// Output: 3
}
