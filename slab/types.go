package slab

import (
	"bytes"
	"cmp"
	"fmt"
	"math/big"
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

// NewNullScalar constructs a NULL scalar.
func NewNullScalar() Scalar { return Scalar{kind: kindNull, raw: nullBytes} }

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

// NewDecimalScalar constructs a decimal number scalar from its raw JSON spelling.
func NewDecimalScalar(raw []byte) Scalar {
	return Scalar{kind: kindNumber, num: raw, raw: raw}
}

// NewStringScalar constructs a string scalar.
func NewStringScalar(s string) Scalar { return Scalar{kind: kindString, sval: s} }

// NewContainerScalar constructs a container (array/object) scalar.
func NewContainerScalar(raw []byte) Scalar { return Scalar{kind: kindContainer, raw: raw} }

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
	ar, br := new(big.Rat), new(big.Rat)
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
		return ar.Cmp(br)
	}
	return bytes.Compare(a.num, b.num)
}
