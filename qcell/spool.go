package qcell

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibemem/memlife"
)

const (
	spoolKindMask       uint8 = 0x07
	spoolFlagBoolTrue   uint8 = 1 << 3
	spoolFlagCompactDec uint8 = 1 << 3
	spoolFlagIsInt      uint8 = 1 << 4
	spoolFlagHasRaw     uint8 = 1 << 5
	spoolFlagSameSval   uint8 = 1 << 6
	SpoolFlagExternal   uint8 = 1 << 7

	SpoolSlabNone      uint32 = 0x7fffffff
	SpoolSlabNullBytes uint32 = 0x7ffffffe
	spoolSlabLargeBit  uint32 = 0x80000000

	spoolMinSlabBytes = 4 << 10
	spoolMaxSlabBytes = 256 << 10

	spoolPoolMaxDataCap = 4 << 20
	spoolPoolMaxCols    = 64
	spoolPoolMaxCells   = 128 << 10
	spoolPoolMaxExt     = 4096
)

// ErrSpoolSizing reports a publication exceeding its pre-sized byte plan.
var ErrSpoolSizing = errors.New("qcell: relation spool publication exceeded its sizing pass")

// SpoolSpan locates bytes stored inside a Spool's immutable arena slabs.
type SpoolSpan struct {
	SlabID uint32
	Off    uint32
	Length uint32
}

// SpoolCell is a 24-byte pointer-free cell descriptor (0 Go pointers).
type SpoolCell struct {
	Flags  uint8
	_      [3]byte
	RawOff uint32
	RawLen uint32
	SlabID uint32
	Ival   int64
}

// SpoolCellBytes is the size of one SpoolCell descriptor.
var SpoolCellBytes = int64(reflect.TypeFor[SpoolCell]().Size())

func (c SpoolCell) Kind() Kind   { return Kind(c.Flags & spoolKindMask) }
func (c SpoolCell) IsInt() bool  { return c.Flags&spoolFlagIsInt != 0 }
func (c SpoolCell) Bval() bool   { return c.Flags&spoolFlagBoolTrue != 0 }
func (c SpoolCell) HasRaw() bool { return c.Flags&spoolFlagHasRaw != 0 }

// MissingSpoolCell returns an absent-path SpoolCell.
func MissingSpoolCell() SpoolCell {
	return SpoolCell{Flags: uint8(KindNull), SlabID: SpoolSlabNone, Ival: -1}
}

// NullSpoolCell returns an explicit JSON null SpoolCell.
func NullSpoolCell() SpoolCell {
	return SpoolCell{
		Flags:  uint8(KindNull) | spoolFlagHasRaw,
		RawLen: uint32(len(nullBytes)),
		SlabID: SpoolSlabNullBytes,
		Ival:   -1,
	}
}

// SpoolColumn pairs a pointer-free slice of SpoolCells with an optional owner
// for zero-copy view columns.
type SpoolColumn struct {
	Cells []SpoolCell
	Owner *Spool
}

var (
	spoolPool        = memlife.NewPool(func() *Spool { return nil }, (*Spool).resetForPool)
	spoolWrapperPool = memlife.NewPool[Spool](nil, nil)
)

// Spool is a columnar, slab-backed, pointer-free value container used to pass
// intermediate relations between setkernel and windowkernel operators.
type Spool struct {
	Columns     []SpoolColumn
	Slabs       [][]byte
	LargeSlabs  [][]byte
	ExtStrings  []SpoolSpan
	ExtScalars  []Scalar
	activeSlab  int
	largeUsed   int
	dataLen     int
	dataCap     int
	Rows        int
	PlannedData int
}

// ColOwner returns the Spool that owns column col's arena bytes.
func (s *Spool) ColOwner(col int) *Spool {
	if o := s.Columns[col].Owner; o != nil {
		return o
	}
	return s
}

// DataBytes returns total logical payload bytes written to s.
func (s *Spool) DataBytes() int {
	if s == nil {
		return 0
	}
	return s.dataLen
}

// DataCapacity returns total arena slab capacity retained by s.
func (s *Spool) DataCapacity() int {
	if s == nil {
		return 0
	}
	return s.dataCap
}

// ColumnCount returns the number of columns in s.
func (s *Spool) ColumnCount() int {
	if s == nil {
		return 0
	}
	return len(s.Columns)
}

func (s *Spool) isEmptyStorage() bool {
	return cap(s.Columns) == 0 && s.dataCap == 0 && len(s.Slabs) == 0 &&
		len(s.LargeSlabs) == 0 && cap(s.ExtScalars) == 0 && cap(s.ExtStrings) == 0
}

