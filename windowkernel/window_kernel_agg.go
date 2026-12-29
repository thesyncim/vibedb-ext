package windowkernel

import (
	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibedb-ext/qcell"

	"math"
	"math/bits"
	"strconv"
)

// windowDistinctEntry is 100% pointer-free (noscan, 32 B — down from 104 B
// with 3 Go pointers). row indexes the immutable input qcell.Spool so
// equality checks and display-scale subtraction never copy qcell.Scalar headers.
type windowDistinctEntry struct {
	hash  uint64
	row   int
	count int
	slot  uint32
}

func windowDistinctCapacity(entries int) (int, error) {
	if entries < 0 || uint64(entries) >= uint64(math.MaxUint32) {
		return 0, errWindowSize
	}
	if entries == 0 {
		return 0, nil
	}
	// 16-way SwissTable at 87.5% max load (14/16 slots per group).
	needSlots := (uint64(entries)*8 + 7 - 1) / 7
	groups := uint64(1)
	for groups*16 < needSlots {
		if groups > uint64(math.MaxInt-16)/(2*16) {
			return 0, errWindowSize
		}
		groups <<= 1
	}
	return int(groups * 16), nil
}

func windowAggregateValue(input *qcell.Spool,
	function windowFunctionSpec,
	row int,
) (qcell.Scalar, bool) {
	if function.hasFilter {
		fc := input.Columns[function.filterColumn].Cells[row]
		if fc.Flags&qcell.SpoolFlagExternal != 0 {
			f := input.ColOwner(function.filterColumn).ExtScalars[fc.RawOff]
			if f.Kind != qcell.KindBool || !f.Bval {
				return qcell.Scalar{}, false
			}
		} else if fc.Kind() != qcell.KindBool || !fc.Bval() {
			return qcell.Scalar{}, false
		}
	}
	if function.kind == windowCount && function.column < 0 {
		return qcell.Scalar{}, true
	}
	vc := input.Columns[function.column].Cells[row]
	owner := input.ColOwner(function.column)
	var value qcell.Scalar
	var vk qcell.Kind
	if vc.Flags&qcell.SpoolFlagExternal != 0 {
		value = owner.ExtScalars[vc.RawOff]
		vk = value.Kind
	} else {
		vk = vc.Kind()
	}
	if vk == qcell.KindNull ||
		((function.kind == windowMin || function.kind == windowMax) && !function.order.Accepts(vk)) ||
		(function.kind != windowMin && function.kind != windowMax && function.kind != windowCount && vk != qcell.KindNumber) {
		return qcell.Scalar{}, false
	}
	if vc.Flags&qcell.SpoolFlagExternal == 0 {
		return owner.ScalarOf(vc), true
	}
	return value, true
}

func (e *windowExecutor) resetWindowDistinct(cancel *qcell.CancelFlag) error {
	for at := range e.distinctEntries {
		if err := cancel.Checkpoint(at); err != nil {
			return err
		}
		slot := int(e.distinctEntries[at].slot)
		e.distinctCtrl[slot] = byte(0x80)
		if slot < 16 {
			e.distinctCtrl[len(e.distinctSlots)+slot] = byte(0x80)
		}
		e.distinctSlots[slot] = 0
	}
	e.distinctEntries = e.distinctEntries[:0]
	return cancel.Err()
}

