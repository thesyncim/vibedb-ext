package qcell

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"hash/maphash"
	"math"
	"math/bits"
	"strconv"
	"time"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibeexpr/pginput"
	"github.com/thesyncim/vibejson/x/byteview"
)

// Kind is a value's rank in the total order over JSON/SQL values:
// Null < Bool < Number < String < Container.
type Kind uint8

const (
	KindNull Kind = iota
	KindBool
	KindNumber
	KindString
	KindContainer
)

// CellFlag marks an explicit SQL NULL vs an absent/missing path.
const CellMissing uint8 = 1 << 0

// Cell is a caller-facing value passed into Spool writers.
type Cell struct {
	Kind  Kind
	Flag  uint8
	Bool  bool
	IsInt bool
	Int   int64
	Word  uint64
	Text  string
	Raw   []byte
}

// Int64 returns the integer value of an int64 numeric cell.
func (c Cell) Int64() (int64, bool) {
	if c.Kind == KindNumber && c.IsInt {
		return c.Int, true
	}
	return 0, false
}

// AppendJSON appends c's JSON representation to dst.
func (c Cell) AppendJSON(dst []byte) []byte {
	if len(c.Raw) != 0 {
		return append(dst, c.Raw...)
	}
	switch c.Kind {
	case KindNull:
		if c.IsMissing() {
			return dst
		}
		return append(dst, nullBytes...)
	case KindBool:
		if c.Bool {
			return append(dst, trueBytes...)
		}
		return append(dst, falseBytes...)
	case KindNumber:
		if c.IsInt {
			return strconv.AppendInt(dst, c.Int, 10)
		}
		return append(dst, c.Raw...)
	case KindString:
		n, esc, _ := encodedStringBytesCancelable(c.Text, nil)
		start := len(dst)
		dst = append(dst, make([]byte, n)...)
		_ = EncodeJSONStringInto(dst[start:start+n], c.Text, esc, nil)
		return dst
	default:
		return append(dst, c.Raw...)
	}
}

// IsMissing reports whether c encodes an absent path rather than explicit JSON null.
func (c Cell) IsMissing() bool {
	return c.Kind == KindNull && c.Flag&CellMissing != 0
}

// MissingCell returns a Cell representing an absent path.
func MissingCell() Cell { return Cell{Kind: KindNull, Flag: CellMissing} }

// NullCell returns a Cell representing explicit JSON null.
func NullCell() Cell { return Cell{Kind: KindNull, Raw: nullBytes} }

// BoolCell returns a boolean Cell.
func BoolCell(v bool) Cell {
	raw := falseBytes
	if v {
		raw = trueBytes
	}
	return Cell{Kind: KindBool, Bool: v, Raw: raw}
}

// IntCell returns an exact int64 numeric Cell.
func IntCell(v int64) Cell { return Cell{Kind: KindNumber, IsInt: true, Int: v} }

// NumberCell returns a numeric Cell from its validated JSON spelling.
func NumberCell(raw []byte) Cell { return Cell{Kind: KindNumber, Raw: raw} }

// TextCell returns a string Cell from its decoded UTF-8 content.
func TextCell(s string) Cell { return Cell{Kind: KindString, Text: s} }

// RawCell returns a container/raw Cell.
func RawCell(kind Kind, raw []byte) Cell { return Cell{Kind: kind, Raw: raw} }

var (
	nullBytes  = []byte("null")
	trueBytes  = []byte("true")
	falseBytes = []byte("false")
)

// Scalar is one classified JSON value borrowing its backing bytes.
type Scalar struct {
	Kind  Kind
	Bval  bool
	Num   []byte
	IsInt bool
	Ival  int64
	Sval  string
	Raw   []byte
}

// CellFromScalar converts a Scalar back into a Cell.
func CellFromScalar(s Scalar) Cell {
	if s.Kind == KindNull && len(s.Raw) == 0 {
		return MissingCell()
	}
	return Cell{
		Kind:  s.Kind,
		Bool:  s.Bval,
		IsInt: s.IsInt,
		Int:   s.Ival,
		Text:  s.Sval,
		Raw:   s.Raw,
	}
}

