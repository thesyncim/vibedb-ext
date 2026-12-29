package spool

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"sync/atomic"
)

// ErrCanceled reports cooperative cancellation via CancelFlag.
var ErrCanceled = errors.New("spool: canceled")

// CancelFlag supports cooperative lock-free cancellation across spool operations.
type CancelFlag struct {
	canceled atomic.Bool
}

// Cancel marks the flag as canceled.
func (f *CancelFlag) Cancel() {
	if f != nil {
		f.canceled.Store(true)
	}
}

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

// IntermediateBudgetError reports exhaustion of the intermediate materialization budget.
type IntermediateBudgetError struct {
	Resource string
	Bytes    int64
	Limit    int64
}

func (e *IntermediateBudgetError) Error() string {
	return fmt.Sprintf("spool: %s budget exceeded (%d > %d bytes)", e.Resource, e.Bytes, e.Limit)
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

type cellFlag uint8

const (
	cellInteger cellFlag = 1 << iota
	cellTrue
	cellNumberRaw
	cellMissing
)

// Cell represents one host-independent SQL value inside a RelationSpool.
type Cell struct {
	raw  []byte
	text string
	word uint64
	kind ValueType
	flag cellFlag
}

func (c Cell) Kind() ValueType      { return c.kind }
func (c Cell) Text() (string, bool) { return c.text, c.kind == TypeString }
func (c Cell) Raw() []byte          { return c.raw }
func (c Cell) Bool() (bool, bool)   { return c.flag&cellTrue != 0, c.kind == TypeBool }
func (c Cell) Int64() (int64, bool) {
	return int64(c.word), c.kind == TypeNumber && c.flag&cellInteger != 0
}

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
		return encodeJSONString(dst, c.text)
	default:
		return append(dst, nullBytes...)
	}
}

const joinSpoolCellBytes int64 = 32

func encodeJSONString(dst []byte, s string) []byte {
	need, _, _ := relationEncodedStringBytesCancelable(s, nil)
	start := len(dst)
	if cap(dst) < start+need {
		next := make([]byte, start+need)
		copy(next, dst)
		dst = next
	} else {
		dst = dst[:start+need]
	}
	n, _, _ := encodeJSONStringEscaped(dst[start:start+need], s, nil)
	return dst[:start+n]
}

var (
	nullBytes  = []byte("null")
	falseBytes = []byte("false")
	trueBytes  = []byte("true")
)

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

func cellFromScalar(s scalar) Cell {
	switch s.kind {
	case kindBool:
		var f cellFlag
		raw := falseBytes
		if s.bval {
			f = cellTrue
			raw = trueBytes
		}
		return Cell{kind: TypeBool, flag: f, raw: raw}
	case kindNumber:
		if s.isInt {
			return Cell{kind: TypeNumber, flag: cellInteger, word: uint64(s.ival), raw: s.raw}
		}
		return Cell{kind: TypeNumber, flag: cellNumberRaw, raw: s.num}
	case kindString:
		return Cell{kind: TypeString, text: s.sval, raw: s.raw}
	case kindContainer:
		return Cell{kind: TypeJSON, raw: s.raw}
	default:
		return Cell{kind: TypeNull, raw: s.raw}
	}
}

// CompareJSONNumbers is the pluggable exact JSON number comparator seam
// (defaulting to big.Rat decimal comparison; hosts may install a zero-alloc
// comparator such as filterterm.CompareValidatedJSONNumbers).
var CompareJSONNumbers = defaultCompareJSONNumbers

func defaultCompareJSONNumbers(a, b []byte) int {
	var ar, br big.Rat
	_, okA := ar.SetString(string(a))
	_, okB := br.SetString(string(b))
	if okA && okB {
		return ar.Cmp(&br)
	}
	return bytes.Compare(a, b)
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
		var ab, bb [24]byte
		lb, rb := a.num, b.num
		if a.isInt {
			lb = strconv.AppendInt(ab[:0], a.ival, 10)
		}
		if b.isInt {
			rb = strconv.AppendInt(bb[:0], b.ival, 10)
		}
		return CompareJSONNumbers(lb, rb)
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

// Cursor yields rows of Cells into a RelationSpool.
type Cursor interface {
	NextWithCancel(cancel *CancelFlag) (bool, error)
	Cell(col int) Cell
	RowHint() (rows int, dataBytes int64)
}

type joinedPairs struct {
	from []int
}

type intermediateBudget struct {
	used  int64
	limit int64
}

func (b *intermediateBudget) reserve(resource string, charge *int64, n int64) error {
	if b == nil {
		return nil
	}
	next := saturatedBytes(b.used, n)
	if b.limit >= 0 && next > b.limit {
		return &IntermediateBudgetError{Resource: resource, Bytes: next, Limit: b.limit}
	}
	b.used = next
	if charge != nil {
		*charge = saturatedBytes(*charge, n)
	}
	return nil
}

func (b *intermediateBudget) remaining() int64 {
	if b == nil || b.limit < 0 {
		return math.MaxInt64
	}
	if b.used >= b.limit {
		return 0
	}
	return b.limit - b.used
}

func (b *intermediateBudget) release(n int64) {
	if b == nil || n <= 0 {
		return
	}
	if n >= b.used {
		b.used = 0
		return
	}
	b.used -= n
}

type statementFrame struct {
	intermediate intermediateBudget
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

func encodedCellJSONBytes(c Cell) int {
	if len(c.raw) > 0 {
		return len(c.raw)
	}
	switch c.kind {
	case TypeBool:
		if c.flag&cellTrue != 0 {
			return 4
		}
		return 5
	case TypeNumber:
		if c.flag&cellInteger != 0 {
			var buf [24]byte
			return len(strconv.AppendInt(buf[:0], int64(c.word), 10))
		}
		return 4
	case TypeString:
		n, _, _ := relationEncodedStringBytesCancelable(c.text, nil)
		return n
	default:
		return 4
	}
}

func copyBytes(src []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	out := make([]byte, len(src))
	copy(out, src)
	return out
}
