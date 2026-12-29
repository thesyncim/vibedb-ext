package slab

import (
	"bytes"
	"cmp"
	"fmt"
	"strconv"

	"github.com/thesyncim/vibedb-ext/filterterm"
)

// Direction controls ascending/descending ordering for slab comparisons.
type Direction uint8

const (
	// Asc orders smaller values before larger values.
	Asc Direction = iota
	// Desc orders larger values before smaller values.
	Desc
	// AscNullsFirst orders NULLs before non-NULL values ascending.
	AscNullsFirst
	// DescNullsLast orders NULLs after non-NULL values descending.
	DescNullsLast
)

func (d Direction) descending() bool { return d == Desc || d == DescNullsLast }
func (d Direction) nullsFirst() bool { return d == Desc || d == AscNullsFirst }

// ScalarKind identifies the ordered slab scalar domain.
type ScalarKind uint8

const (
	kindNull ScalarKind = iota
	kindBool
	kindNumber
	kindString
	kindContainer
)

const (
	// Exported aliases for callers constructing Scalar values.
	KindNull      = kindNull
	KindBool      = kindBool
	KindNumber    = kindNumber
	KindString    = kindString
	KindContainer = kindContainer

	slabKindMask byte = 0x0f
	slabFlagA    byte = 1 << 4
	slabFlagB    byte = 1 << 5
	slabFlagC    byte = 1 << 6
	slabFlagD    byte = 1 << 7
)

var (
	nullBytes  = []byte("null")
	falseBytes = []byte("false")
	trueBytes  = []byte("true")
)

// Scalar is a compact host-independent scalar value for ordered slab encoding.
type Scalar struct {
	kind  ScalarKind
	isInt bool
	bval  bool
	ival  int64
	num   []byte
	sval  string
	raw   []byte
}

// Kind returns s's ScalarKind.
func (s Scalar) Kind() ScalarKind { return s.kind }

// IntValue returns s's int64 value when it is an exact integer.
func (s Scalar) IntValue() (int64, bool) { return s.ival, s.kind == kindNumber && s.isInt }

// BoolValue returns s's bool value.
func (s Scalar) BoolValue() bool { return s.bval }

// StringValue returns s's decoded string value.
func (s Scalar) StringValue() string { return s.sval }

// Raw returns s's raw JSON spelling bytes.
func (s Scalar) Raw() []byte { return s.raw }

// Num returns s's canonical numeric JSON bytes when set.
func (s Scalar) Num() []byte { return s.num }

// NewNullScalar constructs a NULL scalar.
func NewNullScalar() Scalar { return Scalar{kind: kindNull, raw: nullBytes} }

// NewAbsentNullScalar constructs an absent/missing NULL scalar (nil raw bytes).
func NewAbsentNullScalar() Scalar { return Scalar{kind: kindNull} }

// NewBoolScalar constructs a boolean scalar.
func NewBoolScalar(v bool) Scalar {
	raw := falseBytes
	if v {
		raw = trueBytes
	}
	return Scalar{kind: kindBool, bval: v, raw: raw}
}

// NewIntScalar constructs an exact int64 number scalar.
func NewIntScalar(v int64) Scalar { return Scalar{kind: kindNumber, isInt: true, ival: v} }

// NewIntRawScalar constructs an exact int64 number scalar preserving num and raw bytes.
func NewIntRawScalar(v int64, num, raw []byte) Scalar {
	return Scalar{kind: kindNumber, isInt: true, ival: v, num: num, raw: raw}
}

// NewDecimalScalar constructs a decimal number scalar from its raw JSON spelling.
func NewDecimalScalar(raw []byte) Scalar {
	return Scalar{kind: kindNumber, num: raw, raw: raw}
}

// NewNumberRawScalar constructs a number scalar preserving distinct num and raw bytes.
func NewNumberRawScalar(num, raw []byte) Scalar {
	return Scalar{kind: kindNumber, num: num, raw: raw}
}

// NewStringScalar constructs a string scalar.
func NewStringScalar(s string) Scalar { return Scalar{kind: kindString, sval: s} }

// NewStringRawScalar constructs a string scalar preserving decoded text and raw JSON bytes.
func NewStringRawScalar(s string, raw []byte) Scalar {
	return Scalar{kind: kindString, sval: s, raw: raw}
}

// NewContainerScalar constructs a container (array/object) scalar.
func NewContainerScalar(raw []byte) Scalar { return Scalar{kind: kindContainer, raw: raw} }

// NewContainerRawScalar constructs a container scalar preserving optional decoded string key and raw JSON bytes.
func NewContainerRawScalar(s string, raw []byte) Scalar {
	return Scalar{kind: kindContainer, sval: s, raw: raw}
}

// SpillBudgetError reports that a PageLog scratch allocation exceeded its limit.
type SpillBudgetError struct {
	Bytes int64
	Limit int64
}

func (e *SpillBudgetError) Error() string {
	return fmt.Sprintf("slab: spill budget exceeded (%d > %d bytes)", e.Bytes, e.Limit)
}

// PageSource supplies pages of length-prefixed documents to a PageLog.
type PageSource interface {
	ReadPage(input, limit int, sink *PageSink) (more bool, err error)
}

// PageSink receives documents pushed by a PageSource into a PageLog.
type PageSink struct {
	log *PageLog
}

// Append writes one document into the underlying PageLog.
func (s *PageSink) Append(doc []byte, rows int) error {
	return s.log.Append(doc, rows)
}

func equalBytes(a, b []byte) bool { return bytes.Equal(a, b) }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// CompareOrderedNulls orders two nullable values according to dir.
func CompareOrderedNulls(aNull, bNull bool, dir Direction) int {
	if aNull == bNull {
		return 0
	}
	if dir.nullsFirst() {
		if aNull {
			return -1
		}
		return 1
	}
	if aNull {
		return 1
	}
	return -1
}

// CompareOrderedScalar compares two Scalar values according to dir.
func CompareOrderedScalar(a, b Scalar, dir Direction) int {
	if a.kind == kindNull || b.kind == kindNull {
		return CompareOrderedNulls(a.kind == kindNull, b.kind == kindNull, dir)
	}
	var c int
	if a.kind != b.kind {
		c = cmp.Compare(a.kind, b.kind)
	} else {
		switch a.kind {
		case kindBool:
			c = cmp.Compare(boolInt(a.bval), boolInt(b.bval))
		case kindNumber:
			if a.isInt && b.isInt {
				c = cmp.Compare(a.ival, b.ival)
			} else {
				c = compareDecimalBytes(a, b)
			}
		case kindString:
			c = cmp.Compare(a.sval, b.sval)
		case kindContainer:
			c = bytes.Compare(a.raw, b.raw)
		}
	}
	if dir.descending() {
		return -c
	}
	return c
}

func compareDecimalBytes(a, b Scalar) int {
	var abuf, bbuf [24]byte
	an, bn := a.num, b.num
	if a.isInt && len(an) == 0 {
		an = strconv.AppendInt(abuf[:0], a.ival, 10)
	}
	if b.isInt && len(bn) == 0 {
		bn = strconv.AppendInt(bbuf[:0], b.ival, 10)
	}
	return filterterm.CompareValidatedJSONNumbers(an, bn)
}