// Float64OfNumber returns a numeric scalar's float64 value.
func (s Scalar) Float64OfNumber() (float64, bool) {
	if s.Kind != KindNumber {
		return 0, false
	}
	if s.IsInt {
		return float64(s.Ival), true
	}
	f, err := strconv.ParseFloat(byteview.String(s.Num), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// Direction specifies sort order and NULL placement.
type Direction uint8

const (
	Asc Direction = iota
	Desc
	AscNullsFirst
	DescNullsLast
)

// Descending reports whether non-NULL values sort descending.
func (d Direction) Descending() bool { return d == Desc || d == DescNullsLast }

// NullsFirst reports whether NULL sorts before non-NULL values.
func (d Direction) NullsFirst() bool { return d == Desc || d == AscNullsFirst }

// CompareOrderedNulls orders two values where at least one is NULL.
func CompareOrderedNulls(aNull, bNull bool, d Direction) int {
	switch {
	case aNull == bNull:
		return 0
	case aNull == d.NullsFirst():
		return -1
	}
	return 1
}

// CompareScalar returns the sign of a - b under the exact JSON/SQL total order.
func CompareScalar(a, b Scalar) int {
	if a.Kind != b.Kind {
		return cmp.Compare(a.Kind, b.Kind)
	}
	switch a.Kind {
	case KindNull:
		return 0
	case KindBool:
		if a.Bval == b.Bval {
			return 0
		}
		if !a.Bval {
			return -1
		}
		return 1
	case KindNumber:
		if a.IsInt && b.IsInt {
			return cmp.Compare(a.Ival, b.Ival)
		}
		if a.IsInt && len(a.Num) == 0 {
			var raw [20]byte
			return filterterm.CompareValidatedJSONNumbers(strconv.AppendInt(raw[:0], a.Ival, 10), b.Num)
		}
		if b.IsInt && len(b.Num) == 0 {
			var raw [20]byte
			return -filterterm.CompareValidatedJSONNumbers(strconv.AppendInt(raw[:0], b.Ival, 10), a.Num)
		}
		return filterterm.CompareValidatedJSONNumbers(a.Num, b.Num)
	case KindString:
		return cmp.Compare(a.Sval, b.Sval)
	default:
		return bytes.Compare(a.Raw, b.Raw)
	}
}

// CompareOrderedScalar compares a and b under d (including NULL placement).
func CompareOrderedScalar(a, b Scalar, d Direction) int {
	if a.Kind == KindNull || b.Kind == KindNull {
		return CompareOrderedNulls(a.Kind == KindNull, b.Kind == KindNull, d)
	}
	c := CompareScalar(a, b)
	if d.Descending() {
		return -c
	}
	return c
}

// ExtremeOrder selects MIN/MAX ordering semantics.
type ExtremeOrder uint8

const (
	ExtremeJSON ExtremeOrder = iota
	ExtremeBytes
	ExtremeTimeTZ
	ExtremeInterval
)

// Textual reports whether o compares string representations.
func (o ExtremeOrder) Textual() bool { return o != ExtremeJSON }

// Accepts reports whether MIN/MAX under o folds values of kind k.
func (o ExtremeOrder) Accepts(k Kind) bool {
	if o == ExtremeJSON {
		return k == KindNumber
	}
	return k == KindString
}

type extremeKey struct{ hi, lo int64 }

func (k extremeKey) compare(o extremeKey) int {
	if c := cmp.Compare(k.hi, o.hi); c != 0 {
		return c
	}
	return cmp.Compare(k.lo, o.lo)
}

const extremeMicrosPerDay = 86_400_000_000

func extremeKeyOf(o ExtremeOrder, text string) (extremeKey, bool) {
	switch o {
	case ExtremeInterval:
		iv, err := pginput.ParseInterval(text)
		if err != nil {
			return extremeKey{}, false
		}
		days := int64(iv.Months)*30 + int64(iv.Days)
		q, r := iv.Micros/extremeMicrosPerDay, iv.Micros%extremeMicrosPerDay
		if r < 0 {
			q--
			r += extremeMicrosPerDay
		}
		return extremeKey{hi: days + q, lo: r}, true
	case ExtremeTimeTZ:
		micros, zone, err := pginput.ParseTime(text, true, time.Time{})
		if err != nil {
			return extremeKey{}, false
		}
		// PostgreSQL keeps the zone in seconds west of UTC and orders
		// equal instants by it; zone here is seconds east.
		utc := micros - int64(zone)*1_000_000
		return extremeKey{hi: utc, lo: -int64(zone)}, true
	default:
		return extremeKey{}, false
	}
}

// CompareExtremeText compares two string values under o.
func CompareExtremeText(o ExtremeOrder, a, b string) int {
	if o == ExtremeTimeTZ || o == ExtremeInterval {
		ka, oka := extremeKeyOf(o, a)
		kb, okb := extremeKeyOf(o, b)
		if oka && okb {
			return ka.compare(kb)
		}
	}
	return cmp.Compare(a, b)
}

const (
	joinHashTrue  uint64 = 0x517cc1b727220a95
	joinHashFalse uint64 = 0x9e3779b97f4a7c15
)

var joinPow10Uint64 = [19]uint64{
	1, 10, 100, 1_000, 10_000, 100_000, 1_000_000, 10_000_000, 100_000_000,
	1_000_000_000, 10_000_000_000, 100_000_000_000, 1_000_000_000_000,
	10_000_000_000_000, 100_000_000_000_000, 1_000_000_000_000_000,
	10_000_000_000_000_000, 100_000_000_000_000_000, 1_000_000_000_000_000_000,
}

// HashExactInt64 hashes an exact int64 value.
func HashExactInt64(seed maphash.Seed, v int64) uint64 {
	return maphash.Comparable(seed, v)
}

func int64Spelling(s string) (int64, bool) {
	if len(s) == 0 || len(s) > 20 {
		return 0, false
	}
	neg := s[0] == '-'
	i := 0
	if neg {
		i = 1
		if len(s) == 1 {
			return 0, false
		}
	}
	var u uint64
	limit := uint64(math.MaxInt64)
	if neg {
		limit++
	}
	for ; i < len(s); i++ {
		d := s[i] - '0'
		if d > 9 {
			return 0, false
		}
		if u > (limit-uint64(d))/10 {
			return 0, false
		}
		u = u*10 + uint64(d)
	}
	if neg {
		return -int64(u), true
	}
	return int64(u), true
}

func decimalToExactInt64(d *filterterm.Decimal) (int64, bool) {
	if d.Zero {
		return 0, true
	}
	if d.Weight.Wide {
		return 0, false
	}
	w := d.Weight.Compact
	if w < 0 || w > 18 {
		return 0, false
	}
	var u uint64
	for i := int64(0); i <= w; i++ {
		dig, ok := filterterm.SignificantDigit(d, int(i))
		if !ok {
			u *= joinPow10Uint64[w-i+1]
			break
		}
		u = u*10 + uint64(dig-'0')
	}
	if _, more := filterterm.SignificantDigit(d, int(w+1)); more {
		return 0, false
	}
	if d.Neg {
		if u > uint64(math.MaxInt64)+1 {
			return 0, false
		}
		return -int64(u), true
	}
	if u > math.MaxInt64 {
		return 0, false
	}
	return int64(u), true
}

func hashUint(h *maphash.Hash, v uint64) {
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], v)
	_, _ = h.Write(buf[:])
}