func (e *windowExecutor) findWindowDistinct(
	input *qcell.Spool,
	column, row int,
	value qcell.Scalar,
	insert bool,
	cancel *qcell.CancelFlag,
) (*windowDistinctEntry, bool, error) {
	if len(e.distinctSlots) == 0 {
		return nil, false, errWindowSize
	}
	hash := qcell.HashValue(e.distinctSeed, value)
	h2 := byte(hash & 0x7f)
	g := (hash >> 7) & e.distinctGroupMask
	numGroups := int(e.distinctGroupMask + 1)
	step := uint64(1)
	for probes := 0; probes < numGroups; probes++ {
		if err := cancel.Checkpoint(probes); err != nil {
			return nil, false, err
		}
		base := int(g * 16)
		grp := (*[16]byte)(e.distinctCtrl[base:])
		for matches := qcell.SwissMatchH2(grp, h2); matches != 0; matches &= matches - 1 {
			cand := base + bits.TrailingZeros16(matches)
			entry := &e.distinctEntries[e.distinctSlots[cand]-1]
			if entry.hash == hash {
				var existing qcell.Scalar
				if column >= 0 {
					existing = input.ScalarAt(column, entry.row)
				}
				if qcell.CompareScalar(existing, value) == 0 {
					return entry, true, nil
				}
			}
		}
		if empty := qcell.SwissMatchEmpty(grp); empty != 0 {
			if !insert {
				return nil, false, nil
			}
			if len(e.distinctEntries) == cap(e.distinctEntries) ||
				uint64(len(e.distinctEntries)) >= uint64(math.MaxUint32) {
				return nil, false, errWindowSize
			}
			idx := base + bits.TrailingZeros16(empty)
			index := len(e.distinctEntries)
			e.distinctEntries = append(e.distinctEntries, windowDistinctEntry{
				hash: hash, row: row, slot: uint32(idx),
			})
			e.distinctCtrl[idx] = h2
			if idx < 16 {
				e.distinctCtrl[len(e.distinctSlots)+idx] = h2
			}
			e.distinctSlots[idx] = uint32(index + 1)
			return &e.distinctEntries[index], false, nil
		}
		g = (g + step) & e.distinctGroupMask
		step++
	}
	return nil, false, errWindowSize
}

func (e *windowExecutor) addWindowDistinct(
	input *qcell.Spool,
	column, row int,
	value qcell.Scalar,
	function windowFunctionKind,
	cancel *qcell.CancelFlag,
) error {
	entry, _, err := e.findWindowDistinct(input, column, row, value, true, cancel)
	if err != nil {
		return err
	}
	if entry.count == math.MaxInt {
		return errWindowSize
	}
	first := entry.count == 0
	entry.count++
	if !first {
		return nil
	}
	entry.row = row
	if e.aggregate.n == math.MaxInt {
		return errWindowSize
	}
	// The entry retains the row that entered the frame, so the display
	// scale it carries leaves exactly as it came even when equal values are
	// spelled differently (1 and 1.0).
	if function == windowSum || function == windowAvg {
		if err := e.addWindowNumber(value); err != nil {
			return err
		}
	}
	e.aggregate.n++
	return nil
}

func (e *windowExecutor) removeWindowDistinct(
	input *qcell.Spool,
	column int,
	value qcell.Scalar,
	function windowFunctionKind,
	cancel *qcell.CancelFlag,
) error {
	entry, found, err := e.findWindowDistinct(input, column, 0, value, false, cancel)
	if err != nil {
		return err
	}
	if !found || entry.count <= 0 || e.aggregate.n <= 0 {
		return errWindowSize
	}
	entry.count--
	if entry.count != 0 {
		return nil
	}
	if function == windowSum || function == windowAvg {
		var existing qcell.Scalar
		if column >= 0 {
			existing = input.ScalarAt(column, entry.row)
		}
		if err := e.subtractWindowNumber(existing); err != nil {
			return err
		}
	}
	e.aggregate.n--
	if e.aggregate.n == 0 {
		e.aggregate.sum.Reset()
	}
	return nil
}

