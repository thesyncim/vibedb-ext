package windowkernel

import (
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/thesyncim/vibedb-ext/qcell"
)

func buildSpoolRows(t testing.TB, rows [][]qcell.Cell) *qcell.Spool {
	t.Helper()
	var s qcell.Spool
	if len(rows) == 0 {
		if err := s.Begin(0, 0, 0); err != nil {
			t.Fatal(err)
		}
		return &s
	}
	cols := len(rows[0])
	var payload int64
	for _, row := range rows {
		for _, c := range row {
			payload += int64(qcell.EncodedCellJSONBytes(c))
		}
	}
	if err := s.Begin(len(rows), cols, payload); err != nil {
		t.Fatal(err)
	}
	for r, row := range rows {
		for c, cell := range row {
			sc, err := s.OwnCell(cell, nil)
			if err != nil {
				t.Fatal(err)
			}
			s.Columns[c].Cells[r] = sc
		}
	}
	return &s
}

func TestWindowAllFunctionsFramesAndExclusions(t *testing.T) {
	input := buildSpoolRows(t, [][]qcell.Cell{
		{qcell.TextCell("p"), qcell.IntCell(1), qcell.IntCell(10), qcell.BoolCell(true)},
		{qcell.TextCell("p"), qcell.IntCell(2), qcell.NullCell(), qcell.BoolCell(true)},
		{qcell.TextCell("p"), qcell.IntCell(2), qcell.IntCell(20), qcell.BoolCell(false)},
		{qcell.TextCell("p"), qcell.IntCell(3), qcell.IntCell(30), qcell.BoolCell(true)},
	})
	defer input.Release()

	var budget qcell.IntermediateBudget
	budget.Begin(16 << 20)
	var exec Executor
	defer exec.Release()

	rowsFrame := Frame{
		Unit:  FrameRows,
		Start: FrameBound{Kind: UnboundedPreceding},
		End:   FrameBound{Kind: UnboundedFollowing},
	}
	groupsFrame := Frame{
		Unit:      FrameGroups,
		Start:     FrameBound{Kind: Preceding, Offset: 0},
		End:       FrameBound{Kind: Following, Offset: 0},
		Exclusion: ExcludeCurrentRow,
	}
	rangeFrame := Frame{
		Unit:  FrameRange,
		Start: FrameBound{Kind: Preceding, RangeOffset: qcell.Scalar{Kind: qcell.KindNumber, IsInt: true, Ival: 1, Num: []byte("1")}},
		End:   FrameBound{Kind: CurrentRow},
	}

	plan := &Plan{
		Partition: []int{0},
		Order:     []OrderKey{{Column: 1, Nulls: NullsLast}},
		Functions: []FunctionSpec{
			{Kind: NTile, Column: -1, Buckets: 2},
			{Kind: PercentRank, Column: -1},
			{Kind: CumeDist, Column: -1},
			{Kind: FirstValue, Column: 2, Frame: rowsFrame, NullTreatment: IgnoreNulls},
			{Kind: LastValue, Column: 2, Frame: rowsFrame, NullTreatment: IgnoreNulls},
			{Kind: NthValue, Column: 2, Nth: 2, Frame: rowsFrame, NullTreatment: IgnoreNulls},
			{Kind: Lead, Column: 2, Offset: 1, NullTreatment: IgnoreNulls, HasDefault: true, DefaultVal: qcell.Scalar{Kind: qcell.KindNumber, IsInt: true, Ival: -1}},
			{Kind: Count, Column: 2, Frame: rowsFrame, HasFilter: true, FilterColumn: 3},
			{Kind: Sum, Column: 2, Frame: rowsFrame, Distinct: true},
			{Kind: Avg, Column: 2, Frame: rowsFrame, Float: true},
			{Kind: Min, Column: 2, Frame: rowsFrame},
			{Kind: Max, Column: 2, Frame: rowsFrame},
			{Kind: Count, Column: -1, Frame: groupsFrame},
			{Kind: Sum, Column: 2, Frame: rangeFrame},
		},
	}

	if _, err := exec.Execute(input, plan, &budget, nil); err != nil {
		t.Fatal(err)
	}
	res := exec.Result()
	if res.Rows != 4 || res.ColumnCount() != len(plan.Functions) {
		t.Fatalf("unexpected shape: %dx%d", res.Rows, res.ColumnCount())
	}

	// NTILE(2): rows 0,1 -> 1; rows 2,3 -> 2
	for r, want := range []int64{1, 1, 2, 2} {
		if got := res.ScalarAt(0, r).Ival; got != want {
			t.Fatalf("NTILE row %d = %d, want %d", r, got, want)
		}
	}
	// PERCENT_RANK on [1,2,2,3]: [0, 1/3, 1/3, 1]
	wantPR := []float64{0, 1.0 / 3.0, 1.0 / 3.0, 1}
	for r, want := range wantPR {
		got, _ := res.ScalarAt(1, r).Float64OfNumber()
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("PERCENT_RANK row %d = %v, want %v", r, got, want)
		}
	}
	// CUME_DIST on [1,2,2,3]: [0.25, 0.75, 0.75, 1]
	wantCD := []float64{0.25, 0.75, 0.75, 1}
	for r, want := range wantCD {
		got, _ := res.ScalarAt(2, r).Float64OfNumber()
		if math.Abs(got-want) > 1e-9 {
			t.Fatalf("CUME_DIST row %d = %v, want %v", r, got, want)
		}
	}
	// FIRST_VALUE / LAST_VALUE / NTH_VALUE(2) IGNORE NULLS over [10, null, 20, 30]
	if got := res.ScalarAt(3, 0).Ival; got != 10 {
		t.Fatalf("FIRST_VALUE = %d, want 10", got)
	}
	if got := res.ScalarAt(4, 0).Ival; got != 30 {
		t.Fatalf("LAST_VALUE = %d, want 30", got)
	}
	if got := res.ScalarAt(5, 0).Ival; got != 20 {
		t.Fatalf("NTH_VALUE(2) = %d, want 20", got)
	}
	// LEAD(col, 1, -1) IGNORE NULLS: row 0 -> 20, row 3 -> -1
	if got := res.ScalarAt(6, 0).Ival; got != 20 {
		t.Fatalf("LEAD row 0 = %d, want 20", got)
	}
	if got := res.ScalarAt(6, 3).Ival; got != -1 {
		t.Fatalf("LEAD row 3 = %d, want -1", got)
	}
	// COUNT(col) FILTER (WHERE col3) -> 10, 30 => 2
	if got := res.ScalarAt(7, 0).Ival; got != 2 {
		t.Fatalf("COUNT FILTER = %d, want 2", got)
	}
	// SUM(DISTINCT col) -> 10+20+30 = 60
	if got := res.ScalarAt(8, 0).Ival; got != 60 {
		t.Fatalf("SUM DISTINCT = %d, want 60", got)
	}
	// AVG(float col) -> 20
	avgCell := res.ScalarAt(9, 0)
	var avg float64
	if avgCell.IsInt {
		avg = float64(avgCell.Ival)
	} else {
		avg, _ = avgCell.Float64OfNumber()
	}
	if math.Abs(avg-20) > 1e-9 {
		t.Fatalf("AVG = %+v (%v), want 20", avgCell, avg)
	}
	// MIN / MAX -> 10 / 30
	if res.ScalarAt(10, 0).Ival != 10 || res.ScalarAt(11, 0).Ival != 30 {
		t.Fatalf("MIN/MAX = %d/%d, want 10/30", res.ScalarAt(10, 0).Ival, res.ScalarAt(11, 0).Ival)
	}
	// GROUPS peer count EXCLUDE CURRENT ROW: [0, 1, 1, 0]
	for r, want := range []int64{0, 1, 1, 0} {
		if got := res.ScalarAt(12, r).Ival; got != want {
			t.Fatalf("GROUPS EXCLUDE CURRENT ROW row %d = %d, want %d", r, got, want)
		}
	}
	// RANGE [1 PRECEDING, CURRENT ROW]: row 0 -> 10, row 3 -> 50 (20+30)
	if res.ScalarAt(13, 0).Ival != 10 || res.ScalarAt(13, 3).Ival != 50 {
		t.Fatalf("RANGE SUM = %d, %d; want 10, 50", res.ScalarAt(13, 0).Ival, res.ScalarAt(13, 3).Ival)
	}

	// ResetResult keeps capacity and clears rows.
	exec.ResetResult()
	if exec.Result().Rows != 0 {
		t.Fatalf("after ResetResult rows = %d, want 0", exec.Result().Rows)
	}

	// Nil plan returns ErrWindowPlan.
	if _, err := exec.Execute(input, nil, &budget, nil); !errors.Is(err, ErrWindowPlan) {
		t.Fatalf("nil plan err = %v, want %v", err, ErrWindowPlan)
	}
}