// HashExactNumber hashes a JSON number canonically so equal spellings (1, 1.0, 1e0)
// always produce the same hash.
func HashExactNumber(seed maphash.Seed, num []byte) uint64 {
	if v, ok := int64Spelling(byteview.String(num)); ok {
		return HashExactInt64(seed, v)
	}
	d := filterterm.ParseDecimal(num)
	if v, ok := decimalToExactInt64(&d); ok {
		return HashExactInt64(seed, v)
	}
	var h maphash.Hash
	h.SetSeed(seed)
	_ = h.WriteByte(1)
	if d.Neg {
		_ = h.WriteByte(1)
	} else {
		_ = h.WriteByte(0)
	}
	if !d.Weight.Wide {
		if d.Weight.Compact < 0 {
			_ = h.WriteByte(1)
			hashUint(&h, filterterm.AbsInt64(d.Weight.Compact))
		} else {
			_ = h.WriteByte(0)
			hashUint(&h, uint64(d.Weight.Compact))
		}
	} else {
		if d.Weight.Neg {
			_ = h.WriteByte(3)
		} else {
			_ = h.WriteByte(2)
		}
		wlen := filterterm.WeightLen(&d.Weight)
		hashUint(&h, uint64(wlen))
		for i := range wlen {
			_ = h.WriteByte(filterterm.WeightDigit(&d.Weight, i))
		}
	}
	for i := 0; ; i++ {
		dig, ok := filterterm.SignificantDigit(&d, i)
		if !ok {
			break
		}
		_ = h.WriteByte(dig)
	}
	return h.Sum64()
}