func (s *Spool) withinPoolCap() bool {
	if s.dataCap > spoolPoolMaxDataCap ||
		cap(s.Slabs) > spoolPoolMaxDataCap/spoolMinSlabBytes ||
		cap(s.LargeSlabs) > spoolPoolMaxDataCap/spoolMaxSlabBytes ||
		cap(s.Columns) > spoolPoolMaxCols ||
		cap(s.ExtScalars) > spoolPoolMaxExt ||
		cap(s.ExtStrings) > spoolPoolMaxExt {
		return false
	}
	totalCells := 0
	for _, col := range s.Columns[:cap(s.Columns)] {
		c := cap(col.Cells)
		if c > spoolPoolMaxCells-totalCells {
			return false
		}
		totalCells += c
	}
	return true
}

func (s *Spool) acquirePooled() {
	if s == nil || !s.isEmptyStorage() {
		return
	}
	p := spoolPool.Get()
	if p == nil {
		return
	}
	*s = *p
	*p = Spool{}
	spoolWrapperPool.Put(p)
}

func (s *Spool) resetSlabs() {
	for i := range s.Slabs {
		s.Slabs[i] = s.Slabs[i][:0]
	}
	for i := range s.LargeSlabs {
		s.LargeSlabs[i] = s.LargeSlabs[i][:0]
	}
	s.activeSlab = 0
	s.largeUsed = 0
	s.dataLen = 0
}

// Reset clears logical contents while retaining warmed backing slabs.
func (s *Spool) Reset() {
	if s == nil {
		return
	}
	for i := range s.Columns {
		s.Columns[i].Cells = s.Columns[i].Cells[:0]
		s.Columns[i].Owner = nil
	}
	if len(s.ExtScalars) != 0 {
		clear(s.ExtScalars)
	}
	s.ExtScalars = s.ExtScalars[:0]
	s.ExtStrings = s.ExtStrings[:0]
	s.resetSlabs()
	s.Rows = 0
	s.PlannedData = 0
}

func (s *Spool) resetForPool() bool {
	if !s.withinPoolCap() {
		return false
	}
	s.Columns = s.Columns[:cap(s.Columns)]
	s.ExtScalars = s.ExtScalars[:cap(s.ExtScalars)]
	s.Reset()
	s.Columns = s.Columns[:0]
	return true
}

// Release returns s's backing storage to the bounded pool (or GC if oversized).
func (s *Spool) Release() {
	if s == nil {
		return
	}
	if s.isEmptyStorage() {
		*s = Spool{}
		return
	}
	p := spoolWrapperPool.Get()
	*p = *s
	*s = Spool{}
	spoolPool.Put(p)
}

// SliceAt returns the arena byte slice referenced by (slabID, off, length).
func (s *Spool) SliceAt(slabID, off, length uint32) []byte {
	if length == 0 || slabID == SpoolSlabNone {
		return nil
	}
	if slabID == SpoolSlabNullBytes {
		return nullBytes
	}
	if slabID&spoolSlabLargeBit != 0 {
		idx := slabID &^ spoolSlabLargeBit
		return s.LargeSlabs[idx][off : off+length : off+length]
	}
	return s.Slabs[slabID][off : off+length : off+length]
}

// RawOf returns the raw JSON bytes of c inside s.
func (s *Spool) RawOf(c SpoolCell) []byte {
	if c.Flags&SpoolFlagExternal != 0 {
		return s.ExtScalars[c.RawOff].Raw
	}
	if c.Flags&spoolFlagHasRaw == 0 {
		return nil
	}
	if c.SlabID == SpoolSlabNullBytes {
		return nullBytes
	}
	return s.SliceAt(c.SlabID, c.RawOff, c.RawLen)
}

// ScalarOf decodes c into a Scalar borrowing s's arena bytes.
func (s *Spool) ScalarOf(c SpoolCell) Scalar {
	if c.Flags&SpoolFlagExternal != 0 {
		return s.ExtScalars[c.RawOff]
	}
	kind := c.Kind()
	raw := s.RawOf(c)
	switch kind {
	case KindNull:
		return Scalar{Kind: KindNull, Raw: raw}
	case KindBool:
		return Scalar{Kind: KindBool, Bval: c.Bval(), Raw: raw}
	case KindNumber:
		return Scalar{Kind: KindNumber, Num: raw, IsInt: c.IsInt(), Ival: c.Ival, Raw: raw}
	case KindString:
		if c.Flags&spoolFlagSameSval != 0 && len(raw) >= 2 {
			return Scalar{Kind: KindString, Sval: byteview.String(raw[1 : len(raw)-1]), Raw: raw}
		}
		if c.Ival >= 0 {
			sp := s.ExtStrings[c.Ival]
			return Scalar{Kind: KindString, Sval: byteview.String(s.SliceAt(sp.SlabID, sp.Off, sp.Length)), Raw: raw}
		}
		return Scalar{Kind: KindString, Raw: raw}
	default:
		if c.Ival >= 0 {
			sp := s.ExtStrings[c.Ival]
			return Scalar{Kind: KindContainer, Sval: byteview.String(s.SliceAt(sp.SlabID, sp.Off, sp.Length)), Raw: raw}
		}
		return Scalar{Kind: KindContainer, Raw: raw}
	}
}

