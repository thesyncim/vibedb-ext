package setkernel

import (
	"github.com/thesyncim/vibedb-ext/qcell"

	"errors"
	"fmt"
	"hash/maphash"
	"math"
	"math/bits"
	"reflect"
)

// setOperation is the physical SQL set-operation mode. It is deliberately
// independent of the SQL AST: lowering only has to select one mode and pass two
// ordinal relation spools into setExecutor.execute.
type setOperation uint8

const (
	setUnionAll setOperation = iota
	setUnionDistinct
	setIntersectAll
	setIntersectDistinct
	setExceptAll
	setExceptDistinct
)

var (
	errSetArity = errors.New("query: set-operation arity mismatch")
	errSetInput = errors.New("query: malformed set-operation relation")
	errSetMode  = errors.New("query: invalid set-operation mode")
	errSetSize  = errors.New("query: set-operation size overflow")
	errSetAlias = errors.New("query: set-operation output aliases an input")
)

// setArityError reports the exact ordinal widths that failed compatibility.
// Names are intentionally absent: SQL set compatibility is positional.
type setArityError struct {
	Left  int
	Right int
}

func (e *setArityError) Error() string {
	return fmt.Sprintf("query: set-operation inputs have %d and %d columns: %v", e.Left, e.Right, errSetArity)
}

func (e *setArityError) Unwrap() error { return errSetArity }

func (op setOperation) valid() bool { return op <= setExceptDistinct }

var setOperationResources = [...]string{
	setUnionAll:          "UNION ALL result",
	setUnionDistinct:     "UNION result",
	setIntersectAll:      "INTERSECT ALL result",
	setIntersectDistinct: "INTERSECT result",
	setExceptAll:         "EXCEPT ALL result",
	setExceptDistinct:    "EXCEPT result",
}

func (op setOperation) resource() string {
	if op.valid() {
		return setOperationResources[op]
	}
	return "set-operation result"
}

type setRowSide uint8

const (
	setRowLeft setRowSide = iota
	setRowRight
)

// setRowRef identifies one input row without retaining an interface or an
// allocation-bearing closure in the publication loop.
type setRowRef struct {
	row  int
	side setRowSide
}

func (r setRowRef) relation(left, right *qcell.Spool) *qcell.Spool {
	if r.side == setRowRight {
		return right
	}
	return left
}

// setHashEntry is one exact row-equivalence class. count is the right-side
// multiplicity for INTERSECT/EXCEPT; used records consumed multiplicity or the
// one DISTINCT emission. source+row identify the exact representative used to
// resolve hash collisions component by component.
type setHashEntry struct {
	hash   uint64
	row    int
	count  int
	used   int
	source setRowSide
}

// setWorkspace owns all transient set planning storage. Its zero value is
// ready. reset retains high-water capacities for prepared execution; release
// deterministically drops them. ctrl + slots implement a 16-way SIMD H2
// SwissTable at 87.5% max load (14/16 slots/group, 16-byte mirror tail,
// 100% pointer-free noscan).
type setWorkspace struct {
	seed      maphash.Seed
	seedReady bool
	groupMask uint64
	ctrl      []byte   // len = len(slots) + 16 mirror tail
	slots     []uint32 // entry index + 1
	entries   []setHashEntry
	selected  []setRowRef
}

func (w *setWorkspace) reset() {
	if w == nil {
		return
	}
	w.entries = w.entries[:0]
	w.selected = w.selected[:0]
}

func (w *setWorkspace) release() {
	if w == nil {
		return
	}
	*w = setWorkspace{}
}

// setExecutor is the reusable physical operator later AST lowering embeds per
// set node. It has single-owner execution state and is not safe for concurrent
// calls. result is fully owned and remains valid until the next execute or
// release. execute returns the result's retained intermediate charge; the
// caller releases that charge from the shared statement frame after the
// consumer is finished, matching qcell.Spool.materialize.
type setExecutor struct {
	workspace setWorkspace
	result    qcell.Spool
	// lastTotalCharge is the peak reservation measured by the most recent
	// successful execute. Every new execute and release clears it first.
	lastTotalCharge int64
}

