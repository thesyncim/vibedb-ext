// Package windowkernel implements a pure-Go, zero-unsafe, single-owner SQL
// window-function execution kernel supporting ROW_NUMBER, RANK, DENSE_RANK,
// LAG, LEAD, COUNT, SUM, AVG, MIN, MAX, NTILE, PERCENT_RANK, CUME_DIST,
// FIRST_VALUE, LAST_VALUE, and NTH_VALUE with PARTITION BY, ORDER BY,
// ROWS/GROUPS/RANGE frames, EXCLUDE, DISTINCT, FILTER, NULLS FIRST/LAST,
// IGNORE/RESPECT NULLS, LSD radix sort, and parallel partition evaluation.
package windowkernel

import "github.com/thesyncim/vibedb-ext/qcell"

// FunctionKind identifies a window function.
type FunctionKind = windowFunctionKind

const (
	RowNumber   FunctionKind = windowRowNumber
	Rank        FunctionKind = windowRank
	DenseRank   FunctionKind = windowDenseRank
	Lag         FunctionKind = windowLag
	Lead        FunctionKind = windowLead
	Count       FunctionKind = windowCount
	Sum         FunctionKind = windowSum
	Avg         FunctionKind = windowAvg
	Min         FunctionKind = windowMin
	Max         FunctionKind = windowMax
	NTile       FunctionKind = windowNTile
	PercentRank FunctionKind = windowPercentRank
	CumeDist    FunctionKind = windowCumeDist
	FirstValue  FunctionKind = windowFirstValue
	LastValue   FunctionKind = windowLastValue
	NthValue    FunctionKind = windowNthValue
)

// NullOrder specifies NULLS FIRST or NULLS LAST ordering.
type NullOrder = windowNullOrder

const (
	NullsFirst NullOrder = windowNullsFirst
	NullsLast  NullOrder = windowNullsLast
)

// FrameUnit selects ROWS, GROUPS, or RANGE framing.
type FrameUnit = windowFrameUnit

const (
	FrameRows   FrameUnit = windowFrameRows
	FrameGroups FrameUnit = windowFrameGroups
	FrameRange  FrameUnit = windowFrameRange
)

// FrameBoundKind selects a window frame boundary.
type FrameBoundKind = windowFrameBoundKind

const (
	UnboundedPreceding FrameBoundKind = windowUnboundedPreceding
	Preceding          FrameBoundKind = windowPreceding
	CurrentRow         FrameBoundKind = windowCurrentRow
	Following          FrameBoundKind = windowFollowing
	UnboundedFollowing FrameBoundKind = windowUnboundedFollowing
)

// FrameExclusion selects a SQL window EXCLUDE clause.
type FrameExclusion = windowFrameExclusion

const (
	ExcludeNoOthers   FrameExclusion = windowExcludeNoOthers
	ExcludeCurrentRow FrameExclusion = windowExcludeCurrentRow
	ExcludeGroup      FrameExclusion = windowExcludeGroup
	ExcludeTies       FrameExclusion = windowExcludeTies
)

// NullTreatment selects RESPECT NULLS or IGNORE NULLS.
type NullTreatment = windowNullTreatment

const (
	RespectNulls NullTreatment = windowRespectNulls
	IgnoreNulls  NullTreatment = windowIgnoreNulls
)

// OrderKey specifies one ORDER BY column, direction, and NULL placement.
type OrderKey struct {
	Column     int
	Descending bool
	Nulls      NullOrder
}

// FrameBound describes one endpoint of a window frame.
type FrameBound struct {
	Kind        FrameBoundKind
	Offset      int
	RangeOffset qcell.Scalar
}

// Frame describes a SQL window frame clause.
type Frame struct {
	Unit      FrameUnit
	Start     FrameBound
	End       FrameBound
	Exclusion FrameExclusion
}

// FunctionSpec describes one window function evaluated over a Plan's partitions.
type FunctionSpec struct {
	Kind          FunctionKind
	Column        int
	Offset        int
	Buckets       int
	Nth           int
	Frame         Frame
	DefaultVal    qcell.Scalar
	HasDefault    bool
	NullTreatment NullTreatment
	FromLast      bool
	HasFilter     bool
	FilterColumn  int
	Distinct      bool
	Float         bool
	Order         qcell.ExtremeOrder
}

