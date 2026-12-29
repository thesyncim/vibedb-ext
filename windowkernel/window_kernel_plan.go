package windowkernel

import (
	"github.com/thesyncim/vibedb-ext/qcell"

	"fmt"
	"math"

	"github.com/thesyncim/vibedb-ext/filterterm"
)

type windowExecutionShape struct {
	rows              int
	functions         int
	needsDeque        bool
	needsRadixPart    bool
	needsRadixOrd     bool
	intDequeCap       int
	extremaEntries    int
	needsGroups       bool
	needsNonNull      bool
	distinctSlots     int
	distinctEntries   int
	aggregateBytes    int64
	numberOutputBytes int
	negativeBytes     int
	workCharge        int64
}

// execute computes every function in a single walk without exposing partially
// populated output. Workspace admission precedes workspace growth, fixed cell
// matrix admission precedes result allocation, payload bytes are reserved in
// amortized quanta before result data grows (with unused slack released on
// completion), and all reservations unwind on failure.
// The returned charge remains in frame until the caller finishes consuming
// result and releases it, matching qcell.Spool.materialize and setExecutor.
// errWindowAlias is rejected before reset so an aliased input is preserved.
func measureWindowExecution(input *qcell.Spool,
	plan *windowPlan,
	cancel *qcell.CancelFlag,
) (windowExecutionShape, error) {
	columns, err := validateWindowInputs(input, plan, cancel)
	if err != nil {
		return windowExecutionShape{}, err
	}
	shape := windowExecutionShape{rows: input.Rows, functions: len(plan.functions)}
	var maxNumberBytes int
	var maxCompactWeight int64
	var needsExact, needsNumberBuffers, sawNumber bool
	for at, function := range plan.functions {
		if err := measureWindowFunction(input,
			plan, function, at, columns, &shape,
			&maxNumberBytes, &maxCompactWeight, &needsExact, &needsNumberBuffers, &sawNumber, cancel,
		); err != nil {
			return windowExecutionShape{}, err
		}
	}
	if err := shape.computeWorkCharge(input.DataBytes(), plan, needsExact, needsNumberBuffers, sawNumber, maxNumberBytes, maxCompactWeight); err != nil {
		return windowExecutionShape{}, err
	}
	return shape, cancel.Err()
}

func validateWindowInputs(input *qcell.Spool, plan *windowPlan, cancel *qcell.CancelFlag) (int, error) {
	if input == nil || plan == nil {
		return 0, fmt.Errorf("%w: nil input or plan", errWindowInput)
	}
	if input.Rows < 0 || input.PlannedData < 0 || input.DataBytes() != input.PlannedData {
		return 0, errWindowInput
	}
	for column := range input.Columns {
		if len(input.Columns[column].Cells) != input.Rows {
			return 0, fmt.Errorf(
				"%w: column %d has %d cells for %d rows",
				errWindowInput, column, len(input.Columns[column].Cells), input.Rows,
			)
		}
	}
	columns := len(input.Columns)
	for at, column := range plan.partition {
		if err := cancel.Checkpoint(at); err != nil {
			return 0, err
		}
		if column < 0 || column >= columns {
			return 0, fmt.Errorf("%w: PARTITION BY column %d", errWindowPlan, column)
		}
	}
	for at, key := range plan.order {
		if err := cancel.Checkpoint(at); err != nil {
			return 0, err
		}
		if key.column < 0 || key.column >= columns || key.nulls > windowNullsLast {
			return 0, fmt.Errorf("%w: ORDER BY key %d", errWindowPlan, at)
		}
	}
	return columns, nil
}

