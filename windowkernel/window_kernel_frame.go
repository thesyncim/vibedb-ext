package windowkernel

import (
	"github.com/thesyncim/vibedb-ext/qcell"

	"math"
	"math/big"
	"strconv"

	"github.com/thesyncim/vibedb-ext/filterterm"
)

// windowFrameSelection is one contiguous frame with at most one contiguous
// exclusion. EXCLUDE TIES keeps the current row inside that excluded peer run.
// This representation is sufficient for every SQL frame exclusion while
// keeping row loops allocation-free and allowing sliding aggregates to retain
// their contiguous base-frame state.
type windowFrameSelection struct {
	lo, hi         int
	skipLo, skipHi int
	keep           int
}

func (s windowFrameSelection) excluded(position int) bool {
	return position >= s.skipLo && position < s.skipHi && position != s.keep
}

func (s windowFrameSelection) count() int {
	count := s.hi - s.lo - (s.skipHi - s.skipLo)
	if s.keep >= s.skipLo && s.keep < s.skipHi {
		count++
	}
	return count
}

func (s windowFrameSelection) positionAt(ordinal int) (int, bool) {
	if ordinal < 0 || ordinal >= s.count() {
		return 0, false
	}
	first := s.skipLo - s.lo
	if ordinal < first {
		return s.lo + ordinal, true
	}
	ordinal -= first
	if s.keep >= s.skipLo && s.keep < s.skipHi {
		if ordinal == 0 {
			return s.keep, true
		}
		ordinal--
	}
	return s.skipHi + ordinal, true
}

func windowTile(position, rows, buckets int) (int, error) {
	if rows <= 0 || position < 0 || position >= rows || buckets <= 0 {
		return 0, errWindowPlan
	}
	base, extra := rows/buckets, rows%buckets
	if base == 0 {
		return position + 1, nil
	}
	if extra != 0 && base+1 > math.MaxInt/extra {
		return 0, errWindowSize
	}
	cutoff := (base + 1) * extra
	if position < cutoff {
		return position/(base+1) + 1, nil
	}
	return extra + (position-cutoff)/base + 1, nil
}

func (e *windowExecutor) windowRatioCell(numerator, denominator int) (qcell.Cell, error) {
	if numerator < 0 || denominator <= 0 {
		return qcell.Cell{}, errWindowSize
	}
	if numerator == 0 {
		e.numberOut = append(e.numberOut[:0], '0')
		return qcell.Cell{
			Kind: qcell.KindNumber, Flag: 0,
			Raw: e.numberOut, Word: 0,
		}, nil
	}
	e.numberOut = strconv.AppendUint(e.numberOut[:0], uint64(numerator), 10)
	cell, ok, err := e.divideWindowRatio(e.numberOut, uint64(denominator))
	if err != nil {
		return qcell.Cell{}, err
	}
	if !ok {
		return qcell.Cell{}, errWindowSize
	}
	return cell, nil
}

func windowIntegerCell(value int) qcell.Cell {
	return qcell.IntCell(int64(value))
}

func windowOffsetPosition(position, rows, offset int, lead bool) (int, bool) {
	if lead {
		if offset > rows-1-position {
			return 0, false
		}
		return position + offset, true
	}
	if offset > position {
		return 0, false
	}
	return position - offset, true
}

// buildWindowNonNull records partition-local sorted positions. The retained
// buffer is shared by navigation functions and rebuilt for each partition,
// bounding workspace to one integer per input row regardless of function
// count. Explicit null and the engine's missing marker both have qcell.KindNull.
func (e *windowExecutor) buildWindowNonNull(
	input *qcell.Spool,
	column, start, end int,
	cancel *qcell.CancelFlag,
) error {
	e.nonNull = e.nonNull[:0]
	for position := 0; position < end-start; position++ {
		if err := cancel.Checkpoint(position); err != nil {
			return err
		}
		if input.KindAt(column, e.order[start+position]) != qcell.KindNull {
			e.nonNull = append(e.nonNull, position)
		}
	}
	return cancel.Err()
}

func windowLowerBound(positions []int, target int) int {
	lo, hi := 0, len(positions)
	for lo < hi {
		middle := lo + (hi-lo)/2
		if positions[middle] < target {
			lo = middle + 1
		} else {
			hi = middle
		}
	}
	return lo
}

func windowNonNullOffsetPosition(
	positions []int,
	position, offset int,
	lead bool,
) (int, bool) {
	// Offset zero names the current row; null treatment cannot move it because
	// no intervening value is counted. Existing physical plans permit zero.
	if offset == 0 {
		return position, true
	}
	at := windowLowerBound(positions, position)
	if lead {
		if at < len(positions) && positions[at] == position {
			at++
		}
		remaining := len(positions) - at
		if offset > remaining {
			return 0, false
		}
		return positions[at+offset-1], true
	}
	if offset > at {
		return 0, false
	}
	return positions[at-offset], true
}