// Plan describes one window evaluation pass (borrowed synchronously during Execute).
type Plan struct {
	Partition []int
	Order     []OrderKey
	Functions []FunctionSpec
}

// Exported windowkernel sentinel errors.
var (
	ErrWindowInput = errWindowInput
	ErrWindowPlan  = errWindowPlan
	ErrWindowFrame = errWindowFrame
	ErrWindowSize  = errWindowSize
	ErrWindowAlias = errWindowAlias
)

// Executor is a reusable, single-owner window-function operator.
type Executor struct {
	inner        windowExecutor
	orderScratch []windowOrderKey
	funcScratch  []windowFunctionSpec
}

// Execute runs plan over input under budget and cancel, returning the retained
// byte charge. Results are available on Result() until the next Execute,
// ResetResult, or Release.
func (e *Executor) Execute(input *qcell.Spool, plan *Plan, budget *qcell.IntermediateBudget, cancel *qcell.CancelFlag) (int64, error) {
	if plan == nil {
		return 0, errWindowPlan
	}
	if cap(e.orderScratch) < len(plan.Order) {
		e.orderScratch = make([]windowOrderKey, len(plan.Order))
	}
	order := e.orderScratch[:len(plan.Order)]
	for i, k := range plan.Order {
		order[i] = windowOrderKey{column: k.Column, descending: k.Descending, nulls: k.Nulls}
	}
	if cap(e.funcScratch) < len(plan.Functions) {
		e.funcScratch = make([]windowFunctionSpec, len(plan.Functions))
	}
	funcs := e.funcScratch[:len(plan.Functions)]
	for i, f := range plan.Functions {
		funcs[i] = windowFunctionSpec{
			kind:    f.Kind,
			column:  f.Column,
			offset:  f.Offset,
			buckets: f.Buckets,
			nth:     f.Nth,
			frame: windowRowsFrame{
				unit:      f.Frame.Unit,
				start:     windowFrameBound{kind: f.Frame.Start.Kind, offset: f.Frame.Start.Offset, rangeOffset: f.Frame.Start.RangeOffset},
				end:       windowFrameBound{kind: f.Frame.End.Kind, offset: f.Frame.End.Offset, rangeOffset: f.Frame.End.RangeOffset},
				exclusion: f.Frame.Exclusion,
			},
			defaultVal:    f.DefaultVal,
			hasDefault:    f.HasDefault,
			nullTreatment: f.NullTreatment,
			fromLast:      f.FromLast,
			hasFilter:     f.HasFilter,
			filterColumn:  f.FilterColumn,
			distinct:      f.Distinct,
			float:         f.Float,
			order:         f.Order,
		}
	}
	wp := windowPlan{partition: plan.Partition, order: order, functions: funcs}
	return e.inner.execute(input, &wp, budget, cancel)
}

// Result returns the output Spool indexed by original input row ordinal.
func (e *Executor) Result() *qcell.Spool { return &e.inner.result }

// ResetResult clears the output Spool while retaining backing capacity for reuse.
func (e *Executor) ResetResult() { e.inner.result.Reset() }

// Release drops all retained buffers.
func (e *Executor) Release() {
	e.inner.release()
	e.orderScratch = nil
	e.funcScratch = nil
}

// CompareOrderCells compares two cells belonging to owner under key's direction
// and NULL placement rules.
func CompareOrderCells(owner *qcell.Spool, left, right qcell.SpoolCell, key OrderKey) int {
	return compareWindowOrderCells(owner, left, right, windowOrderKey{
		column:     key.Column,
		descending: key.Descending,
		nulls:      key.Nulls,
	})
}

// CompareOrderValues compares two decoded scalars under key's direction and
// NULL placement rules.
func CompareOrderValues(left, right qcell.Scalar, key OrderKey) int {
	return compareWindowOrderValues(left, right, windowOrderKey{
		column:     key.Column,
		descending: key.Descending,
		nulls:      key.Nulls,
	})
}
