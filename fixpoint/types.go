package fixpoint

import (
	"bytes"
	"errors"
	"hash/maphash"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"sync/atomic"
)

const (
	noRowLimit        = 1_000_000
	NoByteLimit int64 = 1 << 30
	wordBytes         = bits.UintSize / 8
)

var (
	// ErrCanceled reports cooperative cancellation via CancelFlag.
	ErrCanceled = errors.New("fixpoint: canceled")
	nullBytes   = []byte("null")
	falseBytes  = []byte("false")
	trueBytes   = []byte("true")
)

// CancelFlag supports cooperative lock-free cancellation across fixpoint loops.
type CancelFlag struct {
	canceled atomic.Bool
}

// Cancel marks the flag as canceled.
func (f *CancelFlag) Cancel() {
	if f != nil {
		f.canceled.Store(true)
	}
}

// Canceled reports whether the flag has been canceled.
func (f *CancelFlag) Canceled() bool { return f != nil && f.canceled.Load() }

func (f *CancelFlag) err() error {
	if f != nil && f.canceled.Load() {
		return ErrCanceled
	}
	return nil
}

func (f *CancelFlag) checkpoint(step int) error {
	if f != nil && step&1023 == 0 && f.canceled.Load() {
		return ErrCanceled
	}
	return nil
}

// ValueType identifies the SQL value category of a Cell.
type ValueType uint8

const (
	TypeNull ValueType = iota
	TypeBool
	TypeNumber
	TypeString
	TypeJSON
)

type Kind = ValueType

type cellFlag uint8

const (
	cellInteger cellFlag = 1 << iota
	cellTrue
	cellNumberRaw
	cellMissing
)

// Cell represents one host-independent SQL value inside fixpoint/apply spools.
type Cell struct {
	raw  []byte
	text string
	word uint64
	kind ValueType
	flag cellFlag
}

// ValueKind returns c's ValueType.
func (c Cell) ValueKind() ValueType { return c.kind }

// Text returns c's decoded string value and whether it is a string cell.
func (c Cell) Text() (string, bool) { return c.text, c.kind == TypeString }

// Raw returns c's raw JSON bytes.
func (c Cell) Raw() []byte { return c.raw }

// IsMissing reports whether c represents an absent path distinct from SQL NULL.
func (c Cell) IsMissing() bool { return c.flag&cellMissing != 0 }

// AppendJSON appends c's JSON encoding to dst.
func (c Cell) AppendJSON(dst []byte) []byte {
	if len(c.raw) > 0 {
		return append(dst, c.raw...)
	}
	switch c.kind {
	case TypeBool:
		if c.flag&cellTrue != 0 {
			return append(dst, trueBytes...)
		}
		return append(dst, falseBytes...)
	case TypeNumber:
		if c.flag&cellInteger != 0 {
			return strconv.AppendInt(dst, int64(c.word), 10)
		}
		return append(dst, nullBytes...)
	case TypeString:
		need, _, _ := relationEncodedStringBytesCancelable(c.text, nil)
		start := len(dst)
		dst = growByteSlice(dst, start+need)
		n, _, _ := encodeJSONStringEscaped(dst[start:start+need], c.text, nil)
		return dst[:start+n]
	default:
		return append(dst, nullBytes...)
	}
}

// NullCell returns a SQL NULL cell.
// NullCell returns an explicit SQL NULL cell.
func NullCell() Cell { return Cell{kind: TypeNull, raw: nullBytes} }

func nullCell() Cell { return NullCell() }

// MissingCell returns a missing/absent SQL NULL cell distinct from explicit null.
func MissingCell() Cell { return Cell{kind: TypeNull, flag: cellMissing, raw: nullBytes} }

// BoolCell returns a SQL boolean cell.
func BoolCell(v bool) Cell {
	if v {
		return Cell{kind: TypeBool, flag: cellTrue, raw: trueBytes}
	}
	return Cell{kind: TypeBool, raw: falseBytes}
}

// IntCell returns an exact int64 numeric cell.
func IntCell(v int64) Cell {
	return Cell{kind: TypeNumber, word: uint64(v), flag: cellInteger}
}