func (e *setExecutor) relation() *qcell.Spool {
	if e == nil {
		return nil
	}
	return &e.result
}

func (e *setExecutor) release() {
	if e == nil {
		return
	}
	e.workspace.release()
	e.result.Release()
	e.lastTotalCharge = 0
}

// execute applies op over left and right. Every input and output column is
// addressed by ordinal. A read-only sizing pass admits the worst-case output
// and exact workspace before any backing slice grows. Planning then determines
// the exact stable output, publication owns every selected scalar, and only the
// actual output charge remains reserved on success. Any error after input
// admission leaves result logically empty and releases the complete
// reservation. errSetAlias is rejected before admission and preserves result
// because the result is itself the aliased input.
func (e *setExecutor) execute(op setOperation, left, right *qcell.Spool, frame *qcell.IntermediateBudget, cancel *qcell.CancelFlag) (charge int64, err error) {
	if e == nil {
		return 0, fmt.Errorf("%w: nil executor or statement frame", errSetInput)
	}
	e.lastTotalCharge = 0
	if frame == nil {
		return 0, fmt.Errorf("%w: nil executor or statement frame", errSetInput)
	}
	if left == &e.result || right == &e.result {
		return 0, errSetAlias
	}
	e.result.Reset()
	e.workspace.reset()
	if !op.valid() {
		return 0, errSetMode
	}
	columns, err := validateSetInputs(left, right)
	if err != nil {
		return 0, err
	}
	if err := cancel.Err(); err != nil {
		return 0, err
	}
	shape, err := measureSetExecution(op, left, right, columns)
	if err != nil {
		return 0, err
	}
	if err := frame.Reserve(op.resource(), shape.totalCharge); err != nil {
		return 0, err
	}
	reserved := true
	defer func() {
		if err != nil {
			e.result.Reset()
			e.workspace.reset()
		}
		if reserved {
			frame.Release(shape.totalCharge)
		}
	}()
	if err = e.workspace.prepare(shape); err != nil {
		return 0, err
	}
	if err = e.workspace.plan(op, left, right, columns, cancel); err != nil {
		return 0, err
	}
	payload, payloadErr := measureSetOutputPayload(e.workspace.selected, left, right, columns, cancel)
	if payloadErr != nil {
		return 0, payloadErr
	}
	charge = qcell.RetainedBytes(len(e.workspace.selected), columns, payload)
	if charge == math.MaxInt64 || charge > shape.outputCharge {
		return 0, fmt.Errorf("%w: measured output charge %d exceeds admitted %d", errSetSize, charge, shape.outputCharge)
	}
	if err = e.result.Begin(len(e.workspace.selected), columns, payload); err != nil {
		return 0, err
	}
	if err = publishSetOutput(&e.result, e.workspace.selected, left, right, columns, cancel); err != nil {
		return 0, err
	}
	if e.result.DataBytes() != e.result.PlannedData {
		return 0, e.result.SizingError(0)
	}
	if err = cancel.Err(); err != nil {
		return 0, err
	}
	// Workspace and unused worst-case output allowance cease to be logically
	// live after publication. Their capacities remain warmed in the executor.
	frame.Release(shape.totalCharge - charge)
	reserved = false
	e.workspace.reset()
	e.lastTotalCharge = shape.totalCharge
	return charge, nil
}

func validateSetInputs(left, right *qcell.Spool) (int, error) {
	if left == nil || right == nil {
		return 0, fmt.Errorf("%w: nil input", errSetInput)
	}
	if left.Rows < 0 || right.Rows < 0 || left.PlannedData < 0 || right.PlannedData < 0 ||
		left.DataBytes() != left.PlannedData || right.DataBytes() != right.PlannedData {
		return 0, errSetInput
	}
	if len(left.Columns) != len(right.Columns) {
		return 0, &setArityError{Left: len(left.Columns), Right: len(right.Columns)}
	}
	for column := range left.Columns {
		if len(left.Columns[column].Cells) != left.Rows || len(right.Columns[column].Cells) != right.Rows {
			return 0, fmt.Errorf("%w: column %d has lengths %d/%d for row counts %d/%d",
				errSetInput, column, len(left.Columns[column].Cells), len(right.Columns[column].Cells), left.Rows, right.Rows)
		}
	}
	return len(left.Columns), nil
}

