package sqlscalar

import (
	"bytes"
	"cmp"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/thesyncim/vibedb-ext/filterterm"
	"github.com/thesyncim/vibedb-ext/qcell"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibejson/x/byteview"
)

// SemanticOrder selects PostgreSQL-exact semantic ordering for SQL types whose
// stored spellings do not order as their values do:
//   - INTERVAL: PG interval_cmp_internal (1 month = 30 days, 1 day = 24 hours)
//   - JSONB:    PG compareJsonbContainers (type rank, lengths, sorted keys)
//   - TIMETZ:   PG timetz_cmp_internal (UTC instant, then PG zone offset)
//
// SemanticDefault is zero so existing integer/text/float/bool fast paths keep
// zero extra allocations and zero extra work.
type SemanticOrder uint8

const (
	SemanticDefault SemanticOrder = iota
	SemanticInterval
	SemanticJSONB
	SemanticTimeTZ
)

func semanticOrderOf(t sqlast.SQLType) SemanticOrder {
	switch t {
	case sqlast.SQLTypeInterval:
		return SemanticInterval
	case sqlast.SQLTypeJSONB:
		return SemanticJSONB
	case sqlast.SQLTypeTimeTZ:
		return SemanticTimeTZ
	default:
		return SemanticDefault
	}
}

func mergeSemanticOrder(a, b SemanticOrder) SemanticOrder {
	if a != SemanticDefault {
		return a
	}
	return b
}

// compareSemantic compares two non-null scalars under o. For SemanticDefault it
// delegates directly to compareScalar with no overhead.
func compareSemantic(o SemanticOrder, a, b Scalar) int {
	switch o {
	case SemanticDefault:
		return compareScalar(a, b)
	case SemanticInterval:
		return compareIntervalScalars(a, b)
	case SemanticTimeTZ:
		return compareTimeTZScalars(a, b)
	case SemanticJSONB:
		return compareJSONBScalars(a, b)
	default:
		return compareScalar(a, b)
	}
}

// compareSemanticSQL compares two non-null scalars under o, falling back to
// compareScalarSQL for SemanticDefault (preserving SQL array ordering).
func compareSemanticSQL(o SemanticOrder, a, b Scalar) int {
	if o == SemanticDefault {
		return compareScalarSQL(a, b)
	}
	return compareSemantic(o, a, b)
}

func evalCmpSemantic(o SemanticOrder, cell Scalar, op Op, lit Scalar) bool {
	if cell.Kind == KindNull {
		return false
	}
	return acceptSign(compareSemantic(o, cell, lit), op)
}

func compareIntervalScalars(a, b Scalar) int {
	sa, okA := semanticText(a)
	sb, okB := semanticText(b)
	if okA && okB {
		return qcell.CompareExtremeText(qcell.ExtremeInterval, sa, sb)
	}
	return compareScalar(a, b)
}

func compareTimeTZScalars(a, b Scalar) int {
	sa, okA := semanticText(a)
	sb, okB := semanticText(b)
	if okA && okB {
		return qcell.CompareExtremeText(qcell.ExtremeTimeTZ, sa, sb)
	}
	return compareScalar(a, b)
}

func semanticText(s Scalar) (string, bool) {
	if s.Kind == KindString {
		return s.SVal, true
	}
	if len(s.Raw) > 0 {
		return byteview.String(s.Raw), true
	}
	return "", false
}

var (
	jsonTrueBytes  = []byte("true")
	jsonFalseBytes = []byte("false")
)

// jsonbScalarBytes extracts JSON text from a Scalar participating in a JSONB
// comparison. Column reads and jsonb_extract_path carry raw JSON bytes; SQL
// unknown literals and text-bound parameters carry JSON text in sval.
func jsonbScalarBytes(s Scalar, numBuf *[20]byte) ([]byte, bool) {
	if len(s.Raw) > 0 {
		return trimJSONWS(s.Raw), true
	}
	switch s.Kind {
	case KindString:
		return trimJSONWS(byteview.Bytes(s.SVal)), true
	case KindNumber:
		if len(s.Num) > 0 {
			return s.Num, true
		}
		return strconv.AppendInt(numBuf[:0], s.IVal, 10), true
	case KindBool:
		if s.BVal {
			return jsonTrueBytes, true
		}
		return jsonFalseBytes, true
	default:
		return nil, false
	}
}

func compareJSONBScalars(a, b Scalar) int {
	var bufA, bufB [20]byte
	ba, okA := jsonbScalarBytes(a, &bufA)
	bb, okB := jsonbScalarBytes(b, &bufB)
	if okA && okB {
		return compareJSONBBytes(ba, bb)
	}
	return compareScalar(a, b)
}