// NumberCell returns a numeric cell preserving its exact JSON spelling bytes.
func NumberCell(raw []byte) Cell {
	return Cell{kind: TypeNumber, flag: cellNumberRaw, raw: raw}
}

// NumberIntCell returns an exact int64 numeric cell preserving raw JSON bytes.
func NumberIntCell(v int64, raw []byte) Cell {
	flag := cellInteger
	if len(raw) > 0 {
		flag |= cellNumberRaw
	}
	return Cell{kind: TypeNumber, word: uint64(v), flag: flag, raw: raw}
}

// StringCell returns a string cell.
func StringCell(text string) Cell {
	return Cell{kind: TypeString, text: text}
}

// StringRawCell returns a string cell preserving both decoded text and raw JSON bytes.
func StringRawCell(text string, raw []byte) Cell {
	return Cell{kind: TypeString, text: text, raw: raw}
}

// JSONCell returns a raw JSON cell.
func JSONCell(raw []byte) Cell {
	return Cell{kind: TypeJSON, raw: raw}
}

type scalarKind uint8

const (
	kindNull scalarKind = iota
	kindBool
	kindNumber
	kindString
	kindContainer
)

type scalar struct {
	kind  scalarKind
	isInt bool
	bval  bool
	ival  int64
	num   []byte
	sval  string
	raw   []byte
}

func scalarFromCell(c Cell) scalar {
	switch c.kind {
	case TypeBool:
		return scalar{kind: kindBool, bval: c.flag&cellTrue != 0, raw: c.raw}
	case TypeNumber:
		if c.flag&cellInteger != 0 {
			return scalar{kind: kindNumber, isInt: true, ival: int64(c.word), num: c.raw, raw: c.raw}
		}
		return scalar{kind: kindNumber, num: c.raw, raw: c.raw}
	case TypeString:
		return scalar{kind: kindString, sval: c.text, raw: c.raw}
	case TypeJSON:
		return scalar{kind: kindContainer, raw: c.raw}
	default:
		return scalar{kind: kindNull, raw: c.raw}
	}
}

func compareScalar(a, b scalar) int {
	if a.kind != b.kind {
		if a.kind < b.kind {
			return -1
		}
		return 1
	}
	switch a.kind {
	case kindNull:
		return 0
	case kindBool:
		if a.bval == b.bval {
			return 0
		}
		if !a.bval {
			return -1
		}
		return 1
	case kindNumber:
		if a.isInt && b.isInt {
			switch {
			case a.ival < b.ival:
				return -1
			case a.ival > b.ival:
				return 1
			default:
				return 0
			}
		}
		var ar, br big.Rat
		var okA, okB bool
		if a.isInt {
			ar.SetInt64(a.ival)
			okA = true
		} else {
			_, okA = ar.SetString(string(a.num))
		}
		if b.isInt {
			br.SetInt64(b.ival)
			okB = true
		} else {
			_, okB = br.SetString(string(b.num))
		}
		if okA && okB {
			return ar.Cmp(&br)
		}
		return bytes.Compare(a.num, b.num)
	case kindString:
		switch {
		case a.sval < b.sval:
			return -1
		case a.sval > b.sval:
			return 1
		default:
			return 0
		}
	default:
		return bytes.Compare(a.raw, b.raw)
	}
}

func hashJoinValue(seed maphash.Seed, s scalar) uint64 {
	switch s.kind {
	case kindBool:
		if s.bval {
			return 1
		}
		return 2
	case kindNumber:
		if s.isInt {
			return hashInt64WithSeed(seed, s.ival)
		}
		var r big.Rat
		if _, ok := r.SetString(string(s.num)); ok {
			if r.IsInt() && r.Num().IsInt64() {
				return hashInt64WithSeed(seed, r.Num().Int64())
			}
			return maphash.String(seed, r.RatString())
		}
		return maphash.Bytes(seed, s.num)
	case kindString:
		return maphash.String(seed, s.sval)
	default:
		return maphash.Bytes(seed, s.raw)
	}
}

