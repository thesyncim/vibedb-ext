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