func TestWindowCompareOrderHelpers(t *testing.T) {
	s := buildSpoolRows(t, [][]qcell.Cell{
		{qcell.IntCell(1)},
		{qcell.IntCell(2)},
		{qcell.NullCell()},
	})
	defer s.Release()

	ascFirst := OrderKey{Column: 0, Descending: false, Nulls: NullsFirst}
	descLast := OrderKey{Column: 0, Descending: true, Nulls: NullsLast}

	if got := CompareOrderCells(s, s.Columns[0].Cells[2], s.Columns[0].Cells[0], ascFirst); got >= 0 {
		t.Fatalf("NULLS FIRST expected null < 1, got %d", got)
	}
	if got := CompareOrderCells(s, s.Columns[0].Cells[2], s.Columns[0].Cells[0], descLast); got <= 0 {
		t.Fatalf("NULLS LAST expected null > 1, got %d", got)
	}
	if got := CompareOrderCells(s, s.Columns[0].Cells[0], s.Columns[0].Cells[1], ascFirst); got >= 0 {
		t.Fatalf("ASC expected 1 < 2, got %d", got)
	}
	if got := CompareOrderCells(s, s.Columns[0].Cells[0], s.Columns[0].Cells[1], descLast); got <= 0 {
		t.Fatalf("DESC expected 1 > 2, got %d", got)
	}
	if got := CompareOrderValues(s.ScalarAt(0, 0), s.ScalarAt(0, 1), descLast); got <= 0 {
		t.Fatalf("CompareOrderValues DESC expected 1 > 2, got %d", got)
	}
}