func windowValuePosition(
	function windowFunctionSpec,
	selection windowFrameSelection,
	nonNull []int,
) (int, bool) {
	ordinal, fromLast := 0, false
	switch function.kind {
	case windowLastValue:
		fromLast = true
	case windowNthValue:
		ordinal = function.nth - 1
		fromLast = function.fromLast
	}
	if function.nullTreatment == windowIgnoreNulls {
		return windowSelectedNonNullPosition(nonNull, selection, ordinal, fromLast)
	}
	if fromLast {
		ordinal = selection.count() - 1 - ordinal
	}
	return selection.positionAt(ordinal)
}

// windowSelectedNonNullPosition resolves an ordinal without materializing a
// per-row filtered frame. A selection has at most three ordered pieces: the
// prefix before the exclusion, the current row retained by EXCLUDE TIES, and
// the suffix after the exclusion.
func windowSelectedNonNullPosition(
	positions []int,
	selection windowFrameSelection,
	ordinal int,
	fromLast bool,
) (int, bool) {
	if ordinal < 0 {
		return 0, false
	}
	prefixLo := windowLowerBound(positions, selection.lo)
	prefixHi := windowLowerBound(positions, selection.skipLo)
	suffixLo := windowLowerBound(positions, selection.skipHi)
	suffixHi := windowLowerBound(positions, selection.hi)
	keep := selection.keep >= selection.skipLo && selection.keep < selection.skipHi
	if keep {
		at := windowLowerBound(positions, selection.keep)
		keep = at < len(positions) && positions[at] == selection.keep
	}
	total := prefixHi - prefixLo + suffixHi - suffixLo
	if keep {
		total++
	}
	if ordinal >= total {
		return 0, false
	}
	if fromLast {
		ordinal = total - 1 - ordinal
	}
	prefix := prefixHi - prefixLo
	if ordinal < prefix {
		return positions[prefixLo+ordinal], true
	}
	ordinal -= prefix
	if keep {
		if ordinal == 0 {
			return selection.keep, true
		}
		ordinal--
	}
	return positions[suffixLo+ordinal], true
}

func (e *windowExecutor) resolveWindowFrameSelection(
	input *qcell.Spool,
	order []windowOrderKey,
	frame windowRowsFrame,
	partitionStart, position, rows int,
	group *int,
	cancel *qcell.CancelFlag,
) (windowFrameSelection, error) {
	if len(e.groups) >= 2 {
		advanceWindowGroup(e.groups, position, group)
	}
	var lo, hi int
	var err error
	if frame.unit == windowFrameRange {
		lo, hi, err = e.resolveWindowRange(
			input, order, frame, partitionStart, position, rows, *group, cancel,
		)
	} else {
		lo, hi = resolveWindowFrameAt(frame, position, rows, e.groups, group)
	}
	if err != nil {
		return windowFrameSelection{}, err
	}
	selection := windowFrameSelection{
		lo: lo, hi: hi, skipLo: hi, skipHi: hi, keep: -1,
	}
	switch frame.exclusion {
	case windowExcludeNoOthers:
		return selection, nil
	case windowExcludeCurrentRow:
		selection.skipLo = max(lo, position)
		selection.skipHi = min(hi, position+1)
	case windowExcludeGroup, windowExcludeTies:
		peerLo, peerHi := e.groups[*group], e.groups[*group+1]
		selection.skipLo = max(lo, peerLo)
		selection.skipHi = min(hi, peerHi)
		if frame.exclusion == windowExcludeTies && position >= lo && position < hi {
			selection.keep = position
		}
	}
	if selection.skipHi < selection.skipLo {
		selection.skipLo, selection.skipHi = hi, hi
		selection.keep = -1
	}
	return selection, cancel.Err()
}

func advanceWindowGroup(groups []int, position int, group *int) {
	for *group+1 < len(groups)-1 && position >= groups[*group+1] {
		*group = *group + 1
	}
}

func (e *windowExecutor) resolveWindowRange(
	input *qcell.Spool,
	order []windowOrderKey,
	frame windowRowsFrame,
	partitionStart, position, rows, group int,
	cancel *qcell.CancelFlag,
) (int, int, error) {
	lo, err := e.resolveWindowRangeBound(
		input, order, frame.start, true, partitionStart, position, rows, group, cancel,
	)
	if err != nil {
		return 0, 0, err
	}
	hi, err := e.resolveWindowRangeBound(
		input, order, frame.end, false, partitionStart, position, rows, group, cancel,
	)
	if err != nil {
		return 0, 0, err
	}
	if hi < lo {
		hi = lo
	}
	return lo, hi, cancel.Err()
}