func hashInt64WithSeed(seed maphash.Seed, v int64) uint64 {
	var h maphash.Hash
	h.SetSeed(seed)
	u := uint64(v)
	var buf [8]byte
	buf[0], buf[1], buf[2], buf[3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
	buf[4], buf[5], buf[6], buf[7] = byte(u>>32), byte(u>>40), byte(u>>48), byte(u>>56)
	_, _ = h.Write(buf[:])
	return h.Sum64()
}

func checkedSizeAdd(a, b int) (int, bool) {
	if a < 0 || b < 0 || a > math.MaxInt-b {
		return 0, false
	}
	return a + b, true
}

func saturatedBytes(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func saturatedProduct(a, b int64) int64 {
	if a <= 0 || b <= 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

func growByteSlice(s []byte, need int) []byte {
	if cap(s) >= need {
		return s[:need]
	}
	n := max(cap(s)*2, need, 64)
	out := make([]byte, need, n)
	copy(out, s)
	return out
}

func relationJSONStringEscapedCancelable(raw []byte, cancel *CancelFlag) (bool, error) {
	for i := 0; i < len(raw); i++ {
		if err := cancel.checkpoint(i); err != nil {
			return false, err
		}
		if raw[i] == '\\' {
			return true, nil
		}
	}
	return false, nil
}

func relationEncodedStringBytesCancelable(s string, cancel *CancelFlag) (int, bool, error) {
	n := 2
	escaped := false
	for i := 0; i < len(s); i++ {
		if err := cancel.checkpoint(i); err != nil {
			return 0, false, err
		}
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			n++
			continue
		}
		escaped = true
		switch c {
		case '"', '\\', '\n', '\r', '\t':
			n += 2
		default:
			n += 6
		}
	}
	return n, escaped, nil
}

func encodeJSONStringEscaped(dst []byte, s string, cancel *CancelFlag) (int, bool, error) {
	const hex = "0123456789abcdef"
	n := 0
	escaped := false
	dst[n] = '"'
	n++
	for i := 0; i < len(s); i++ {
		if err := cancel.checkpoint(i); err != nil {
			return 0, false, err
		}
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			dst[n] = c
			n++
			continue
		}
		escaped = true
		switch c {
		case '"':
			dst[n], dst[n+1] = '\\', '"'
			n += 2
		case '\\':
			dst[n], dst[n+1] = '\\', '\\'
			n += 2
		case '\n':
			dst[n], dst[n+1] = '\\', 'n'
			n += 2
		case '\r':
			dst[n], dst[n+1] = '\\', 'r'
			n += 2
		case '\t':
			dst[n], dst[n+1] = '\\', 't'
			n += 2
		default:
			dst[n], dst[n+1], dst[n+2], dst[n+3], dst[n+4], dst[n+5] = '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf]
			n += 6
		}
	}
	dst[n] = '"'
	n++
	return n, escaped, nil
}

func addSpoolCellPayload(payload *int64, cell Cell, cancel *CancelFlag, overflowErr error) error {
	if err := cancel.err(); err != nil {
		return err
	}
	if cell.kind == TypeNull && cell.flag&cellMissing != 0 {
		return nil
	}
	var n int64
	if cell.raw != nil {
		n = int64(len(cell.raw))
		if cell.kind == TypeString {
			escaped, err := relationJSONStringEscapedCancelable(cell.raw, cancel)
			if err != nil {
				return err
			}
			if escaped {
				n = saturatedBytes(n, int64(len(cell.text)))
			}
		}
	} else {
		switch cell.kind {
		case TypeNumber:
			var buf [24]byte
			n = int64(len(cell.AppendJSON(buf[:0])))
		case TypeString:
			enc, escaped, err := relationEncodedStringBytesCancelable(cell.text, cancel)
			if err != nil {
				return err
			}
			n = int64(enc)
			if escaped {
				n = saturatedBytes(n, int64(len(cell.text)))
			}
		}
	}
	next := saturatedBytes(*payload, n)
	if next == math.MaxInt64 {
		return overflowErr
	}
	*payload = next
	return nil
}

func parseInt64Text(b []byte) (int64, bool) {
	v, err := strconv.ParseInt(string(b), 10, 64)
	return v, err == nil
}