// compareJSONBBytes compares two JSON texts using PostgreSQL 18's
// compareJsonbContainers order:
//   - Top-level empty array [] sorts before all scalars and non-empty arrays.
//   - Type rank: null(0) < string(1) < number(2) < bool(3) < array(4) < object(5).
//   - Objects: pair count first, then members sorted by (len(key), key bytes)
//     (last-wins for duplicates), compared by key bytes then value.
//   - Arrays: element count first, then element-by-element.
//   - Numbers: exact decimal comparison; bools: false < true; strings: decoded bytes.
func compareJSONBBytes(a, b []byte) int {
	return compareJSONBValue(trimJSONWS(a), trimJSONWS(b), true)
}

func isEmptyJSONArray(v []byte) bool {
	if len(v) < 2 || v[0] != '[' {
		return false
	}
	pos := skipJSONWS(v, 1)
	return pos < len(v) && v[pos] == ']'
}

func jsonbRank(v []byte) uint8 {
	if len(v) == 0 {
		return 0
	}
	switch v[0] {
	case 'n':
		return 0 // null
	case '"':
		return 1 // string
	case 'f', 't':
		return 3 // bool
	case '[':
		return 4 // array
	case '{':
		return 5 // object
	default:
		return 2 // number
	}
}

func compareJSONBValue(a, b []byte, topLevel bool) int {
	if bytes.Equal(a, b) {
		return 0
	}
	if len(a) == 0 || len(b) == 0 {
		return bytes.Compare(a, b)
	}
	if topLevel {
		ea, eb := isEmptyJSONArray(a), isEmptyJSONArray(b)
		if ea && eb {
			return 0
		}
		if ea {
			// In PostgreSQL, top-level [] is an empty non-scalar array while
			// scalars are 1-element rawScalar arrays, so [] < null..true < [x] < {}.
			return -1
		}
		if eb {
			return 1
		}
	}
	ra, rb := jsonbRank(a), jsonbRank(b)
	if ra != rb {
		return cmp.Compare(ra, rb)
	}
	switch ra {
	case 0: // null
		return 0
	case 1: // string
		return cmp.Compare(decodeJSONStringToken(a), decodeJSONStringToken(b))
	case 2: // number
		return filterterm.CompareValidatedJSONNumbers(a, b)
	case 3: // bool
		ab, bb := a[0] == 't', b[0] == 't'
		if ab == bb {
			return 0
		}
		if !ab {
			return -1
		}
		return 1
	case 4: // array
		if c, ok := compareJSONBArray(a, b); ok {
			return c
		}
	case 5: // object
		if c, ok := compareJSONBObject(a, b); ok {
			return c
		}
	}
	return bytes.Compare(a, b)
}

func collectJSONArrayElems(raw []byte, dst [][]byte) ([][]byte, bool) {
	pos := skipJSONWS(raw, 1)
	if pos >= len(raw) {
		return nil, false
	}
	if raw[pos] == ']' {
		return dst[:0], true
	}
	elems := dst
	for {
		val, after, ok := scanJSONValue(raw, pos)
		if !ok {
			return nil, false
		}
		elems = append(elems, val)
		pos = skipJSONComma(raw, after, ']')
		if pos < 0 {
			return nil, false
		}
		if raw[pos] == ']' {
			return elems, true
		}
	}
}

func compareJSONBArray(a, b []byte) (int, bool) {
	var stackA, stackB [16][]byte
	ea, okA := collectJSONArrayElems(a, stackA[:0])
	eb, okB := collectJSONArrayElems(b, stackB[:0])
	if !okA || !okB {
		return 0, false
	}
	if len(ea) != len(eb) {
		return cmp.Compare(len(ea), len(eb)), true
	}
	for i := range ea {
		if c := compareJSONBValue(ea[i], eb[i], false); c != 0 {
			return c, true
		}
	}
	return 0, true
}