type setExecutionShape struct {
	maxOutput    int
	maxEntries   int
	slotCapacity int
	outputCharge int64
	workCharge   int64
	totalCharge  int64
}

func measureSetExecution(op setOperation, left, right *qcell.Spool, columns int) (setExecutionShape, error) {
	rowsSum, ok := qcell.CheckedSizeAdd(left.Rows, right.Rows)
	if !ok {
		return setExecutionShape{}, errSetSize
	}
	var shape setExecutionShape
	switch op {
	case setUnionAll:
		shape.maxOutput = rowsSum
	case setUnionDistinct:
		shape.maxOutput, shape.maxEntries = rowsSum, rowsSum
	case setIntersectAll, setIntersectDistinct, setExceptAll:
		shape.maxOutput, shape.maxEntries = left.Rows, right.Rows
	case setExceptDistinct:
		shape.maxOutput, shape.maxEntries = left.Rows, rowsSum
	default:
		return setExecutionShape{}, errSetMode
	}
	var err error
	if shape.slotCapacity, err = setTableCapacity(shape.maxEntries); err != nil {
		return setExecutionShape{}, err
	}
	payload := int64(left.DataBytes())
	if op == setUnionAll || op == setUnionDistinct {
		payload = qcell.SaturatedBytes(payload, int64(right.DataBytes()))
	}
	if payload > int64(math.MaxInt) {
		return setExecutionShape{}, errSetSize
	}
	shape.outputCharge = qcell.RetainedBytes(shape.maxOutput, columns, payload)
	shape.workCharge = setWorkspaceRetainedBytes(shape.slotCapacity, shape.maxEntries, shape.maxOutput)
	shape.totalCharge = qcell.SaturatedBytes(shape.outputCharge, shape.workCharge)
	if payload == math.MaxInt64 || shape.outputCharge == math.MaxInt64 || shape.workCharge == math.MaxInt64 || shape.totalCharge == math.MaxInt64 {
		return setExecutionShape{}, errSetSize
	}
	return shape, nil
}

func setTableCapacity(entries int) (int, error) {
	if entries < 0 {
		return 0, errSetSize
	}
	if entries == 0 {
		return 0, nil
	}
	// slots store entry index + 1 in uint32.
	if uint64(entries) >= uint64(math.MaxUint32) {
		return 0, errSetSize
	}
	// 16-way SwissTable at 87.5% max load (14/16 slots per group).
	needSlots := (uint64(entries)*8 + 7 - 1) / 7
	groups := uint64(1)
	for groups*16 < needSlots {
		if groups > uint64(math.MaxInt)/(2*16) {
			return 0, errSetSize
		}
		groups <<= 1
	}
	return int(groups * 16), nil
}

func setWorkspaceRetainedBytes(slots, entries, selected int) int64 {
	if slots < 0 || entries < 0 || selected < 0 {
		return math.MaxInt64
	}
	ctrlBytes := int64(0)
	if slots > 0 {
		ctrlBytes = qcell.SaturatedBytes(int64(slots), 16)
	}
	return qcell.SaturatedBytes(ctrlBytes, qcell.SaturatedBytes(qcell.SaturatedProduct(int64(slots), 4),
		qcell.SaturatedBytes(
			qcell.SaturatedProduct(int64(entries), int64(reflect.TypeFor[setHashEntry]().Size())),
			qcell.SaturatedProduct(int64(selected), int64(reflect.TypeFor[setRowRef]().Size())),
		)))
}