func (e *windowExecutor) walkSliding(
	input *qcell.Spool,
	order []windowOrderKey,
	function windowFunctionSpec,
	outputColumn, partitionStart, partitionEnd int,
	writer *windowOutputWriter,
	distinct bool,
	cancel *qcell.CancelFlag,
) error {
	e.aggregate.Reset()
	e.scales.reset()
	if distinct {
		if err := e.resetWindowDistinct(cancel); err != nil {
			return err
		}
	}
	addRow := func(row int, value qcell.Scalar) error {
		if distinct {
			return e.addWindowDistinct(input, function.column, row, value, function.kind, cancel)
		}
		if err := e.addWindowNumber(value); err != nil {
			return err
		}
		e.aggregate.n++
		return nil
	}
	removeRow := func(value qcell.Scalar) error {
		if distinct {
			return e.removeWindowDistinct(input, function.column, value, function.kind, cancel)
		}
		if err := e.subtractWindowNumber(value); err != nil {
			return err
		}
		e.aggregate.n--
		if e.aggregate.n == 0 {
			e.aggregate.sum.Reset()
		}
		return nil
	}
	rows := partitionEnd - partitionStart
	lo, hi, group := 0, 0, 0
	for position := 0; position < rows; position++ {
		if err := cancel.Checkpoint(position); err != nil {
			return err
		}
		selection, err := e.resolveWindowFrameSelection(
			input, order, function.frame, partitionStart, position, rows, &group, cancel,
		)
		if err != nil {
			return err
		}
		for hi < selection.hi {
			if err := cancel.Checkpoint(hi); err != nil {
				return err
			}
			row := e.order[partitionStart+hi]
			if value, include := windowAggregateValue(input, function, row); include {
				if err := addRow(row, value); err != nil {
					return err
				}
			}
			hi++
		}
		for lo < selection.lo {
			if err := cancel.Checkpoint(lo); err != nil {
				return err
			}
			row := e.order[partitionStart+lo]
			if value, include := windowAggregateValue(input, function, row); include {
				if err := removeRow(value); err != nil {
					return err
				}
			}
			lo++
		}
		for at := selection.skipLo; at < selection.skipHi; at++ {
			if err := cancel.Checkpoint(at); err != nil {
				return err
			}
			if !selection.excluded(at) {
				continue
			}
			row := e.order[partitionStart+at]
			if value, include := windowAggregateValue(input, function, row); include {
				if err := removeRow(value); err != nil {
					return err
				}
			}
		}
		var cell qcell.Cell
		if distinct && function.kind == windowCount {
			cell = windowIntegerCell(e.aggregate.n)
		} else {
			cell, err = e.windowExactCell(function.kind, function.float)
			if err != nil {
				return err
			}
		}
		if err := writer.put(outputColumn, e.order[partitionStart+position], cell); err != nil {
			return err
		}
		for at := selection.skipLo; at < selection.skipHi; at++ {
			if err := cancel.Checkpoint(at); err != nil {
				return err
			}
			if !selection.excluded(at) {
				continue
			}
			row := e.order[partitionStart+at]
			if value, include := windowAggregateValue(input, function, row); include {
				if err := addRow(row, value); err != nil {
					return err
				}
			}
		}
	}
	return cancel.Err()
}

func (e *windowExecutor) walkCount(
	input *qcell.Spool,
	order []windowOrderKey,
	function windowFunctionSpec,
	outputColumn, partitionStart, partitionEnd int,
	writer *windowOutputWriter,
	cancel *qcell.CancelFlag,
) error {
	rows := partitionEnd - partitionStart
	// Sorting has finished and e.order owns the permutation. Reuse the
	// admitted sort scratch for inclusive prefix counts, rebuilding it for
	// each function/partition and on both output passes. Exclusions then cost
	// O(1) per row even when the entire partition is one peer group.
	var counts []int
	if function.column >= 0 || function.hasFilter {
		counts = e.sortScratch[:rows]
		count := 0
		for position := range counts {
			if err := cancel.Checkpoint(position); err != nil {
				return err
			}
			row := e.order[partitionStart+position]
			if _, include := windowAggregateValue(input, function, row); include {
				count++ // At most rows, which already fits in int.
			}
			counts[position] = count
		}
	}
	group := 0
	for position := 0; position < rows; position++ {
		if err := cancel.Checkpoint(position); err != nil {
			return err
		}
		selection, err := e.resolveWindowFrameSelection(
			input, order, function.frame, partitionStart, position, rows, &group, cancel,
		)
		if err != nil {
			return err
		}
		selectedCount := selection.count()
		if counts != nil {
			selectedCount = windowPrefixCount(counts, selection.lo, selection.hi) -
				windowPrefixCount(counts, selection.skipLo, selection.skipHi)
			if selection.keep >= selection.skipLo && selection.keep < selection.skipHi {
				selectedCount += windowPrefixCount(counts, selection.keep, selection.keep+1)
			}
		}
		if err := writer.put(
			outputColumn, e.order[partitionStart+position], windowIntegerCell(selectedCount),
		); err != nil {
			return err
		}
	}
	return cancel.Err()
}