// ScalarAt returns column col, row row as a Scalar.
func (s *Spool) ScalarAt(col, row int) Scalar {
	return s.ColOwner(col).ScalarOf(s.Columns[col].Cells[row])
}

// RawAt returns column col, row row's raw JSON bytes.
func (s *Spool) RawAt(col, row int) []byte {
	return s.ColOwner(col).RawOf(s.Columns[col].Cells[row])
}

// CellAtOrNull returns the Cell at (col, row), or NullCell if out of bounds.
func (s *Spool) CellAtOrNull(col, row int) Cell {
	if s == nil || col < 0 || col >= len(s.Columns) || row < 0 || row >= len(s.Columns[col].Cells) {
		return NullCell()
	}
	return CellFromScalar(s.ScalarAt(col, row))
}

// MissingAtOrFalse reports whether (col, row) is an absent-path marker.
func (s *Spool) MissingAtOrFalse(col, row int) bool {
	if s == nil || col < 0 || col >= len(s.Columns) || row < 0 || row >= len(s.Columns[col].Cells) {
		return false
	}
	c := s.Columns[col].Cells[row]
	if c.Flags&SpoolFlagExternal != 0 {
		v := s.ColOwner(col).ExtScalars[c.RawOff]
		return v.Kind == KindNull && v.Raw == nil
	}
	return c.Kind() == KindNull && c.Flags&spoolFlagHasRaw == 0
}

// StringBytesOf returns the decoded UTF-8 bytes of a KindString SpoolCell.
func (s *Spool) StringBytesOf(c SpoolCell) []byte {
	if c.Flags&spoolFlagSameSval != 0 && c.RawLen >= 2 {
		raw := s.SliceAt(c.SlabID, c.RawOff, c.RawLen)
		return raw[1 : len(raw)-1]
	}
	if c.Ival >= 0 {
		sp := s.ExtStrings[c.Ival]
		return s.SliceAt(sp.SlabID, sp.Off, sp.Length)
	}
	return nil
}

// AddExtString appends a secondary decoded-string span descriptor.
func (s *Spool) AddExtString(slabID, off, length uint32) int64 {
	idx := int64(len(s.ExtStrings))
	s.ExtStrings = append(s.ExtStrings, SpoolSpan{SlabID: slabID, Off: off, Length: length})
	return idx
}

// MakeCell constructs a SpoolCell descriptor referencing (slabID, off, length).
func (s *Spool) MakeCell(kind Kind, hasRaw bool, slabID, off, length uint32) SpoolCell {
	return s.makeCell(kind, hasRaw, slabID, off, length)
}

func (s *Spool) makeCell(kind Kind, hasRaw bool, slabID, off, length uint32) SpoolCell {
	flags := uint8(kind)
	if hasRaw && length > 0 {
		flags |= spoolFlagHasRaw
	}
	return SpoolCell{Flags: flags, RawOff: off, RawLen: length, SlabID: slabID, Ival: -1}
}

// KindAt returns the Kind of column col, row row.
func (s *Spool) KindAt(col, row int) Kind {
	c := s.Columns[col].Cells[row]
	if c.Flags&SpoolFlagExternal != 0 {
		return s.ColOwner(col).ExtScalars[c.RawOff].Kind
	}
	return c.Kind()
}

// EncodedStringBytesCancelable returns JSON-encoded byte length of text and whether escaping is required.
func EncodedStringBytesCancelable(text string, cancel *CancelFlag) (int, bool, error) {
	return encodedStringBytesCancelable(text, cancel)
}

// JSONStringEscapedCancelable reports whether raw contains backslash escapes.
func JSONStringEscapedCancelable(raw []byte, cancel *CancelFlag) (bool, error) {
	if cancel == nil {
		return bytes.IndexByte(raw, '\\') >= 0, nil
	}
	for i, b := range raw {
		if err := cancel.Checkpoint(i); err != nil {
			return false, err
		}
		if b == '\\' {
			return true, nil
		}
	}
	return false, cancel.Err()
}