func measureWindowFunction(input *qcell.Spool,
	plan *windowPlan,
	function windowFunctionSpec,
	at, columns int,
	shape *windowExecutionShape,
	maxNumberBytes *int,
	maxCompactWeight *int64,
	needsExact, needsNumberBuffers, sawNumber *bool,
	cancel *qcell.CancelFlag,
) error {
	if err := cancel.Checkpoint(at); err != nil {
		return err
	}
	if function.kind > windowNthValue || function.offset < 0 ||
		function.buckets < 0 || function.nth < 0 ||
		function.nullTreatment > windowIgnoreNulls {
		return fmt.Errorf("%w: function %d", errWindowPlan, at)
	}
	aggregateFunction := windowFunctionIsAggregate(function.kind)
	if !aggregateFunction &&
		(function.hasFilter || function.filterColumn != 0 || function.distinct) {
		return fmt.Errorf("%w: function %d has aggregate metadata", errWindowPlan, at)
	}
	if aggregateFunction {
		if !function.hasFilter && function.filterColumn != 0 ||
			function.hasFilter && (function.filterColumn < 0 || function.filterColumn >= columns) ||
			function.distinct && function.kind == windowCount && function.column < 0 {
			return fmt.Errorf("%w: aggregate function %d metadata", errWindowPlan, at)
		}
		if function.hasFilter {
			for row := range input.Columns[function.filterColumn].Cells {
				if err := cancel.Checkpoint(row); err != nil {
					return err
				}
				if kind := input.KindAt(function.filterColumn, row); kind != qcell.KindNull && kind != qcell.KindBool {
					return fmt.Errorf("%w: FILTER row %d is not boolean", errWindowPlan, row)
				}
			}
		}
		if function.distinct && function.kind != windowMin && function.kind != windowMax {
			shape.distinctEntries = shape.rows
		}
	}
	hasNoNavOrDefault := function.offset == 0 && function.buckets == 0 && function.nth == 0 &&
		!function.hasDefault && function.nullTreatment == windowRespectNulls && !function.fromLast
	switch function.kind {
	case windowRowNumber, windowRank, windowDenseRank, windowPercentRank, windowCumeDist:
		if function.column != -1 || !hasNoNavOrDefault {
			return fmt.Errorf("%w: ranking function %d has input column", errWindowPlan, at)
		}
		if function.kind == windowPercentRank || function.kind == windowCumeDist {
			*needsNumberBuffers = true
		}
	case windowNTile:
		if function.column != -1 || function.offset != 0 || function.buckets <= 0 ||
			function.nth != 0 || function.hasDefault ||
			function.nullTreatment != windowRespectNulls || function.fromLast {
			return fmt.Errorf("%w: NTILE function %d metadata", errWindowPlan, at)
		}
	case windowLag, windowLead:
		if function.column < 0 || function.column >= columns ||
			function.buckets != 0 || function.nth != 0 || function.fromLast {
			return fmt.Errorf("%w: offset function %d column", errWindowPlan, at)
		}
		shape.needsNonNull = shape.needsNonNull || function.nullTreatment == windowIgnoreNulls
	case windowCount:
		if function.column < -1 || function.column >= columns || !hasNoNavOrDefault {
			return fmt.Errorf("%w: COUNT function %d column", errWindowPlan, at)
		}
	case windowSum, windowAvg, windowMin, windowMax:
		if function.column < 0 || function.column >= columns || !hasNoNavOrDefault {
			return fmt.Errorf("%w: aggregate function %d column", errWindowPlan, at)
		}
		if function.kind != windowMin && function.kind != windowMax {
			*needsExact = true
			for row := range input.Columns[function.column].Cells {
				if err := cancel.Checkpoint(row); err != nil {
					return err
				}
				if input.KindAt(function.column, row) != qcell.KindNumber {
					continue
				}
				measureWindowNumber(qcell.Scalar{Num: input.RawAt(function.column, row)}, sawNumber, maxNumberBytes, maxCompactWeight)
			}
		}
	case windowFirstValue, windowLastValue, windowNthValue:
		if function.column < 0 || function.column >= columns ||
			function.offset != 0 || function.buckets != 0 || function.hasDefault ||
			(function.kind == windowNthValue) != (function.nth > 0) ||
			(function.fromLast && function.kind != windowNthValue) {
			return fmt.Errorf("%w: value function %d metadata", errWindowPlan, at)
		}
		shape.needsNonNull = shape.needsNonNull || function.nullTreatment == windowIgnoreNulls
	}
	if !windowFunctionUsesFrame(function.kind) {
		return nil
	}
	if err := validateWindowFramePlan(function.frame, len(plan.order)); err != nil {
		return err
	}
	if function.kind == windowMin || function.kind == windowMax {
		if function.frame.exclusion == windowExcludeNoOthers {
			shape.needsDeque = true
			if function.frame.unit == windowFrameRows && !function.hasFilter && !function.distinct && function.order == qcell.ExtremeJSON {
				shape.intDequeCap = max(shape.intDequeCap, windowRowsFrameDequeCap(function.frame, shape.rows))
			}
		} else {
			entries, ok := windowExtremaEntries(shape.rows)
			if !ok {
				return errWindowSize
			}
			shape.extremaEntries = max(shape.extremaEntries, entries)
		}
	}
	shape.needsGroups = shape.needsGroups || windowFrameNeedsGroups(function.frame)
	if function.frame.unit != windowFrameRange || !windowFrameHasOffset(function.frame) {
		return nil
	}
	*needsExact = true
	*needsNumberBuffers = true
	orderCol := plan.order[0].column
	for row := range input.Columns[orderCol].Cells {
		if err := cancel.Checkpoint(row); err != nil {
			return err
		}
		kind := input.KindAt(orderCol, row)
		if kind == qcell.KindNull {
			continue
		}
		if kind != qcell.KindNumber {
			return fmt.Errorf("%w: RANGE ORDER BY row %d is not numeric", errWindowPlan, row)
		}
		measureWindowNumber(input.ScalarAt(orderCol, row), sawNumber, maxNumberBytes, maxCompactWeight)
	}
	if function.frame.start.kind == windowPreceding || function.frame.start.kind == windowFollowing {
		measureWindowNumber(function.frame.start.rangeOffset, sawNumber, maxNumberBytes, maxCompactWeight)
	}
	if function.frame.end.kind == windowPreceding || function.frame.end.kind == windowFollowing {
		measureWindowNumber(function.frame.end.rangeOffset, sawNumber, maxNumberBytes, maxCompactWeight)
	}
	return nil
}