func (e *windowExecutor) resolveWindowRangeBound(
	input *qcell.Spool,
	order []windowOrderKey,
	bound windowFrameBound,
	start bool,
	partitionStart, position, rows, group int,
	cancel *qcell.CancelFlag,
) (int, error) {
	switch bound.kind {
	case windowUnboundedPreceding:
		return 0, nil
	case windowCurrentRow:
		if start {
			return e.groups[group], nil
		}
		return e.groups[group+1], nil
	case windowUnboundedFollowing:
		return rows, nil
	}

	key := order[0]
	current := input.ScalarAt(key.column, e.order[partitionStart+position])
	if current.Kind == qcell.KindNull {
		if start {
			return e.groups[group], nil
		}
		return e.groups[group+1], nil
	}
	subtract := bound.kind == windowPreceding
	if key.descending {
		subtract = !subtract
	}
	target, wideTarget, err := e.windowRangeTarget(
		current, bound.rangeOffset, subtract, cancel,
	)
	if err != nil {
		return 0, err
	}
	lo, hi := 0, rows
	for lo < hi {
		if err := cancel.Checkpoint(lo); err != nil {
			return 0, err
		}
		middle := lo + (hi-lo)/2
		candidate := input.ScalarAt(key.column, e.order[partitionStart+middle])
		comparison := 0
		if wideTarget {
			comparison, err = e.compareWideWindowRangeTarget(candidate, key, cancel)
			if err != nil {
				return 0, err
			}
		} else {
			comparison = compareWindowOrderValues(candidate, target, key)
		}
		if comparison < 0 || !start && comparison == 0 {
			lo = middle + 1
		} else {
			hi = middle
		}
	}
	return lo, cancel.Err()
}

func (e *windowExecutor) windowRangeTarget(
	current, offset qcell.Scalar,
	subtract bool,
	cancel *qcell.CancelFlag,
) (qcell.Scalar, bool, error) {
	e.rangeTarget.Reset()
	currentCoeff, currentScale, currentOK := windowCompactDecimal(current)
	offsetCoeff, offsetScale, offsetOK := windowCompactDecimal(offset)
	compact := currentOK && offsetOK
	if compact {
		if subtract {
			if offsetCoeff == math.MinInt64 {
				compact = false
			} else {
				offsetCoeff = -offsetCoeff
			}
		}
		if compact {
			scale := min(currentScale, offsetScale)
			leftShift, leftShiftOK := windowScaleDifference(currentScale, scale)
			rightShift, rightShiftOK := windowScaleDifference(offsetScale, scale)
			left, leftOK := multiplyPow10Int64(currentCoeff, leftShift)
			right, rightOK := multiplyPow10Int64(offsetCoeff, rightShift)
			coefficient, sumOK := filterterm.AddInt64(left, right)
			compact = leftShiftOK && rightShiftOK && leftOK && rightOK && sumOK
			if compact {
				e.rangeTarget.set = true
				e.rangeTarget.smallCoeff = coefficient
				e.rangeTarget.smallScale = scale
				e.rangeTarget.digits = intDigits64(coefficient)
			}
		}
	}
	if !compact {
		if err := e.setWideWindowRangeTarget(current, offset, subtract, cancel); err != nil {
			return qcell.Scalar{}, false, err
		}
		return qcell.Scalar{}, true, nil
	}
	cell, err := e.windowDecimalCell(&e.rangeTarget)
	if err != nil {
		return qcell.Scalar{}, false, err
	}
	target := qcell.Scalar{Kind: qcell.KindNumber, Num: cell.Raw, Raw: cell.Raw}
	if integer, ok := cell.Int64(); ok {
		target.IsInt, target.Ival = true, integer
	}
	return target, false, nil
}

func windowCompactDecimal(value qcell.Scalar) (coefficient, scale int64, ok bool) {
	if value.IsInt {
		return value.Ival, 0, true
	}
	d := filterterm.ParseDecimal(value.Num)
	if d.Zero {
		return 0, 0, true
	}
	digits := len(d.IntDigits) + len(d.FracDigits)
	if digits > 18 || d.Weight.Wide {
		return 0, 0, false
	}
	for at := 0; at < digits; at++ {
		digit, _ := filterterm.SignificantDigit(&d, at)
		coefficient = coefficient*10 + int64(digit-'0')
	}
	if d.Neg {
		coefficient = -coefficient
	}
	scale, ok = filterterm.AddInt64(d.Weight.Compact, -int64(digits-1))
	return coefficient, scale, ok
}