// windowPrefixCount counts eligible rows in the half-open interval [lo, hi).
func windowPrefixCount(counts []int, lo, hi int) int {
	if lo == hi {
		return 0
	}
	count := counts[hi-1]
	if lo > 0 {
		count -= counts[lo-1]
	}
	return count
}

func (e *windowExecutor) addWindowNumber(value qcell.Scalar) error {
	if err := e.scales.add(scalarDisplayScale(value)); err != nil {
		return err
	}
	return e.aggregate.sum.add(value, &e.aggLease, &e.aggBudget)
}

func (e *windowExecutor) subtractWindowNumber(value qcell.Scalar) error {
	negated, err := e.negatedWindowNumber(value)
	if err != nil {
		return err
	}
	e.scales.remove(scalarDisplayScale(value))
	return e.aggregate.sum.add(negated, &e.aggLease, &e.aggBudget)
}

func (e *windowExecutor) negatedWindowNumber(value qcell.Scalar) (qcell.Scalar, error) {
	negated := value
	negated.IsInt = false
	if value.IsInt && value.Ival != math.MinInt64 {
		negated.IsInt = true
		negated.Ival = -value.Ival
	}
	if len(value.Num) != 0 && value.Num[0] == '-' {
		negated.Num = value.Num[1:]
		negated.Raw = negated.Num
	} else {
		e.negative = e.negative[:0]
		if cap(e.negative) < len(value.Num)+1 {
			return qcell.Scalar{}, errWindowSize
		}
		e.negative = append(e.negative, '-')
		e.negative = append(e.negative, value.Num...)
		negated.Num = e.negative
		negated.Raw = e.negative
	}
	return negated, nil
}

func (e *windowExecutor) windowExactCell(kind windowFunctionKind, float bool) (qcell.Cell, error) {
	if e.aggregate.n == 0 {
		return qcell.NullCell(), nil
	}
	d := &e.numeric
	if err := d.loadAggregateSum(0, 0, &e.aggregate.sum, e.scales.max(), &e.aggLease, &e.aggBudget); err != nil {
		return qcell.Cell{}, err
	}
	if float {
		sum, err := d.float64Value(&d.a, d.leftScale)
		if err != nil {
			return qcell.Cell{}, err
		}
		if kind == windowAvg {
			sum /= float64(e.aggregate.n)
		}
		if math.IsNaN(sum) || math.IsInf(sum, 0) {
			return qcell.Cell{}, ErrFloat8Overflow
		}
		e.numberOut = strconv.AppendFloat(e.numberOut[:0], sum, 'g', -1, 64)
		return qcell.Cell{Kind: qcell.KindNumber, Word: math.Float64bits(sum), Raw: e.numberOut}, nil
	}
	coefficient, scale := &d.a, d.leftScale
	if kind == windowAvg {
		var err error
		if scale, err = d.average(e.aggregate.n, &e.aggBudget); err != nil {
			return qcell.Cell{}, err
		}
		coefficient = &d.result
	}
	width, fixed := d.aggregateNumberLen(coefficient, scale)
	if width > int64(cap(e.numberOut)) {
		return qcell.Cell{}, errWindowSize
	}
	e.numberOut = d.appendAggregateNumber(e.numberOut[:0], scale, fixed)
	cell := qcell.Cell{Kind: qcell.KindNumber, Flag: 0, Raw: e.numberOut}
	if value, ok := aggregateNumberInt64(coefficient, scale); ok {
		cell.IsInt = true
		cell.Int = value
		cell.Word = uint64(value)
	}
	return cell, nil
}