func (shape *windowExecutionShape) computeWorkCharge(
	dataBytes int,
	plan *windowPlan,
	needsExact, needsNumberBuffers, sawNumber bool,
	maxNumberBytes int,
	maxCompactWeight int64,
) error {
	if plan.eligibleForRadix() {
		shape.needsRadixPart = len(plan.partition) == 1
		shape.needsRadixOrd = len(plan.order) == 1
	}
	intBytes := qcell.SaturatedProduct(int64(shape.rows), windowIntSize)
	work := qcell.SaturatedBytes(intBytes, intBytes) // order and stable-sort scratch
	if shape.needsRadixPart {
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.rows), 9))
	}
	if shape.needsRadixOrd {
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.rows), 9))
	}
	if shape.needsDeque {
		work = qcell.SaturatedBytes(work, intBytes)
	}
	if shape.intDequeCap != 0 {
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.intDequeCap), int64(4+8)))
	}
	if shape.extremaEntries != 0 {
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.extremaEntries), windowIntSize))
	}
	if shape.needsGroups {
		if shape.rows == math.MaxInt {
			return errWindowSize
		}
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.rows+1), windowIntSize))
	}
	if shape.needsNonNull {
		work = qcell.SaturatedBytes(work, intBytes)
	}
	if shape.distinctEntries != 0 {
		var err error
		shape.distinctSlots, err = windowDistinctCapacity(shape.distinctEntries)
		if err != nil {
			return err
		}
		work = qcell.SaturatedBytes(work, qcell.SaturatedBytes(int64(shape.distinctSlots), 16))
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.distinctSlots), windowU32Size))
		work = qcell.SaturatedBytes(work, qcell.SaturatedProduct(int64(shape.distinctEntries), windowDistinctEntrySize))
	}
	if needsNumberBuffers {
		shape.numberOutputBytes = 512
		shape.negativeBytes = 34 + 2
	}
	if needsExact && sawNumber {
		base := qcell.SaturatedBytes(int64(dataBytes), qcell.SaturatedBytes(int64(shape.rows), maxCompactWeight))
		base = qcell.SaturatedBytes(base, qcell.SaturatedBytes(int64(maxNumberBytes), 34+256))
		shape.aggregateBytes = min(qcell.SaturatedBytes(4*aggregateAccBaseBytes, qcell.SaturatedProduct(base, 16)), qcell.NoByteLimit)
		// AVG prints up to numeric's maximum display scale of fraction digits beside the sum's own digits.
		outputBound := qcell.SaturatedBytes(
			qcell.SaturatedBytes(int64(maxNumberBytes), 256+numericMaxDisplayScale),
			min(maxCompactWeight, maxFixedAggregateJSON),
		)
		if outputBound > int64(math.MaxInt) || maxNumberBytes >= math.MaxInt {
			return errWindowSize
		}
		shape.numberOutputBytes = max(shape.numberOutputBytes, max(int(outputBound), 512))
		shape.negativeBytes = max(maxNumberBytes+1, max(shape.numberOutputBytes+1, 34+2))
		work = qcell.SaturatedBytes(work, shape.aggregateBytes)
	}
	if shape.numberOutputBytes != 0 {
		work = qcell.SaturatedBytes(work, int64(shape.numberOutputBytes))
		work = qcell.SaturatedBytes(work, int64(shape.negativeBytes))
	}
	if work == math.MaxInt64 || shape.aggregateBytes == math.MaxInt64 {
		return errWindowSize
	}
	shape.workCharge = work
	return nil
}