// BeginGrow resets s for incremental slab growth with an initial row/column layout.
func (s *Spool) BeginGrow(rows, columns, dataHint int) {
	s.acquirePooled()
	if cap(s.Columns) < columns {
		s.Columns = make([]SpoolColumn, columns)
	} else {
		s.Columns = s.Columns[:columns]
	}
	for i := range s.Columns {
		if cap(s.Columns[i].Cells) < rows {
			s.Columns[i].Cells = make([]SpoolCell, rows)
		} else {
			s.Columns[i].Cells = s.Columns[i].Cells[:rows]
		}
		s.Columns[i].Owner = nil
	}
	if len(s.ExtScalars) != 0 {
		clear(s.ExtScalars)
	}
	s.ExtScalars = s.ExtScalars[:0]
	s.ExtStrings = s.ExtStrings[:0]
	s.resetSlabs()
	if dataHint > 0 {
		if dataHint > spoolMaxSlabBytes {
			dataHint = spoolMaxSlabBytes
		}
		if len(s.Slabs) == 0 {
			s.Slabs = append(s.Slabs, make([]byte, 0, dataHint))
			s.dataCap += dataHint
		} else if len(s.Slabs) == 1 && cap(s.Slabs[0]) < dataHint {
			oldCap := cap(s.Slabs[0])
			s.Slabs[0] = make([]byte, 0, dataHint)
			s.dataCap += dataHint - oldCap
		}
	}
	s.Rows = rows
	s.PlannedData = 0
}

// AllocGrowHintSpan bump-allocates need bytes across bump-allocated arena slabs.
func (s *Spool) AllocGrowHintSpan(need, initialHint int, maxBudgetExtra int64) (slabID, off uint32, dst []byte) {
	if need <= 0 {
		return SpoolSlabNone, 0, nil
	}
	if need > spoolMaxSlabBytes {
		idx := s.largeUsed
		if idx < len(s.LargeSlabs) {
			if cap(s.LargeSlabs[idx]) < need {
				oldCap := cap(s.LargeSlabs[idx])
				s.LargeSlabs[idx] = make([]byte, 0, need)
				s.dataCap += need - oldCap
			}
		} else {
			s.LargeSlabs = append(s.LargeSlabs, make([]byte, 0, need))
			s.dataCap += need
		}
		s.largeUsed++
		slab := s.LargeSlabs[idx][:need]
		s.LargeSlabs[idx] = slab
		s.dataLen += need
		return uint32(idx) | spoolSlabLargeBit, 0, slab[:need:need]
	}
	if s.activeSlab < len(s.Slabs) && cap(s.Slabs[s.activeSlab])-len(s.Slabs[s.activeSlab]) >= need {
		slab := s.Slabs[s.activeSlab]
		start := len(slab)
		end := start + need
		s.Slabs[s.activeSlab] = slab[:end]
		s.dataLen += need
		return uint32(s.activeSlab), uint32(start), slab[start:end:end]
	}
	for next := s.activeSlab + 1; next < len(s.Slabs); next++ {
		if cap(s.Slabs[next])-len(s.Slabs[next]) >= need {
			s.activeSlab = next
			slab := s.Slabs[next]
			start := len(slab)
			end := start + need
			s.Slabs[next] = slab[:end]
			s.dataLen += need
			return uint32(next), uint32(start), slab[start:end:end]
		}
	}
	slabSize := spoolMinSlabBytes
	if len(s.Slabs) == 0 && initialHint > 0 {
		slabSize = initialHint
	} else if len(s.Slabs) > 0 {
		if p := cap(s.Slabs[len(s.Slabs)-1]) * 2; p > slabSize {
			slabSize = p
		}
	}
	if slabSize > spoolMaxSlabBytes {
		slabSize = spoolMaxSlabBytes
	}
	if maxBudgetExtra >= 0 {
		if maxAllowed := SaturatedBytes(int64(need), maxBudgetExtra); int64(slabSize) > maxAllowed {
			slabSize = int(maxAllowed)
		}
	}
	if slabSize < need {
		slabSize = need
	}
	slab := make([]byte, need, slabSize)
	idx := len(s.Slabs)
	s.activeSlab = idx
	s.Slabs = append(s.Slabs, slab)
	s.dataCap += slabSize
	s.dataLen += need
	return uint32(idx), 0, slab[:need:need]
}

// CompactDecPow10 exposes powers of 10 for compact decimal comparisons.
var CompactDecPow10 = compactDecPow10