func trimTrailingZeroDigits(digits []byte, scale int64) ([]byte, int64, bool) {
	for len(digits) > 1 && digits[len(digits)-1] == '0' {
		if scale == math.MaxInt64 {
			return nil, 0, false
		}
		digits = digits[:len(digits)-1]
		scale++
	}
	return digits, scale, true
}

func (e *windowExecutor) windowDecimalCell(value *decimalSum) (qcell.Cell, error) {
	negative := value.sign() < 0
	e.negative = strconv.AppendUint(e.negative[:0], filterterm.AbsInt64(value.smallCoeff), 10)
	digits, scale, ok := trimTrailingZeroDigits(e.negative, value.smallScale)
	if !ok {
		return qcell.Cell{}, errWindowSize
	}
	return e.formatWindowAverage(negative, digits, scale)
}

func (e *windowExecutor) divideWindowRatio(numerator []byte, denominator uint64) (qcell.Cell, bool, error) {
	if denominator == 0 {
		return qcell.Cell{}, false, errWindowSize
	}
	digits := e.negative[:0]
	remainder := uint64(0)
	weight := int64(-1)
	started := false
	tailNonZero := false
	for at, encoded := range numerator {
		digit, next, ok := windowDivideDigit(remainder, encoded-'0', denominator)
		if !ok {
			return qcell.Cell{}, false, nil
		}
		remainder = next
		if !started && digit == 0 {
			continue
		}
		if !started {
			started = true
			weight = int64(len(numerator) - 1 - at)
		}
		if len(digits) < 34+1 {
			digits = append(digits, digit+'0')
		} else if digit != 0 {
			tailNonZero = true
		}
	}
	for !started || remainder != 0 && len(digits) < 34+1 {
		digit, next, ok := windowDivideDigit(remainder, 0, denominator)
		if !ok {
			return qcell.Cell{}, false, nil
		}
		remainder = next
		if !started && digit == 0 {
			weight--
			continue
		}
		if !started {
			started = true
		}
		digits = append(digits, digit+'0')
	}
	tailNonZero = tailNonZero || remainder != 0
	if len(digits) == 0 {
		e.numberOut = append(e.numberOut[:0], '0')
		return qcell.Cell{
			Kind: qcell.KindNumber, Flag: 0 | byte(0),
			Raw: e.numberOut, Word: 0,
		}, true, nil
	}
	if len(digits) > 34 {
		guard := digits[34]
		digits = digits[:34]
		round := guard > '5' || guard == '5' &&
			(tailNonZero || (digits[len(digits)-1]-'0')&1 != 0)
		if round {
			at := len(digits) - 1
			for at >= 0 && digits[at] == '9' {
				digits[at] = '0'
				at--
			}
			if at >= 0 {
				digits[at]++
			} else {
				if len(digits) == cap(digits) {
					return qcell.Cell{}, false, nil
				}
				digits = append(digits, 0)
				copy(digits[1:], digits[:len(digits)-1])
				digits[0] = '1'
				weight++
			}
		}
	}
	scale, ok := filterterm.AddInt64(weight, -int64(len(digits)-1))
	if !ok {
		return qcell.Cell{}, false, nil
	}
	var trimmedOK bool
	digits, scale, trimmedOK = trimTrailingZeroDigits(digits, scale)
	if !trimmedOK {
		return qcell.Cell{}, false, nil
	}
	cell, err := e.formatWindowAverage(false, digits, scale)
	return cell, true, err
}