func windowScaleDifference(high, low int64) (int64, bool) {
	if high < low {
		return 0, false
	}
	if low == math.MinInt64 {
		if high >= 0 {
			return 0, false
		}
		return high - low, true
	}
	return filterterm.AddInt64(high, -low)
}

func (e *windowExecutor) alignWindowBig(
	s *decimalSum,
	otherScale *big.Int,
	otherDigits int,
	extraBytes int64,
) (cmp int, shift int64, predicted int64, err error) {
	cmp = s.scale.Cmp(otherScale)
	if cmp > 0 {
		s.tmp.Sub(&s.scale, otherScale)
	} else if cmp < 0 {
		s.tmp.Sub(otherScale, &s.scale)
	}
	if cmp != 0 {
		var ok bool
		shift, ok = boundedBigShift(&s.tmp, e.aggBudget.Limit())
		if !ok || shift > math.MaxInt {
			return 0, 0, 0, e.aggBudget.BudgetError(math.MaxInt64)
		}
	}
	predicted = qcell.SaturatedBytes(int64(max(s.digits, otherDigits)), shift)
	need := qcell.SaturatedBytes(
		aggregateAccBaseBytes,
		qcell.SaturatedProduct(qcell.SaturatedBytes(predicted, extraBytes+64), 16),
	)
	if need == math.MaxInt64 {
		return 0, 0, 0, errWindowSize
	}
	if err = e.aggLease.Reserve(&e.aggBudget, need); err != nil {
		return 0, 0, 0, err
	}
	return cmp, shift, predicted, nil
}

func (e *windowExecutor) reserveWideWindowInput(inputBytes int64) error {
	initialNeed := qcell.SaturatedBytes(aggregateAccBaseBytes, qcell.SaturatedProduct(qcell.SaturatedBytes(inputBytes, 64), 16))
	if initialNeed == math.MaxInt64 {
		return errWindowSize
	}
	return e.aggLease.Reserve(&e.aggBudget, initialNeed)
}

func (e *windowExecutor) setWideWindowRangeTarget(
	current, offset qcell.Scalar,
	subtract bool,
	cancel *qcell.CancelFlag,
) error {
	s := &e.rangeTarget
	inputBytes := qcell.SaturatedBytes(int64(len(current.Num)), int64(len(offset.Num)))
	if err := e.reserveWideWindowInput(inputBytes); err != nil {
		return err
	}
	curDec := filterterm.ParseDecimal(current.Num)
	offDec := filterterm.ParseDecimal(offset.Num)
	curDigits, err := setWindowBigDecimal(&s.coeff, &s.scale, &curDec, &s.aux, cancel)
	if err != nil {
		return err
	}
	s.digits = curDigits
	offDigits, err := setWindowBigDecimal(&s.termCoeff, &s.termScale, &offDec, &s.aux, cancel)
	if err != nil {
		return err
	}
	if subtract {
		s.termCoeff.Neg(&s.termCoeff)
	}
	cmp, shift, predicted, err := e.alignWindowBig(s, &s.termScale, offDigits, inputBytes)
	if err != nil {
		return err
	}
	switch {
	case cmp > 0:
		s.mulPow10(&s.coeff, int(shift))
		s.scale.Set(&s.termScale)
	case cmp < 0:
		s.mulPow10(&s.termCoeff, int(shift))
	}
	s.coeff.Add(&s.coeff, &s.termCoeff)
	s.set, s.big = true, true
	if s.coeff.Sign() == 0 {
		s.scale.SetInt64(0)
		s.digits = 1
		return cancel.Err()
	}
	predicted = qcell.SaturatedBytes(predicted, 1)
	if predicted > int64(math.MaxInt) {
		return errWindowSize
	}
	s.digits = int(predicted)
	return cancel.Err()
}