// PackCompactDecimal encodes a short fixed-point decimal spelling into (mantissa<<4)|scale.
func PackCompactDecimal(raw []byte) (int64, bool) { return packCompactDecimal(raw) }

// CompareCells compares cell lc (owned by lo) against rc (owned by ro).
func (lo *Spool) CompareCells(lc SpoolCell, ro *Spool, rc SpoolCell) int {
	if (lc.Flags|rc.Flags)&SpoolFlagExternal != 0 {
		return CompareScalar(lo.ScalarOf(lc), ro.ScalarOf(rc))
	}
	lk, rk := lc.Kind(), rc.Kind()
	if lk != rk {
		return cmp.Compare(lk, rk)
	}
	switch lk {
	case KindNull:
		return 0
	case KindBool:
		lb, rb := lc.Bval(), rc.Bval()
		if lb == rb {
			return 0
		}
		if !lb {
			return -1
		}
		return 1
	case KindNumber:
		const numFast = spoolFlagIsInt | spoolFlagCompactDec
		lf, rf := lc.Flags&numFast, rc.Flags&numFast
		if lf != 0 && rf != 0 {
			if lf == rf && (lf == spoolFlagIsInt || (lc.Ival&0x0f) == (rc.Ival&0x0f)) {
				return cmp.Compare(lc.Ival, rc.Ival)
			}
			var lm, rm int64
			var ls, rs int
			if lf&spoolFlagIsInt != 0 {
				lm, ls = lc.Ival, 0
			} else {
				lm, ls = lc.Ival>>4, int(lc.Ival&0x0f)
			}
			if rf&spoolFlagIsInt != 0 {
				rm, rs = rc.Ival, 0
			} else {
				rm, rs = rc.Ival>>4, int(rc.Ival&0x0f)
			}
			if c, ok := compareScaledInt64(lm, ls, rm, rs); ok {
				return c
			}
		}
		ls := lo.SliceAt(lc.SlabID, lc.RawOff, lc.RawLen)
		rs := ro.SliceAt(rc.SlabID, rc.RawOff, rc.RawLen)
		if bytes.Equal(ls, rs) {
			return 0
		}
		return filterterm.CompareValidatedJSONNumbers(ls, rs)
	case KindString:
		return bytes.Compare(lo.StringBytesOf(lc), ro.StringBytesOf(rc))
	default:
		return bytes.Compare(lo.SliceAt(lc.SlabID, lc.RawOff, lc.RawLen), ro.SliceAt(rc.SlabID, rc.RawOff, rc.RawLen))
	}
}

var compactDecPow10 = [16]int64{
	1, 10, 100, 1_000, 10_000, 100_000, 1_000_000, 10_000_000,
	100_000_000, 1_000_000_000, 10_000_000_000, 100_000_000_000,
	1_000_000_000_000, 10_000_000_000_000, 100_000_000_000_000,
	1_000_000_000_000_000,
}

func packCompactDecimal(raw []byte) (int64, bool) {
	n := len(raw)
	if n < 3 || n > 16 {
		return 0, false
	}
	i := 0
	neg := raw[0] == '-'
	if neg {
		i = 1
	}
	if i >= n {
		return 0, false
	}
	d := raw[i] - '0'
	if d > 9 {
		return 0, false
	}
	mag := uint64(d)
	i++
	for ; i < n; i++ {
		c := raw[i]
		if c == '.' {
			break
		}
		d := c - '0'
		if d > 9 {
			return 0, false
		}
		mag = mag*10 + uint64(d)
	}
	if i >= n-1 {
		return 0, false
	}
	i++
	fracStart := i
	for ; i < n; i++ {
		d := raw[i] - '0'
		if d > 9 {
			return 0, false
		}
		mag = mag*10 + uint64(d)
	}
	scale := n - fracStart
	if scale > 15 {
		return 0, false
	}
	m := int64(mag)
	if neg && m != 0 {
		m = -m
	}
	return (m << 4) | int64(scale), true
}

func compareScaledInt64(lm int64, ls int, rm int64, rs int) (int, bool) {
	if ls == rs {
		return cmp.Compare(lm, rm), true
	}
	if ls < rs {
		p := compactDecPow10[rs-ls]
		limit := math.MaxInt64 / p
		if lm > limit || lm < -limit {
			return 0, false
		}
		return cmp.Compare(lm*p, rm), true
	}
	p := compactDecPow10[ls-rs]
	limit := math.MaxInt64 / p
	if rm > limit || rm < -limit {
		return 0, false
	}
	return cmp.Compare(lm, rm*p), true
}