func (w *setWorkspace) prepare(shape setExecutionShape) error {
	if !w.seedReady && shape.maxEntries != 0 {
		w.seed = maphash.MakeSeed()
		w.seedReady = true
	}
	if shape.slotCapacity == 0 {
		w.ctrl = w.ctrl[:0]
		w.slots = w.slots[:0]
		w.groupMask = 0
	} else {
		ctrlLen := shape.slotCapacity + 16
		if cap(w.ctrl) < ctrlLen {
			w.ctrl = make([]byte, ctrlLen)
		} else {
			w.ctrl = w.ctrl[:ctrlLen]
		}
		for i := 0; i < len(w.ctrl); i += 16 {
			copy(w.ctrl[i:i+16], swissEmptyCtrlGroup[:])
		}
		if cap(w.slots) < shape.slotCapacity {
			w.slots = make([]uint32, shape.slotCapacity)
		} else {
			w.slots = w.slots[:shape.slotCapacity]
		}
		w.groupMask = uint64(shape.slotCapacity/16 - 1)
	}
	if cap(w.entries) < shape.maxEntries {
		w.entries = make([]setHashEntry, 0, shape.maxEntries)
	} else {
		w.entries = w.entries[:0]
	}
	if cap(w.selected) < shape.maxOutput {
		w.selected = make([]setRowRef, 0, shape.maxOutput)
	} else {
		w.selected = w.selected[:0]
	}
	return nil
}

func (w *setWorkspace) appendAllRows(side setRowSide, rows int, cancel *qcell.CancelFlag) error {
	for row := 0; row < rows; row++ {
		if err := cancel.Checkpoint(row); err != nil {
			return err
		}
		w.selected = append(w.selected, setRowRef{row: row, side: side})
	}
	return nil
}

func (w *setWorkspace) plan(op setOperation, left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) error {
	if op == setUnionAll {
		if err := w.appendAllRows(setRowLeft, left.Rows, cancel); err != nil {
			return err
		}
		if err := w.appendAllRows(setRowRight, right.Rows, cancel); err != nil {
			return err
		}
		return cancel.Err()
	}
	if op == setUnionDistinct {
		if err := w.appendUnionDistinct(left, right, columns, cancel); err != nil {
			return err
		}
		return cancel.Err()
	}
	if len(w.slots) == 0 {
		if op == setExceptAll {
			if err := w.appendAllRows(setRowLeft, left.Rows, cancel); err != nil {
				return err
			}
		}
		return cancel.Err()
	}
	if err := w.countRightRows(left, right, columns, cancel); err != nil {
		return err
	}
	for row := 0; row < left.Rows; row++ {
		if err := cancel.Checkpoint(row); err != nil {
			return err
		}
		hash, err := hashSetRow(w.seed, left, row, columns, cancel)
		if err != nil {
			return err
		}
		if op == setExceptDistinct {
			entry, found, err := w.findOrInsert(hash, setRowLeft, left, row, left, right, columns, cancel)
			if err != nil {
				return err
			}
			if found && (entry.count != 0 || entry.used != 0) {
				continue
			}
			entry.used = 1
			w.selected = append(w.selected, setRowRef{row: row, side: setRowLeft})
			continue
		}
		entry, found, err := w.find(hash, left, row, left, right, columns, cancel)
		if err != nil {
			return err
		}
		switch op {
		case setIntersectAll:
			if found && entry.used < entry.count {
				entry.used++
				w.selected = append(w.selected, setRowRef{row: row, side: setRowLeft})
			}
		case setIntersectDistinct:
			if found && entry.count != 0 && entry.used == 0 {
				entry.used = 1
				w.selected = append(w.selected, setRowRef{row: row, side: setRowLeft})
			}
		case setExceptAll:
			if found && entry.used < entry.count {
				entry.used++
				continue
			}
			w.selected = append(w.selected, setRowRef{row: row, side: setRowLeft})
		default:
			return errSetMode
		}
	}
	return cancel.Err()
}

