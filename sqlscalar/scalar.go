package sqlscalar

import (
	"bytes"
	"strconv"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/document"
	"github.com/thesyncim/vibejson/x/byteview"
)

// The Scalar value model and the total order the executor compares, groups,
// and sorts by. Every WHERE comparison, GROUP BY key, and ORDER BY key funnels
// through one classification (classifyRaw / classifyLiteral) and one total
// order (compareScalar), so the three operations can never disagree about
// which values are equal — a property the exhaustive differential leans on
// when it checks that GROUP BY's partition matches the reference's.
//
// Numbers are compared by exact decimal value, never by rounding through
// float64: 1, 1.0, and 1e0 are one value, and two integers that differ past
// float64's 53-bit mantissa (9007199254740992 and 9007199254740993) are two.
// This mirrors the exact-decimal contract the core's containment kernel
// (number_equal.go) applies to `@>`; that kernel is package-private, so the
// query package reproduces the minimum decomposition it needs to *order* as
// well as compare, and the differential cross-checks it against math/big.

// ScalarKind is a value's place in the query's total order over JSON values.
// The constant order is the cross-type order used when a comparison, group, or
// sort mixes kinds: null sorts first, then bools, numbers, strings, and
// finally containers.
type ScalarKind uint8

const (
	// KindNull is JSON null or an absent path. The two are one Value: "the
	// value at an absent path is null" is the query's defining rule.
	KindNull ScalarKind = iota
	KindBool
	KindNumber
	KindString
	// KindContainer is a JSON array or object. Containers are not compared by
	// structure here; they sort and group by exact source bytes, a defined —
	// if not semantic — total order sufficient for a basic surface.
	KindContainer
)

// A Scalar is one classified JSON Value: a WHERE sqlast.Operand, or the value a path
// resolves to in one document. It borrows the bytes it was built from (the
// document arena for a cell, the compiled sqlast.Operand for a sqlast.Operand) and stays
// valid for the extraction pass that produced it.
type Scalar struct {
	Kind ScalarKind
	BVal bool // KindBool

	// Num holds a number's exact source spelling; IsInt/IVal cache the plain
	// integer fast path so the common comparison never decomposes digits.
	Num   []byte
	IsInt bool
	IVal  int64

	SVal string // KindString: decoded content (escapes resolved)
	Raw  []byte // original JSON bytes, for projection passthrough and containers
}

// classifyRawInto classifies one extracted cell using caller-owned scratch.
func classifyRawInto(r vibejson.RawValue, scratch *[]byte) Scalar {
	b := r.Bytes()
	if len(b) == 0 {
		return Scalar{Kind: KindNull}
	}
	switch r.Kind() {
	case document.Null:
		return Scalar{Kind: KindNull, Raw: b}
	case document.Bool:
		v, _ := r.Bool()
		return Scalar{Kind: KindBool, BVal: v, Raw: b}
	case document.Number:
		s := Scalar{Kind: KindNumber, Num: b, Raw: b}
		if i, ok := r.Int64(); ok {
			s.IsInt, s.IVal = true, i
		}
		return s
	case document.String:
		if scratch == nil && len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
			return Scalar{Kind: KindString, SVal: byteview.String(b[1 : len(b)-1]), Raw: b}
		}
		if content, clean := r.StringBytes(); clean {
			return Scalar{Kind: KindString, SVal: byteview.String(content), Raw: b}
		}
		mark := len(*scratch)
		decoded, ok, err := r.AppendText(*scratch)
		if ok && err == nil {
			*scratch = decoded
			return Scalar{Kind: KindString, SVal: byteview.String(decoded[mark:]), Raw: b}
		}
		// Stored documents are validated, so this is defensive only. Preserve
		// a total classification without retaining a transient error.
		return Scalar{Kind: KindString, SVal: byteview.String(b), Raw: b}
	default:
		return Scalar{Kind: KindContainer, Raw: b}
	}
}

// compareScalar returns the sign of a - b under the query's total order over
// JSON values: null < bool < number < string < container across kinds, and
// within a kind by value — bools false < true, numbers by exact decimal value,
// strings by decoded byte content, containers by exact source bytes. It is a
// genuine total order (reflexive, antisymmetric, transitive), which is what
// lets GROUP BY key by "compareScalar == 0" and ORDER BY sort stably.
func compareScalar(a, b Scalar) int {
	if a.Kind != b.Kind {
		if a.Kind < b.Kind {
			return -1
		}
		return 1
	}
	switch a.Kind {
	case KindNull:
		return 0
	case KindBool:
		switch {
		case a.BVal == b.BVal:
			return 0
		case !a.BVal:
			return -1
		default:
			return 1
		}
	case KindNumber:
		if a.IsInt && b.IsInt {
			switch {
			case a.IVal < b.IVal:
				return -1
			case a.IVal > b.IVal:
				return 1
			default:
				return 0
			}
		}
		// Native compact integer streams deliberately omit a JSON spelling.
		// Keep the common int/int path above, but compare a missing spelling to
		// an exact decimal without forcing every native value through a format
		// and parse round trip. The bounded stack spelling is used only for the
		// mixed representation case; ordinary classified integers retain their
		// existing decimal-byte path.
		if a.IsInt && len(a.Num) == 0 {
			var raw [20]byte
			return filterterm.CompareValidatedJSONNumbers(strconv.AppendInt(raw[:0], a.IVal, 10), b.Num)
		}
		if b.IsInt && len(b.Num) == 0 {
			var raw [20]byte
			return -filterterm.CompareValidatedJSONNumbers(strconv.AppendInt(raw[:0], b.IVal, 10), a.Num)
		}
		return filterterm.CompareValidatedJSONNumbers(a.Num, b.Num)
	case KindString:
		switch {
		case a.SVal < b.SVal:
			return -1
		case a.SVal > b.SVal:
			return 1
		default:
			return 0
		}
	default:
		return bytes.Compare(a.Raw, b.Raw)
	}
}

// float64OfNumber returns a number cell's float64 value for aggregation, and
// false for a non-number Scalar or a magnitude float64 cannot represent.
func (s Scalar) float64OfNumber() (float64, bool) {
	if s.Kind != KindNumber {
		return 0, false
	}
	if s.IsInt {
		return float64(s.IVal), true
	}
	f, err := strconv.ParseFloat(byteview.String(s.Num), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}
