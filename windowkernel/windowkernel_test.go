package windowkernel

import (
	"slices"
	"testing"

	"github.com/thesyncim/vibedb-ext/qcell"
)

func buildIntSpool(t *testing.T, parts, vals []int64) *qcell.Spool {
	t.Helper()
	var s qcell.Spool
	var payload int64
	for i := range parts {
		payload += int64(qcell.EncodedCellJSONBytes(qcell.IntCell(parts[i])))
		payload += int64(qcell.EncodedCellJSONBytes(qcell.IntCell(vals[i])))
	}
	if err := s.Begin(len(parts), 2, payload); err != nil {
		t.Fatal(err)
	}
	for i := range parts {
		pc, err := s.OwnCell(qcell.IntCell(parts[i]), nil)
		if err != nil {
			t.Fatal(err)
		}
		vc, err := s.OwnCell(qcell.IntCell(vals[i]), nil)
		if err != nil {
			t.Fatal(err)
		}
		s.Columns[0].Cells[i] = pc
		s.Columns[1].Cells[i] = vc
	}
	return &s
}

func TestWindowRowNumberRankSum(t *testing.T) {
	// Original row order intentionally unsorted to verify permutation preservation.
	input := buildIntSpool(t,
		[]int64{1, 2, 1, 1, 2},
		[]int64{20, 5, 10, 20, 15},
	)
	defer input.Release()

	var budget qcell.IntermediateBudget
	budget.Begin(16 << 20)
	var exec Executor
	defer exec.Release()

	plan := &Plan{
		Partition: []int{0},
		Order:     []OrderKey{{Column: 1, Descending: false, Nulls: NullsLast}},
		Functions: []FunctionSpec{
			{Kind: RowNumber, Column: -1},
			{Kind: Rank, Column: -1},
			{Kind: DenseRank, Column: -1},
			{
				Kind:   Sum,
				Column: 1,
				Frame: Frame{
					Unit:  FrameRows,
					Start: FrameBound{Kind: UnboundedPreceding},
					End:   FrameBound{Kind: CurrentRow},
				},
			},
			{Kind: Lag, Column: 1, Offset: 1},
		},
	}
	if _, err := exec.Execute(input, plan, &budget, nil); err != nil {
		t.Fatal(err)
	}
	res := exec.Result()
	if res.Rows != 5 || res.ColumnCount() != 5 {
		t.Fatalf("unexpected shape: %dx%d", res.Rows, res.ColumnCount())
	}
	getCol := func(col int) []int64 {
		out := make([]int64, res.Rows)
		for r := range res.Rows {
			out[r] = res.ScalarAt(col, r).Ival
		}
		return out
	}
	if got := getCol(0); !slices.Equal(got, []int64{2, 1, 1, 3, 2}) {
		t.Fatalf("ROW_NUMBER = %v, want [2 1 1 3 2]", got)
	}
	if got := getCol(1); !slices.Equal(got, []int64{2, 1, 1, 2, 2}) {
		t.Fatalf("RANK = %v, want [2 1 1 2 2]", got)
	}
	if got := getCol(2); !slices.Equal(got, []int64{2, 1, 1, 2, 2}) {
		t.Fatalf("DENSE_RANK = %v, want [2 1 1 2 2]", got)
	}
	if got := getCol(3); !slices.Equal(got, []int64{30, 5, 10, 50, 20}) {
		t.Fatalf("running SUM = %v, want [30 5 10 50 20]", got)
	}
	// Check LAG null at first row of each partition.
	if res.ScalarAt(4, 1).Kind != qcell.KindNull || res.ScalarAt(4, 2).Kind != qcell.KindNull {
		t.Fatal("expected LAG to return NULL at partition starts")
	}
	if res.ScalarAt(4, 0).Ival != 10 || res.ScalarAt(4, 3).Ival != 20 || res.ScalarAt(4, 4).Ival != 5 {
		t.Fatalf("LAG values mismatch: %d %d %d", res.ScalarAt(4, 0).Ival, res.ScalarAt(4, 3).Ival, res.ScalarAt(4, 4).Ival)
	}
}