func TestWindowParallelExecutionDeterminismAndCancel(t *testing.T) {
	const rows = windowParallelDefaultMinRows + 256
	data := make([][]qcell.Cell, rows)
	for i := range rows {
		data[i] = []qcell.Cell{
			qcell.IntCell(int64(i % 16)),
			qcell.IntCell(int64((i * 37) % 100)),
			qcell.IntCell(int64(i % 50)),
		}
	}
	input := buildSpoolRows(t, data)
	defer input.Release()

	plan := &Plan{
		Partition: []int{0},
		Order:     []OrderKey{{Column: 1, Nulls: NullsLast}},
		Functions: []FunctionSpec{
			{Kind: RowNumber, Column: -1},
			{Kind: Rank, Column: -1},
			{Kind: Sum, Column: 2, Frame: Frame{Unit: FrameRows, Start: FrameBound{Kind: UnboundedPreceding}, End: FrameBound{Kind: CurrentRow}}},
		},
	}

	var b1, b2 qcell.IntermediateBudget
	b1.Begin(64 << 20)
	b2.Begin(64 << 20)
	var e1, e2 Executor
	defer e1.Release()
	defer e2.Release()

	if _, err := e1.Execute(input, plan, &b1, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e2.Execute(input, plan, &b2, nil); err != nil {
		t.Fatal(err)
	}
	for c := range 3 {
		for r := range rows {
			if e1.Result().ScalarAt(c, r).Ival != e2.Result().ScalarAt(c, r).Ival {
				t.Fatalf("non-deterministic output at col %d row %d", c, r)
			}
		}
	}

	// Cooperative cancellation.
	var cancel qcell.CancelFlag
	cancel.Cancel()
	if _, err := e1.Execute(input, plan, &b1, &cancel); !errors.Is(err, qcell.ErrCanceled) {
		t.Fatalf("cancel err = %v, want %v", err, qcell.ErrCanceled)
	}

	// Plan scratch slices are reused across calls.
	if cap(e1.orderScratch) == 0 || cap(e1.funcScratch) == 0 {
		t.Fatal("expected Executor plan scratch slices to be warmed")
	}
	beforeOrder := slices.Clone(e1.orderScratch)
	if len(beforeOrder) != 1 || beforeOrder[0].column != 1 {
		t.Fatalf("unexpected cached orderScratch: %+v", beforeOrder)
	}
}
