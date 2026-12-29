package setkernel

import (
	"slices"
	"testing"

	"github.com/thesyncim/vibedb-ext/qcell"
)

type sliceSource struct {
	rows [][]qcell.Cell
}

func (s sliceSource) Rows() int { return len(s.rows) }
func (s sliceSource) Columns() int {
	if len(s.rows) == 0 {
		return 1
	}
	return len(s.rows[0])
}
func (s sliceSource) Cell(row, col int) qcell.Cell { return s.rows[row][col] }

type sliceProgram struct {
	sources []sliceSource
}

func (p sliceProgram) Leaf(source int, _ *qcell.CancelFlag) (SetTreeSource, error) {
	return p.sources[source], nil
}

func collectInts(res SetTreeResult) []int64 {
	out := make([]int64, res.Rows())
	for r := range res.Rows() {
		out[r] = res.Cell(r, 0).Int
	}
	return out
}

func TestSetTreeAllOperations(t *testing.T) {
	left := sliceSource{rows: [][]qcell.Cell{
		{qcell.IntCell(1)}, {qcell.IntCell(1)}, {qcell.IntCell(2)}, {qcell.IntCell(3)},
	}}
	right := sliceSource{rows: [][]qcell.Cell{
		{qcell.IntCell(1)}, {qcell.IntCell(3)}, {qcell.IntCell(3)}, {qcell.IntCell(4)},
	}}
	prog := sliceProgram{sources: []sliceSource{left, right}}

	cases := []struct {
		name string
		op   SetTreeOperation
		want []int64
	}{
		{"UNION ALL", SetTreeUnionAll, []int64{1, 1, 2, 3, 1, 3, 3, 4}},
		{"UNION", SetTreeUnionDistinct, []int64{1, 2, 3, 4}},
		{"INTERSECT ALL", SetTreeIntersectAll, []int64{1, 3}},
		{"INTERSECT", SetTreeIntersectDistinct, []int64{1, 3}},
		{"EXCEPT ALL", SetTreeExceptAll, []int64{1, 2}},
		{"EXCEPT", SetTreeExceptDistinct, []int64{2}},
	}
	var exec SetTreeExecutor
	defer exec.Release()
	for _, tc := range cases {
		plan := SetTreePlan{
			Root: 2,
			Nodes: []SetTreeNode{
				NewSetTreeLeaf(0, 1),
				NewSetTreeLeaf(1, 1),
				NewSetTreeBinary(tc.op, 0, 1),
			},
		}
		res, err := exec.Run(plan, prog, SetTreeOptions{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := collectInts(res)
		if !slices.Equal(got, tc.want) {
			t.Fatalf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSetTreeEscapedRawStringSizing(t *testing.T) {
	left := sliceSource{rows: [][]qcell.Cell{
		{{Kind: qcell.KindString, Text: `{"id":"scalar"}`, Raw: []byte(`"{\"id\":\"scalar\"}"`)}},
		{{Kind: qcell.KindString, Text: "a\n", Raw: []byte(`"a\n"`)}},
		{{Kind: qcell.KindString, Text: "plain", Raw: []byte(`"plain"`)}},
	}}
	right := sliceSource{rows: [][]qcell.Cell{
		{{Kind: qcell.KindString, Text: `{"id":"scalar"}`, Raw: []byte(`"{\"id\":\"scalar\"}"`)}},
		{{Kind: qcell.KindString, Text: "b\\c", Raw: []byte(`"b\\c"`)}},
	}}
	prog := sliceProgram{sources: []sliceSource{left, right}}
	var exec SetTreeExecutor
	defer exec.Release()
	for _, op := range []SetTreeOperation{
		SetTreeUnionAll,
		SetTreeUnionDistinct,
		SetTreeIntersectAll,
		SetTreeIntersectDistinct,
		SetTreeExceptAll,
		SetTreeExceptDistinct,
	} {
		plan := SetTreePlan{
			Root: 2,
			Nodes: []SetTreeNode{
				NewSetTreeLeaf(0, 1),
				NewSetTreeLeaf(1, 1),
				NewSetTreeBinary(op, 0, 1),
			},
		}
		if _, err := exec.Run(plan, prog, SetTreeOptions{}); err != nil {
			t.Fatalf("op %d: %v", op, err)
		}
	}
}