// RetainedBytes computes the conservative retained byte footprint of a Spool.
func RetainedBytes(rows, columns int, payload int64) int64 {
	if rows < 0 || columns < 0 || payload < 0 {
		return math.MaxInt64
	}
	colHeaders := SaturatedProduct(int64(columns), int64(reflect.TypeFor[SpoolColumn]().Size()))
	cellBytes := SaturatedProduct(SaturatedProduct(int64(rows), int64(columns)), SpoolCellBytes)
	return SaturatedBytes(SaturatedBytes(colHeaders, cellBytes), payload)
}

// Begin pre-sizes s for an exact publication of rows × columns and payload bytes.
func (s *Spool) Begin(rows, columns int, payload int64) error {
	if payload > int64(math.MaxInt) {
		return fmt.Errorf("qcell: relation spool payload exceeds address space")
	}
	s.acquirePooled()
	if cap(s.Columns) < columns {
		s.Columns = make([]SpoolColumn, columns)
	} else {
		s.Columns = s.Columns[:columns]
	}
	for i := range s.Columns {
		if cap(s.Columns[i].Cells) < rows {
			s.Columns[i].Cells = make([]SpoolCell, rows)
		} else {
			s.Columns[i].Cells = s.Columns[i].Cells[:rows]
		}
		s.Columns[i].Owner = nil
	}
	if len(s.ExtScalars) != 0 {
		clear(s.ExtScalars)
	}
	s.ExtScalars = s.ExtScalars[:0]
	s.ExtStrings = s.ExtStrings[:0]
	s.resetSlabs()
	need := int(payload)
	if need > 0 {
		if len(s.Slabs) == 0 || cap(s.Slabs[0]) < need {
			found := -1
			for i := 1; i < len(s.Slabs); i++ {
				if cap(s.Slabs[i]) >= need {
					found = i
					break
				}
			}
			if found >= 0 {
				s.Slabs[0], s.Slabs[found] = s.Slabs[found], s.Slabs[0]
			} else {
				slab := make([]byte, 0, need)
				if len(s.Slabs) == 0 {
					s.Slabs = append(s.Slabs, slab)
					s.dataCap += need
				} else {
					s.dataCap += need - cap(s.Slabs[0])
					s.Slabs[0] = slab
				}
			}
		}
	}
	s.activeSlab = 0
	s.Rows = rows
	s.PlannedData = need
	return nil
}

// AllocPlannedSpan allocates need bytes out of the pre-sized slab 0.
func (s *Spool) AllocPlannedSpan(need int) (slabID, off uint32, dst []byte, err error) {
	if additional := need; additional < 0 || s.dataLen > s.PlannedData || additional > s.PlannedData-s.dataLen {
		return SpoolSlabNone, 0, nil, s.SizingError(additional)
	}
	if need == 0 {
		return SpoolSlabNone, 0, nil, nil
	}
	if len(s.Slabs) == 0 || need > cap(s.Slabs[0])-len(s.Slabs[0]) {
		return SpoolSlabNone, 0, nil, s.SizingError(need)
	}
	slab := s.Slabs[0]
	start := len(slab)
	end := start + need
	s.Slabs[0] = slab[:end]
	s.dataLen += need
	return 0, uint32(start), slab[start:end:end], nil
}

// SizingError returns an annotated ErrSpoolSizing error.
func (s *Spool) SizingError(additional int) error {
	return fmt.Errorf("%w: planned=%d used=%d additional=%d capacity=%d",
		ErrSpoolSizing, s.PlannedData, s.dataLen, additional, s.dataCap)
}

// CopyBytesCancelable copies src into dst in 32 KiB cancelable chunks.
func CopyBytesCancelable(dst, src []byte, cancel *CancelFlag) error {
	if cancel == nil {
		copy(dst, src)
		return nil
	}
	const chunk = 32 << 10
	for len(src) != 0 {
		if err := cancel.Err(); err != nil {
			return err
		}
		n := min(len(src), chunk)
		copy(dst[:n], src[:n])
		dst = dst[n:]
		src = src[n:]
	}
	return cancel.Err()
}

// AppendOwnedBytesSpan copies src into the pre-sized slab 0.
func (s *Spool) AppendOwnedBytesSpan(src []byte, cancel *CancelFlag) (uint32, uint32, []byte, error) {
	slabID, off, dst, err := s.AllocPlannedSpan(len(src))
	if err != nil {
		return SpoolSlabNone, 0, nil, err
	}
	if err = CopyBytesCancelable(dst, src, cancel); err != nil {
		return SpoolSlabNone, 0, nil, err
	}
	return slabID, off, dst, nil
}