func windowDivideDigit(
	remainder uint64,
	digit byte,
	denominator uint64,
) (byte, uint64, bool) {
	high, low := bits.Mul64(remainder, 10)
	low, carry := bits.Add64(low, uint64(digit), 0)
	high += carry
	if high >= denominator {
		return 0, 0, false
	}
	quotient, next := bits.Div64(high, low, denominator)
	if quotient > 9 {
		return 0, 0, false
	}
	return byte(quotient), next, true
}

func (e *windowExecutor) formatWindowAverage(
	negative bool,
	digits []byte,
	scale int64,
) (qcell.Cell, error) {
	e.numberOut = e.numberOut[:0]
	if width, fixed := fixedJSONWidth(len(digits), negative, scale); fixed {
		if width > int64(cap(e.numberOut)) {
			return qcell.Cell{}, errWindowSize
		}
		if negative {
			e.numberOut = append(e.numberOut, '-')
		}
		e.numberOut = append(e.numberOut, digits...)
		e.numberOut = finishFixedJSON(e.numberOut, 0, scale)
	} else {
		sign := int64(qcell.BoolInt(negative))
		need := qcell.SaturatedBytes(qcell.SaturatedBytes(sign, int64(len(digits))), 32)
		if need > int64(cap(e.numberOut)) {
			return qcell.Cell{}, errWindowSize
		}
		if negative {
			e.numberOut = append(e.numberOut, '-')
		}
		e.numberOut = append(e.numberOut, digits...)
		if scale != 0 {
			e.numberOut = append(e.numberOut, 'e')
			e.numberOut = strconv.AppendInt(e.numberOut, scale, 10)
		}
	}
	cell := qcell.Cell{Kind: qcell.KindNumber, Flag: 0, Raw: e.numberOut}
	if integer, ok := windowAverageInt64(negative, digits, scale); ok {
		cell.Flag |= byte(0)
		cell.Word = uint64(integer)
	}
	return cell, nil
}

func windowAverageInt64(negative bool, digits []byte, scale int64) (int64, bool) {
	if scale < 0 || scale > 18 {
		return 0, false
	}
	limit := uint64(math.MaxInt64)
	if negative {
		limit++
	}
	value := uint64(0)
	for _, digit := range digits {
		if value > (limit-uint64(digit-'0'))/10 {
			return 0, false
		}
		value = value*10 + uint64(digit-'0')
	}
	for range scale {
		if value > limit/10 {
			return 0, false
		}
		value *= 10
	}
	if negative {
		if value == uint64(math.MaxInt64)+1 {
			return math.MinInt64, true
		}
		return -int64(value), true
	}
	return int64(value), true
}

// windowScales counts the display scales of the values in a window frame,
// sorted by scale, so the frame's largest scale is known after a value
// leaves it, as PostgreSQL's numeric inverse transition tracks maxScale.
type windowScales struct {
	counts []windowScaleCount
}

type windowScaleCount struct {
	scale int32
	n     int
}

func (s *windowScales) reset() { s.counts = s.counts[:0] }

func (s *windowScales) max() int32 {
	if len(s.counts) == 0 {
		return 0
	}
	return s.counts[len(s.counts)-1].scale
}

func (s *windowScales) add(scale int32) error {
	i := len(s.counts)
	for i > 0 && s.counts[i-1].scale > scale {
		i--
	}
	if i > 0 && s.counts[i-1].scale == scale {
		if s.counts[i-1].n == math.MaxInt {
			return errWindowSize
		}
		s.counts[i-1].n++
		return nil
	}
	s.counts = append(s.counts, windowScaleCount{})
	copy(s.counts[i+1:], s.counts[i:])
	s.counts[i] = windowScaleCount{scale: scale, n: 1}
	return nil
}

func (s *windowScales) remove(scale int32) {
	for i := len(s.counts) - 1; i >= 0; i-- {
		if s.counts[i].scale != scale {
			continue
		}
		if s.counts[i].n--; s.counts[i].n == 0 {
			s.counts = append(s.counts[:i], s.counts[i+1:]...)
		}
		return
	}
}