func validateWindowFrame(frame windowRowsFrame, orderKeyCount ...int) error {
	if len(orderKeyCount) > 1 {
		return errWindowFrame
	}
	count := -1
	if len(orderKeyCount) == 1 {
		count = orderKeyCount[0]
	}
	return validateWindowFramePlan(frame, count)
}

func validateWindowFramePlan(frame windowRowsFrame, orderKeys int) error {
	if frame.unit > windowFrameRange || frame.exclusion > windowExcludeTies ||
		frame.start.kind > windowUnboundedFollowing || frame.end.kind > windowUnboundedFollowing {
		return errWindowFrame
	}
	if frame.start.kind == windowUnboundedFollowing ||
		frame.end.kind == windowUnboundedPreceding {
		return errWindowFrame
	}
	if !validateWindowFrameBound(frame.unit, frame.start) ||
		!validateWindowFrameBound(frame.unit, frame.end) {
		return errWindowFrame
	}
	if frame.unit == windowFrameRange && windowFrameHasOffset(frame) && orderKeys != 1 {
		return errWindowFrame
	}
	if compareWindowBounds(frame.unit, frame.start, frame.end) > 0 {
		return errWindowFrame
	}
	return nil
}

func validateWindowFrameBound(unit windowFrameUnit, bound windowFrameBound) bool {
	bounded := bound.kind == windowPreceding || bound.kind == windowFollowing
	if unit == windowFrameRange {
		if !bounded {
			return bound.offset == 0 && windowScalarUnset(bound.rangeOffset)
		}
		if bound.offset != 0 || bound.rangeOffset.Kind != qcell.KindNumber ||
			len(bound.rangeOffset.Num) == 0 {
			return false
		}
		offset := filterterm.ParseDecimal(bound.rangeOffset.Num)
		return offset.Zero || !offset.Neg
	}
	if !windowScalarUnset(bound.rangeOffset) {
		return false
	}
	if !bounded {
		return bound.offset == 0
	}
	return bound.offset >= 0
}

func windowScalarUnset(value qcell.Scalar) bool {
	return value.Kind == qcell.KindNull && !value.Bval && len(value.Num) == 0 &&
		!value.IsInt && value.Ival == 0 && value.Sval == "" && value.Raw == nil
}

func windowFrameHasOffset(frame windowRowsFrame) bool {
	return frame.start.kind == windowPreceding || frame.start.kind == windowFollowing ||
		frame.end.kind == windowPreceding || frame.end.kind == windowFollowing
}

func windowFrameNeedsGroups(frame windowRowsFrame) bool {
	return frame.unit == windowFrameGroups || frame.unit == windowFrameRange ||
		frame.exclusion == windowExcludeGroup || frame.exclusion == windowExcludeTies
}

func compareWindowBounds(unit windowFrameUnit, left, right windowFrameBound) int {
	left = normalizeZeroWindowBound(left)
	right = normalizeZeroWindowBound(right)
	if left.kind != right.kind {
		if left.kind < right.kind {
			return -1
		}
		return 1
	}
	switch left.kind {
	case windowPreceding:
		if unit == windowFrameRange {
			return qcell.CompareScalar(right.rangeOffset, left.rangeOffset)
		}
		return compareInts(right.offset, left.offset)
	case windowFollowing:
		if unit == windowFrameRange {
			return qcell.CompareScalar(left.rangeOffset, right.rangeOffset)
		}
		return compareInts(left.offset, right.offset)
	default:
		return 0
	}
}

func normalizeZeroWindowBound(bound windowFrameBound) windowFrameBound {
	zero := bound.offset == 0
	if bound.rangeOffset.Kind == qcell.KindNumber {
		zero = filterterm.ParseDecimal(bound.rangeOffset.Num).Zero
	}
	if (bound.kind == windowPreceding || bound.kind == windowFollowing) && zero {
		bound.kind = windowCurrentRow
	}
	return bound
}

func compareInts(left, right int) int {
	switch {
	case left < right:
		return -1
	case left > right:
		return 1
	default:
		return 0
	}
}

func measureWindowNumber(
	value qcell.Scalar,
	sawNumber *bool,
	maxNumberBytes *int,
	maxCompactWeight *int64,
) {
	*sawNumber = true
	*maxNumberBytes = max(*maxNumberBytes, len(value.Num))
	d := filterterm.ParseDecimal(value.Num)
	if d.Zero || d.Weight.Wide {
		return
	}
	weight := d.Weight.Compact
	if weight < 0 {
		if weight == math.MinInt64 {
			weight = math.MaxInt64
		} else {
			weight = -weight
		}
	}
	*maxCompactWeight = max(*maxCompactWeight, weight)
}