// collectJSONBObjectMembers parses object entries, collapses duplicate keys
// keeping the last value, and returns them sorted by PostgreSQL's JSONB
// storage order: (len(key), key bytes).
func collectJSONBObjectMembers(raw []byte, dst []jsonMemberSpan) ([]jsonMemberSpan, bool) {
	pos := skipJSONWS(raw, 1)
	if pos >= len(raw) {
		return nil, false
	}
	if raw[pos] == '}' {
		return dst[:0], true
	}
	members := dst
	for {
		keyRaw, afterKey, ok := scanJSONString(raw, pos)
		if !ok {
			return nil, false
		}
		pos = skipJSONWS(raw, afterKey)
		if pos >= len(raw) || raw[pos] != ':' {
			return nil, false
		}
		pos = skipJSONWS(raw, pos+1)
		valRaw, afterVal, ok := scanJSONValue(raw, pos)
		if !ok {
			return nil, false
		}
		members = append(members, jsonMemberSpan{
			key: keyRaw, val: valRaw, keyBuf: decodeJSONStringToken(keyRaw),
		})
		pos = skipJSONComma(raw, afterVal, '}')
		if pos < 0 {
			return nil, false
		}
		if raw[pos] == '}' {
			break
		}
	}
	if len(members) <= 1 {
		return members, true
	}
	// Stable sort by (len(key), key bytes) and collapse duplicate keys last-wins.
	slices.SortStableFunc(members, func(x, y jsonMemberSpan) int {
		if c := cmp.Compare(len(x.keyBuf), len(y.keyBuf)); c != 0 {
			return c
		}
		return cmp.Compare(x.keyBuf, y.keyBuf)
	})
	out := 0
	for i := range members {
		if out > 0 && members[out-1].keyBuf == members[i].keyBuf {
			members[out-1] = members[i]
		} else {
			members[out] = members[i]
			out++
		}
	}
	return members[:out], true
}

func compareJSONBObject(a, b []byte) (int, bool) {
	var stackA, stackB [16]jsonMemberSpan
	ma, okA := collectJSONBObjectMembers(a, stackA[:0])
	mb, okB := collectJSONBObjectMembers(b, stackB[:0])
	if !okA || !okB {
		return 0, false
	}
	if len(ma) != len(mb) {
		return cmp.Compare(len(ma), len(mb)), true
	}
	for i := range ma {
		// PG compares stored key-order pairs using (len(key), key bytes) C-collation order.
		if c := cmp.Compare(len(ma[i].keyBuf), len(mb[i].keyBuf)); c != 0 {
			return c, true
		}
		if c := cmp.Compare(ma[i].keyBuf, mb[i].keyBuf); c != 0 {
			return c, true
		}
		if c := compareJSONBValue(ma[i].val, mb[i].val, false); c != 0 {
			return c, true
		}
	}
	return 0, true
}

const (
	gkSemInterval = 0x05
	gkSemTimeTZ   = 0x06
	gkSemJSONB    = 0x07
)

// appendCanonicalJSONBPG produces canonical JSON bytes for hashing and GROUP BY
// matching compareJSONBBytes equality exactly.
func appendCanonicalJSONBPG(dst, raw []byte) ([]byte, bool) {
	v := trimJSONWS(raw)
	if len(v) == 0 {
		return dst, false
	}
	switch v[0] {
	case 'n':
		if len(v) >= 4 && string(v[:4]) == "null" {
			return append(dst, "null"...), true
		}
		return dst, false
	case 't':
		if len(v) >= 4 && string(v[:4]) == "true" {
			return append(dst, "true"...), true
		}
		return dst, false
	case 'f':
		if len(v) >= 5 && string(v[:5]) == "false" {
			return append(dst, "false"...), true
		}
		return dst, false
	case '"':
		return appendCanonicalJSONString(dst, decodeJSONStringToken(v)), true
	case '[':
		var stack [16][]byte
		elems, ok := collectJSONArrayElems(v, stack[:0])
		if !ok {
			return dst, false
		}
		dst = append(dst, '[')
		for i, elem := range elems {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst, ok = appendCanonicalJSONBPG(dst, elem)
			if !ok {
				return dst, false
			}
		}
		return append(dst, ']'), true
	case '{':
		var stack [16]jsonMemberSpan
		members, ok := collectJSONBObjectMembers(v, stack[:0])
		if !ok {
			return dst, false
		}
		dst = append(dst, '{')
		for i, m := range members {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendCanonicalJSONString(dst, m.keyBuf)
			dst = append(dst, ':')
			dst, ok = appendCanonicalJSONBPG(dst, m.val)
			if !ok {
				return dst, false
			}
		}
		return append(dst, '}'), true
	default:
		return appendJSONBNumber(dst, v), true
	}
}

func appendCanonicalJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x20 {
			switch b {
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\r':
				dst = append(dst, '\\', 'r')
			case '\t':
				dst = append(dst, '\\', 't')
			default:
				dst = append(dst, '\\', 'u', '0', '0', hex[b>>4], hex[b&0x0f])
			}
			i++
		} else if b == '"' || b == '\\' {
			dst = append(dst, '\\', b)
			i++
		} else if b < utf8.RuneSelf {
			dst = append(dst, b)
			i++
		} else {
			_, size := utf8.DecodeRuneInString(s[i:])
			dst = append(dst, s[i:i+size]...)
			i += size
		}
	}
	return append(dst, '"')
}