// EncodedCellJSONBytes returns the exact byte length of c's JSON representation.
func EncodedCellJSONBytes(c Cell) int {
	if len(c.Raw) != 0 {
		return len(c.Raw)
	}
	switch c.Kind {
	case KindNull:
		if c.IsMissing() {
			return 0
		}
		return 4
	case KindBool:
		if c.Bool {
			return 4
		}
		return 5
	case KindNumber:
		if c.IsInt {
			var buf [20]byte
			return len(strconv.AppendInt(buf[:0], c.Int, 10))
		}
		return len(c.Raw)
	case KindString:
		n, _, _ := encodedStringBytesCancelable(c.Text, nil)
		return n
	default:
		return len(c.Raw)
	}
}

func encodedStringBytesCancelable(text string, cancel *CancelFlag) (n int, escaped bool, err error) {
	n = 2
	for i := range len(text) {
		if cancel != nil {
			if err := cancel.Checkpoint(i); err != nil {
				return 0, false, err
			}
		}
		add := 1
		switch text[i] {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			add = 2
			escaped = true
		default:
			if text[i] < 0x20 {
				add = 6
				escaped = true
			}
		}
		if add > math.MaxInt-n {
			return math.MaxInt, true, nil
		}
		n += add
	}
	return n, escaped, cancel.Err()
}

// EncodeJSONStringInto writes JSON-quoted text into dst.
func EncodeJSONStringInto(dst []byte, text string, escaped bool, cancel *CancelFlag) error {
	if !escaped {
		dst[0] = '"'
		if err := CopyBytesCancelable(dst[1:len(dst)-1], byteview.Bytes(text), cancel); err != nil {
			return err
		}
		dst[len(dst)-1] = '"'
		return nil
	}
	const hex = "0123456789abcdef"
	dst[0] = '"'
	pos := 1
	runStart := 0
	for i := range len(text) {
		if cancel != nil {
			if err := cancel.Checkpoint(i); err != nil {
				return err
			}
		}
		b := text[i]
		if b >= 0x20 && b != '"' && b != '\\' {
			continue
		}
		if i > runStart {
			pos += copy(dst[pos:], text[runStart:i])
		}
		switch b {
		case '"', '\\':
			dst[pos], dst[pos+1] = '\\', b
			pos += 2
		case '\b':
			dst[pos], dst[pos+1] = '\\', 'b'
			pos += 2
		case '\f':
			dst[pos], dst[pos+1] = '\\', 'f'
			pos += 2
		case '\n':
			dst[pos], dst[pos+1] = '\\', 'n'
			pos += 2
		case '\r':
			dst[pos], dst[pos+1] = '\\', 'r'
			pos += 2
		case '\t':
			dst[pos], dst[pos+1] = '\\', 't'
			pos += 2
		default:
			dst[pos], dst[pos+1], dst[pos+2], dst[pos+3] = '\\', 'u', '0', '0'
			dst[pos+4], dst[pos+5] = hex[b>>4], hex[b&0x0f]
			pos += 6
		}
		runStart = i + 1
	}
	if runStart < len(text) {
		pos += copy(dst[pos:], text[runStart:])
	}
	dst[pos] = '"'
	return nil
}