func (e *windowExecutor) compareWideWindowRangeTarget(
	candidate qcell.Scalar,
	key windowOrderKey,
	cancel *qcell.CancelFlag,
) (int, error) {
	if candidate.Kind == qcell.KindNull {
		if key.nulls == windowNullsFirst {
			return -1, nil
		}
		return 1, nil
	}
	c := &e.rangeCandidate
	c.Reset()
	if err := e.reserveWideWindowInput(int64(len(candidate.Num))); err != nil {
		return 0, err
	}
	parsed := filterterm.ParseDecimal(candidate.Num)
	digits, err := setWindowBigDecimal(&c.coeff, &c.scale, &parsed, &c.aux, cancel)
	if err != nil {
		return 0, err
	}
	c.digits = digits
	cmp, shift, _, err := e.alignWindowBig(c, &e.rangeTarget.scale, e.rangeTarget.digits, int64(len(candidate.Num)))
	if err != nil {
		return 0, err
	}
	var result int
	switch {
	case cmp > 0:
		c.mulPow10(&c.coeff, int(shift))
		result = c.coeff.Cmp(&e.rangeTarget.coeff)
	case cmp < 0:
		c.termCoeff.Set(&e.rangeTarget.coeff)
		c.mulPow10(&c.termCoeff, int(shift))
		result = c.coeff.Cmp(&c.termCoeff)
	default:
		result = c.coeff.Cmp(&e.rangeTarget.coeff)
	}
	if key.descending {
		result = -result
	}
	return result, cancel.Err()
}

func setWindowBigDecimal(
	coefficient, scale *big.Int,
	value *filterterm.Decimal,
	scratch *big.Int,
	cancel *qcell.CancelFlag,
) (int, error) {
	coefficient.SetInt64(0)
	scale.SetInt64(0)
	if value.Zero {
		return 1, cancel.Err()
	}
	digits := len(value.IntDigits) + len(value.FracDigits)
	for at := range digits {
		if err := cancel.Checkpoint(at); err != nil {
			return 0, err
		}
		digit, _ := filterterm.SignificantDigit(value, at)
		coefficient.Mul(coefficient, aggregateBigTen)
		scratch.SetInt64(int64(digit - '0'))
		coefficient.Add(coefficient, scratch)
	}
	if value.Neg {
		coefficient.Neg(coefficient)
	}
	if !value.Weight.Wide {
		scale.SetInt64(value.Weight.Compact)
	} else {
		for at, count := 0, filterterm.WeightLen(&value.Weight); at < count; at++ {
			if err := cancel.Checkpoint(at); err != nil {
				return 0, err
			}
			scale.Mul(scale, aggregateBigTen)
			scratch.SetInt64(int64(filterterm.WeightDigit(&value.Weight, at) - '0'))
			scale.Add(scale, scratch)
		}
		if value.Weight.Neg {
			scale.Neg(scale)
		}
	}
	scratch.SetInt64(int64(digits - 1))
	scale.Sub(scale, scratch)
	return digits, cancel.Err()
}

func resolveWindowFrameAt(
	frame windowRowsFrame,
	position, rows int,
	groups []int,
	group *int,
) (int, int) {
	if frame.unit == windowFrameGroups {
		advanceWindowGroup(groups, position, group)
		start := resolveWindowBoundIndex(frame.start, *group, len(groups)-1, false)
		end := resolveWindowBoundIndex(frame.end, *group, len(groups)-1, true)
		if end < start {
			return groups[start], groups[start]
		}
		return groups[start], groups[end]
	}
	start := resolveWindowBoundIndex(frame.start, position, rows, false)
	end := resolveWindowBoundIndex(frame.end, position, rows, true)
	if end < start {
		end = start
	}
	return start, end
}

// resolveWindowBoundIndex resolves a ROWS or GROUPS frame bound into a
// half-open index in [0, count]. For GROUPS, count is len(groups)-1 and the
// caller indexes groups[idx].
func resolveWindowBoundIndex(bound windowFrameBound, pos, count int, isEnd bool) int {
	add := 0
	if isEnd {
		add = 1
	}
	switch bound.kind {
	case windowUnboundedPreceding:
		return 0
	case windowPreceding:
		if bound.offset > pos {
			return 0
		}
		return pos - bound.offset + add
	case windowCurrentRow:
		return pos + add
	case windowFollowing:
		if bound.offset >= count-add-pos {
			return count
		}
		return pos + bound.offset + add
	case windowUnboundedFollowing:
		return count
	default:
		if isEnd {
			return 0
		}
		return count
	}
}

func (e *windowExecutor) buildWindowGroups(
	input *qcell.Spool,
	order []windowOrderKey,
	start, end int,
	cancel *qcell.CancelFlag,
) error {
	e.groups = e.groups[:0]
	e.groups = append(e.groups, 0)
	for position := start + 1; position < end; position++ {
		if err := cancel.Checkpoint(position - start); err != nil {
			return err
		}
		peer, err := windowPeers(input,
			order, e.order[position-1], e.order[position], cancel,
		)
		if err != nil {
			return err
		}
		if !peer {
			e.groups = append(e.groups, position-start)
		}
	}
	e.groups = append(e.groups, end-start)
	return cancel.Err()
}
