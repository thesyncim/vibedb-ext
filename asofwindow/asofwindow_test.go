package asofwindow

import (
	"fmt"
	"slices"
	"testing"
)

func TestASOFJoinDirectionsAndTolerance(t *testing.T) {
	lTS := []int64{5, 10, 15, 25, 40}
	rTS := []int64{10, 20, 30}
	var dst []int32

	got := ASOFJoinInto(nil, lTS, nil, rTS, ASOFBackward, -1, dst)
	if !slices.Equal(got, []int32{-1, 0, 0, 1, 2}) {
		t.Fatalf("backward: got %v", got)
	}
	got = ASOFJoinInto(nil, lTS, nil, rTS, ASOFForward, -1, got)
	if !slices.Equal(got, []int32{0, 0, 1, 2, -1}) {
		t.Fatalf("forward: got %v", got)
	}
	got = ASOFJoinInto(nil, lTS, nil, rTS, ASOFNearest, -1, got)
	if !slices.Equal(got, []int32{0, 0, 0, 1, 2}) {
		t.Fatalf("nearest: got %v", got)
	}
	got = ASOFJoinInto(nil, lTS, nil, rTS, ASOFBackward, 5, got)
	if !slices.Equal(got, []int32{-1, 0, 0, 1, -1}) {
		t.Fatalf("backward tol=5: got %v", got)
	}
}

func TestSlidingMinMaxAndRangeWindow(t *testing.T) {
	vals := []int64{4, 2, 5, 1, 3}
	var sc ASOFWindowScratch
	minDst := make([]int64, len(vals))
	maxDst := make([]int64, len(vals))
	minOut, maxOut := SlidingMinMaxInto(vals, 3, minDst, maxDst, &sc)
	if !slices.Equal(minOut, []int64{4, 2, 2, 1, 1}) || !slices.Equal(maxOut, []int64{4, 4, 5, 5, 5}) {
		t.Fatalf("sliding min=%v max=%v", minOut, maxOut)
	}
	allocs := testing.AllocsPerRun(50, func() {
		SlidingMinMaxInto(vals, 3, minDst, maxDst, &sc)
	})
	if allocs != 0 {
		t.Fatalf("SlidingMinMaxInto warm allocs=%v want 0", allocs)
	}

	ts := []int64{10, 12, 15, 20}
	rvals := []int64{1, 2, 3, 4}
	aggDst := make([]RangeWindowAggRow, len(ts))
	agg := RangeWindowAggInto(nil, ts, rvals, 3, 0, aggDst, &sc)
	if agg[1].Count != 2 || agg[1].Sum != 3 || agg[1].Min != 1 || agg[1].Max != 2 {
		t.Fatalf("range agg[1]=%+v", agg[1])
	}
	if agg[3].Count != 1 || agg[3].Sum != 4 {
		t.Fatalf("range agg[3]=%+v", agg[3])
	}
}

func FuzzASOFJoin(f *testing.F) {
	f.Add([]byte{1, 3, 5}, []byte{2, 4})
	f.Fuzz(func(t *testing.T, l, r []byte) {
		lTS := make([]int64, len(l))
		rTS := make([]int64, len(r))
		for i, b := range l {
			lTS[i] = int64(b)
		}
		for i, b := range r {
			rTS[i] = int64(b)
		}
		slices.Sort(lTS)
		slices.Sort(rTS)
		for _, dir := range []ASOFDirection{ASOFBackward, ASOFForward, ASOFNearest} {
			out := ASOFJoinInto(nil, lTS, nil, rTS, dir, -1, nil)
			if len(out) != len(lTS) {
				t.Fatalf("len mismatch: %d != %d", len(out), len(lTS))
			}
			for _, idx := range out {
				if idx < -1 || int(idx) >= len(rTS) {
					t.Fatalf("out of range index %d", idx)
				}
			}
		}
	})
}

func ExampleASOFJoinInto() {
	out := ASOFJoinInto(nil, []int64{5, 10, 22}, nil, []int64{10, 20}, ASOFBackward, -1, nil)
	fmt.Println(out)
	// Output: [-1 0 1]
}