func (w *setWorkspace) probeEntry(hash uint64, source setRowSide, relation *qcell.Spool, row int, left, right *qcell.Spool, columns int, insert bool, cancel *qcell.CancelFlag) (*setHashEntry, bool, error) {
	if len(w.slots) == 0 {
		if insert {
			return nil, false, errSetSize
		}
		return nil, false, cancel.Err()
	}
	if insert && uint64(len(w.entries)) >= uint64(math.MaxUint32) {
		return nil, false, errSetSize
	}
	h2 := byte(hash & 0x7f)
	g := (hash >> 7) & w.groupMask
	numGroups := int(w.groupMask + 1)
	step := uint64(1)
	for probes := 0; probes < numGroups; probes++ {
		if err := cancel.Checkpoint(probes); err != nil {
			return nil, false, err
		}
		base := int(g * 16)
		grp := (*[16]byte)(w.ctrl[base:])
		for matches := qcell.SwissMatchH2(grp, h2); matches != 0; matches &= matches - 1 {
			cand := base + bits.TrailingZeros16(matches)
			entry := &w.entries[w.slots[cand]-1]
			if entry.hash == hash {
				candidate := left
				if entry.source == setRowRight {
					candidate = right
				}
				equal, err := setRowsEqual(candidate, entry.row, relation, row, columns, cancel)
				if err != nil {
					return nil, false, err
				}
				if equal {
					return entry, true, nil
				}
			}
		}
		if empty := qcell.SwissMatchEmpty(grp); empty != 0 {
			if !insert {
				return nil, false, nil
			}
			idx := base + bits.TrailingZeros16(empty)
			index := len(w.entries)
			w.entries = append(w.entries, setHashEntry{hash: hash, row: row, source: source})
			w.ctrl[idx] = h2
			if idx < 16 {
				w.ctrl[len(w.slots)+idx] = h2
			}
			w.slots[idx] = uint32(index + 1)
			return &w.entries[index], false, nil
		}
		g = (g + step) & w.groupMask
		step++
	}
	return nil, false, errSetSize
}

func (w *setWorkspace) findOrInsert(hash uint64, source setRowSide, relation *qcell.Spool, row int, left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) (*setHashEntry, bool, error) {
	return w.probeEntry(hash, source, relation, row, left, right, columns, true, cancel)
}

func (w *setWorkspace) appendUnionDistinct(left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) error {
	for _, source := range [...]setRowSide{setRowLeft, setRowRight} {
		relation := (setRowRef{side: source}).relation(left, right)
		for row := 0; row < relation.Rows; row++ {
			if err := cancel.Checkpoint(row); err != nil {
				return err
			}
			hash, err := hashSetRow(w.seed, relation, row, columns, cancel)
			if err != nil {
				return err
			}
			if _, found, err := w.findOrInsert(hash, source, relation, row, left, right, columns, cancel); err != nil {
				return err
			} else if found {
				continue
			}
			w.selected = append(w.selected, setRowRef{row: row, side: source})
		}
	}
	return nil
}

func (w *setWorkspace) countRightRows(left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) error {
	for row := 0; row < right.Rows; row++ {
		if err := cancel.Checkpoint(row); err != nil {
			return err
		}
		hash, err := hashSetRow(w.seed, right, row, columns, cancel)
		if err != nil {
			return err
		}
		entry, _, err := w.findOrInsert(hash, setRowRight, right, row, left, right, columns, cancel)
		if err != nil {
			return err
		}
		if entry.count == math.MaxInt {
			return errSetSize
		}
		entry.count++
	}
	return cancel.Err()
}

func (w *setWorkspace) find(hash uint64, relation *qcell.Spool, row int, left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) (*setHashEntry, bool, error) {
	return w.probeEntry(hash, setRowLeft, relation, row, left, right, columns, false, cancel)
}