// HashValue computes the canonical equivalence-class hash for a Scalar.
func HashValue(seed maphash.Seed, cell Scalar) uint64 {
	switch cell.Kind {
	case KindBool:
		if cell.Bval {
			return joinHashTrue
		}
		return joinHashFalse
	case KindNumber:
		if cell.IsInt {
			return HashExactInt64(seed, cell.Ival)
		}
		return HashExactNumber(seed, cell.Num)
	case KindString:
		return maphash.String(seed, cell.Sval)
	default:
		return maphash.Bytes(seed, cell.Raw)
	}
}

// InitRowHash initializes a row hash accumulator for the given column count.
func InitRowHash(columns int) uint64 {
	return uint64(0x243f6a8885a308d3) ^ uint64(columns)
}

// MixRowHash folds one column's kind and value hash into hash.
func MixRowHash(hash uint64, column int, kind Kind, valueHash uint64) uint64 {
	valueHash ^= uint64(kind) * 0xbf58476d1ce4e5b9
	hash ^= valueHash + 0x9e3779b97f4a7c15 + uint64(column)
	return bits.RotateLeft64(hash, 27)*0x94d049bb133111eb + 0x52dce729
}

// FinishRowHash applies the final splitmix avalanche.
func FinishRowHash(hash uint64) uint64 {
	hash ^= hash >> 30
	hash *= 0xbf58476d1ce4e5b9
	hash ^= hash >> 27
	hash *= 0x94d049bb133111eb
	return hash ^ (hash >> 31)
}

// SwissTable 16-way control byte matching (pure-Go SWAR).
const (
	swissEmptyByte byte   = 0x80
	swissSWAROnes  uint64 = 0x0101010101010101
	swissSWARHighs uint64 = 0x8080808080808080
)

func matchByteWord(w uint64, target byte) uint16 {
	x := w ^ (uint64(target) * swissSWAROnes)
	m := (x - swissSWAROnes) &^ x & swissSWARHighs
	var out uint16
	for m != 0 {
		bit := bits.TrailingZeros64(m)
		out |= 1 << uint(bit>>3)
		m &= m - 1
	}
	return out
}

// SwissMatchH2 returns a 16-bit mask of control lanes matching h2.
func SwissMatchH2(ctrl *[16]byte, h2 byte) uint16 {
	lo := matchByteWord(binary.LittleEndian.Uint64(ctrl[0:8]), h2)
	hi := matchByteWord(binary.LittleEndian.Uint64(ctrl[8:16]), h2)
	return lo | (hi << 8)
}

// SwissMatchEmpty returns a 16-bit mask of empty control lanes (0x80).
func SwissMatchEmpty(ctrl *[16]byte) uint16 {
	return SwissMatchH2(ctrl, swissEmptyByte)
}

// FillSwissCtrlEmpty fills all control entries with the empty sentinel (0x80).
func FillSwissCtrlEmpty(ctrl [][16]byte) {
	var empty [16]byte
	for i := range empty {
		empty[i] = swissEmptyByte
	}
	for i := range ctrl {
		ctrl[i] = empty
	}
}