// OwnCell copies cell into s's pre-sized slab 0.
func (s *Spool) OwnCell(cell Cell, cancel *CancelFlag) (SpoolCell, error) {
	if cell.IsMissing() {
		return MissingSpoolCell(), nil
	}
	var slabID, off uint32
	var raw []byte
	escapedKnown, escaped := false, false
	if len(cell.Raw) != 0 {
		var err error
		slabID, off, raw, err = s.AppendOwnedBytesSpan(cell.Raw, cancel)
		if err != nil {
			return SpoolCell{}, err
		}
	} else if cell.Kind == KindNumber {
		need := EncodedCellJSONBytes(cell)
		var dst []byte
		var err error
		slabID, off, dst, err = s.AllocPlannedSpan(need)
		if err != nil {
			return SpoolCell{}, err
		}
		written := strconv.AppendInt(dst[:0], cell.Int, 10)
		raw = written[:need:need]
	} else if cell.Kind == KindString {
		need, esc, err := encodedStringBytesCancelable(cell.Text, cancel)
		if err != nil {
			return SpoolCell{}, err
		}
		var dst []byte
		slabID, off, dst, err = s.AllocPlannedSpan(need)
		if err != nil {
			return SpoolCell{}, err
		}
		if err = EncodeJSONStringInto(dst, cell.Text, esc, cancel); err != nil {
			return SpoolCell{}, err
		}
		raw, escaped, escapedKnown = dst, esc, true
	} else if cell.Kind == KindNull {
		return NullSpoolCell(), nil
	}
	hasRaw := len(raw) > 0
	rawLen := uint32(len(raw))
	switch cell.Kind {
	case KindNull:
		return NullSpoolCell(), nil
	case KindBool:
		sc := s.makeCell(KindBool, hasRaw, slabID, off, rawLen)
		if cell.Bool {
			sc.Flags |= spoolFlagBoolTrue
		}
		return sc, nil
	case KindNumber:
		sc := s.makeCell(KindNumber, hasRaw, slabID, off, rawLen)
		if cell.IsInt {
			sc.Flags |= spoolFlagIsInt
			sc.Ival = cell.Int
		} else if i, ok := int64Spelling(byteview.String(raw)); ok {
			sc.Flags |= spoolFlagIsInt
			sc.Ival = i
		} else if packed, ok := packCompactDecimal(raw); ok {
			sc.Flags |= spoolFlagCompactDec
			sc.Ival = packed
		}
		return sc, nil
	case KindString:
		if !escapedKnown {
			escaped = bytes.IndexByte(raw, '\\') >= 0
		}
		sc := s.makeCell(KindString, hasRaw, slabID, off, rawLen)
		if len(raw) >= 2 && !escaped {
			sc.Flags |= spoolFlagSameSval
			return sc, nil
		}
		if len(cell.Text) == 0 {
			return sc, nil
		}
		dSlab, dOff, decoded, err := s.AppendOwnedBytesSpan(byteview.Bytes(cell.Text), cancel)
		if err != nil {
			return SpoolCell{}, err
		}
		sc.Ival = s.AddExtString(dSlab, dOff, uint32(len(decoded)))
		return sc, nil
	default:
		return s.makeCell(KindContainer, hasRaw, slabID, off, rawLen), nil
	}
}

// OwnedBytesOf returns the exact planned byte payload required to copy c into
// another Spool without decoding through Scalar or Cell.
func (s *Spool) OwnedBytesOf(c SpoolCell, cancel *CancelFlag) (int, error) {
	if c.Flags&SpoolFlagExternal != 0 {
		return EncodedCellJSONBytes(CellFromScalar(s.ExtScalars[c.RawOff])), cancel.Err()
	}
	if c.Kind() == KindNull && c.Flags&spoolFlagHasRaw == 0 {
		return 0, nil
	}
	n := int(c.RawLen)
	if (c.Kind() == KindString && c.Flags&spoolFlagSameSval == 0 || c.Kind() == KindContainer) && c.Ival >= 0 {
		n += int(s.ExtStrings[c.Ival].Length)
	}
	return n, nil
}

// CopySpoolCell copies src[srcCol, srcRow] directly into s's pre-sized slabs.
func (s *Spool) CopySpoolCell(src *Spool, srcCol, srcRow int, cancel *CancelFlag) (SpoolCell, error) {
	owner := src.ColOwner(srcCol)
	c := src.Columns[srcCol].Cells[srcRow]
	if c.Flags&SpoolFlagExternal != 0 {
		return s.OwnCell(CellFromScalar(owner.ExtScalars[c.RawOff]), cancel)
	}
	if c.Kind() == KindNull && c.Flags&spoolFlagHasRaw == 0 {
		return MissingSpoolCell(), nil
	}
	var slabID, off, rawLen uint32
	if c.Flags&spoolFlagHasRaw != 0 && c.RawLen != 0 {
		raw := owner.SliceAt(c.SlabID, c.RawOff, c.RawLen)
		var err error
		slabID, off, _, err = s.AppendOwnedBytesSpan(raw, cancel)
		if err != nil {
			return SpoolCell{}, err
		}
		rawLen = c.RawLen
	} else {
		slabID = SpoolSlabNone
	}
	out := SpoolCell{
		Flags:  c.Flags,
		RawOff: off,
		RawLen: rawLen,
		SlabID: slabID,
		Ival:   -1,
	}
	switch c.Kind() {
	case KindNumber:
		if c.IsInt() || c.Flags&spoolFlagCompactDec != 0 {
			out.Ival = c.Ival
		}
	case KindString, KindContainer:
		if (c.Kind() == KindContainer || c.Flags&spoolFlagSameSval == 0) && c.Ival >= 0 {
			sp := owner.ExtStrings[c.Ival]
			dec := owner.SliceAt(sp.SlabID, sp.Off, sp.Length)
			dSlab, dOff, _, err := s.AppendOwnedBytesSpan(dec, cancel)
			if err != nil {
				return SpoolCell{}, err
			}
			out.Ival = s.AddExtString(dSlab, dOff, sp.Length)
		}
	}
	return out, nil
}