var swissEmptyCtrlGroup = [16]byte{
	byte(0x80), byte(0x80), byte(0x80), byte(0x80),
	byte(0x80), byte(0x80), byte(0x80), byte(0x80),
	byte(0x80), byte(0x80), byte(0x80), byte(0x80),
	byte(0x80), byte(0x80), byte(0x80), byte(0x80),
}

func setRowsEqual(left *qcell.Spool, leftRow int, right *qcell.Spool, rightRow, columns int, cancel *qcell.CancelFlag) (bool, error) {
	for column := 0; column < columns; column++ {
		if err := cancel.Checkpoint(column); err != nil {
			return false, err
		}
		// compareCells' NULL equality is SQL IS NOT DISTINCT FROM semantics:
		// explicit null and the engine's missing marker share one duplicate class.
		if left.ColOwner(column).CompareCells(left.Columns[column].Cells[leftRow], right.ColOwner(column), right.Columns[column].Cells[rightRow]) != 0 {
			return false, nil
		}
	}
	return true, cancel.Err()
}

func hashSetRow(seed maphash.Seed, relation *qcell.Spool, row, columns int, cancel *qcell.CancelFlag) (uint64, error) {
	hash := qcell.InitRowHash(columns)
	for column := 0; column < columns; column++ {
		if err := cancel.Checkpoint(column); err != nil {
			return 0, err
		}
		c := relation.Columns[column].Cells[row]
		owner := relation.ColOwner(column)
		var kind qcell.Kind
		var valueHash uint64
		if c.Flags&qcell.SpoolFlagExternal == 0 {
			kind = c.Kind()
			switch kind {
			case qcell.KindNull:
				valueHash = 0x9e3779b97f4a7c15
			case qcell.KindBool:
				valueHash = 0xbf58476d1ce4e5b9
				if c.Bval() {
					valueHash = 0x9e3779b97f4a7c15
				}
			case qcell.KindNumber:
				if c.IsInt() {
					valueHash = qcell.HashExactInt64(seed, c.Ival)
				} else {
					valueHash = qcell.HashExactNumber(seed, owner.SliceAt(c.SlabID, c.RawOff, c.RawLen))
				}
			case qcell.KindString:
				valueHash = maphash.Bytes(seed, owner.StringBytesOf(c))
			default:
				valueHash = maphash.Bytes(seed, owner.SliceAt(c.SlabID, c.RawOff, c.RawLen))
			}
		} else {
			value := owner.ExtScalars[c.RawOff]
			kind = value.Kind
			valueHash = 0x9e3779b97f4a7c15
			if kind != qcell.KindNull {
				valueHash = qcell.HashValue(seed, value)
			}
		}
		hash = qcell.MixRowHash(hash, column, kind, valueHash)
	}
	return qcell.FinishRowHash(hash), cancel.Err()
}

func measureSetOutputPayload(selected []setRowRef, left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) (int64, error) {
	payload := int64(0)
	for at, ref := range selected {
		if err := cancel.Checkpoint(at); err != nil {
			return 0, err
		}
		relation := ref.relation(left, right)
		for column := 0; column < columns; column++ {
			n, err := relation.ColOwner(column).OwnedBytesOf(relation.Columns[column].Cells[ref.row], cancel)
			if err != nil {
				return 0, err
			}
			if payload = qcell.SaturatedBytes(payload, int64(n)); payload == math.MaxInt64 {
				return 0, errSetSize
			}
		}
	}
	return payload, cancel.Err()
}

func publishSetOutput(dst *qcell.Spool, selected []setRowRef, left, right *qcell.Spool, columns int, cancel *qcell.CancelFlag) error {
	for outputRow, ref := range selected {
		if err := cancel.Checkpoint(outputRow); err != nil {
			return err
		}
		relation := ref.relation(left, right)
		for column := 0; column < columns; column++ {
			if err := cancel.Checkpoint(column); err != nil {
				return err
			}
			owned, err := dst.CopySpoolCell(relation, column, ref.row, cancel)
			if err != nil {
				return err
			}
			dst.Columns[column].Cells[outputRow] = owned
		}
	}
	return cancel.Err()
}
