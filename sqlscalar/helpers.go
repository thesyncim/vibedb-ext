package sqlscalar

import (
	"fmt"
	"math"
	"time"
	"unicode"
	"unicode/utf8"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/qcell"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibeexpr/sqldecimal"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/document"
	"github.com/thesyncim/vibejson/x/byteview"
)

var (
	nullBytes  = []byte("null")
	trueBytes  = []byte("true")
	falseBytes = []byte("false")
)

func checkedSubInt64(a, b int64) (int64, bool) {
	diff := a - b
	if (a^b) < 0 && (a^diff) < 0 {
		return 0, false
	}
	return diff, true
}

func checkedMulInt64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a == -1 && b == -1<<63 || b == -1 && a == -1<<63 {
		return 0, false
	}
	product := a * b
	return product, product/b == a
}

func equalBytes(a, b []byte) bool { return string(a) == string(b) }

func jsonStringEncodedLen(s string) int64 {
	var extra int64 = 2
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		switch c {
		case '"', '\\', '\n', '\r', '\t':
			extra++
		default:
			extra += 5
		}
	}
	return saturatedBytes(int64(len(s)), extra)
}

func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			dst = append(dst, '\\', '"')
		case c == '\\':
			dst = append(dst, '\\', '\\')
		case c == '\n':
			dst = append(dst, '\\', 'n')
		case c == '\r':
			dst = append(dst, '\\', 'r')
		case c == '\t':
			dst = append(dst, '\\', 't')
		case c < 0x20:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		default:
			dst = append(dst, c)
		}
	}
	return append(dst, '"')
}

// AppendPositionalNumber appends the plain positional SQL text spelling of a
// validated JSON number.
func AppendPositionalNumber(dst, raw []byte) []byte {
	return sqldecimal.AppendPositionalNumber(dst, raw)
}

// CellFromScalar converts a Scalar into a qcell.Cell.
func CellFromScalar(s Scalar) Cell {
	return cellFromScalar(s)
}

func cellFromScalar(s Scalar) Cell {
	switch s.Kind {
	case KindNull:
		if s.Raw == nil {
			return qcell.MissingCell()
		}
		return qcell.NullCell()
	case KindBool:
		return qcell.BoolCell(s.BVal)
	case KindNumber:
		if s.IsInt {
			c := qcell.IntCell(s.IVal)
			c.Raw = s.Num
			return c
		}
		c := qcell.NumberCell(s.Num)
		if f, ok := s.float64OfNumber(); ok {
			c.Word = math.Float64bits(f)
		}
		return c
	case KindString:
		c := qcell.TextCell(s.SVal)
		c.Raw = s.Raw
		return c
	default:
		return qcell.RawCell(qcell.KindContainer, s.Raw)
	}
}

func validateLikePattern(pattern string) error {
	for i := 0; i < len(pattern); {
		r, n := utf8.DecodeRuneInString(pattern[i:])
		if r == '\\' {
			if i+n == len(pattern) {
				return fmt.Errorf("trailing backslash escape")
			}
			_, next := utf8.DecodeRuneInString(pattern[i+n:])
			i += n + next
			continue
		}
		i += n
	}
	return nil
}

func likeMatch(pattern, text string, insensitive bool) bool {
	pi, ti := 0, 0
	star, starText := -1, -1
	for ti < len(text) {
		kind, r, next, ok := likeToken(pattern, pi)
		switch {
		case ok && kind == '%':
			star, starText = next, ti
			pi = next
			continue
		case ok && (kind == '_' || (kind == 'c' && runeEqual(r, runeAt(text, ti), insensitive))):
			pi = next
			ti += runeSize(text, ti)
			continue
		case star >= 0:
			starText += runeSize(text, starText)
			ti = starText
			pi = star
			continue
		default:
			return false
		}
	}
	for pi < len(pattern) {
		kind, _, next, ok := likeToken(pattern, pi)
		if !ok || kind != '%' {
			return false
		}
		pi = next
	}
	return true
}

func likeToken(pattern string, pos int) (kind byte, literal rune, next int, ok bool) {
	if pos >= len(pattern) {
		return 0, 0, pos, false
	}
	r, n := utf8.DecodeRuneInString(pattern[pos:])
	if r == '%' || r == '_' {
		return byte(r), 0, pos + n, true
	}
	if r == '\\' {
		if pos+n >= len(pattern) {
			return 0, 0, pos, false
		}
		literal, m := utf8.DecodeRuneInString(pattern[pos+n:])
		return 'c', literal, pos + n + m, true
	}
	return 'c', r, pos + n, true
}

func runeAt(s string, pos int) rune {
	r, _ := utf8.DecodeRuneInString(s[pos:])
	return r
}

func runeSize(s string, pos int) int {
	_, n := utf8.DecodeRuneInString(s[pos:])
	return n
}

func runeEqual(a, b rune, insensitive bool) bool {
	if a == b || !insensitive {
		return a == b
	}
	for folded := unicode.SimpleFold(a); folded != a; folded = unicode.SimpleFold(folded) {
		if folded == b {
			return true
		}
	}
	return false
}

func evalJSONKeyExists(root vibejson.Node, keys []Scalar, allKeys bool) bool {
	if len(keys) == 0 {
		return allKeys
	}
	switch root.Kind() {
	case document.Object:
		if len(keys) == 1 {
			return jsonObjectHasKey(root, keys[0].SVal)
		}
		if allKeys {
			for _, k := range keys {
				if !jsonObjectHasKey(root, k.SVal) {
					return false
				}
			}
			return true
		}
		for _, k := range keys {
			if jsonObjectHasKey(root, k.SVal) {
				return true
			}
		}
		return false
	case document.Array:
		if allKeys {
			for _, k := range keys {
				if !jsonArrayHasString(root, k.SVal) {
					return false
				}
			}
			return true
		}
		for _, k := range keys {
			if jsonArrayHasString(root, k.SVal) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func jsonObjectHasKey(obj vibejson.Node, target string) bool {
	it, ok := obj.ObjectIter()
	if !ok {
		return false
	}
	var scratch [64]byte
	for {
		k, _, hasNext := it.Next()
		if !hasNext {
			return false
		}
		decoded, _ := k.AppendText(scratch[:0])
		if string(decoded) == target {
			return true
		}
	}
}

func jsonArrayHasString(arr vibejson.Node, target string) bool {
	it, ok := arr.ArrayIter()
	if !ok {
		return false
	}
	var scratch [64]byte
	for {
		el, hasNext := it.Next()
		if !hasNext {
			return false
		}
		if el.Kind() == document.String {
			decoded, _ := el.AppendText(scratch[:0])
			if string(decoded) == target {
				return true
			}
		}
	}
}

func skipJSONWS(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}

func (s *State) evalScalarOverlaps(left, right ScalarValue) (ScalarValue, error) {
	if left.isNull() || right.isNull() {
		return nullScalarValue(), nil
	}
	if left.Value.Kind == KindString && right.Value.Kind == KindString {
		if s.Host != nil {
			if ok, handled := s.Host.EvalDateRangeOverlaps(left.Value.SVal, right.Value.SVal); handled {
				return ScalarValue{Value: Scalar{Kind: KindBool, BVal: ok}}, nil
			}
		}
		if v, handled := tryEvalDateRangeBool(sqlast.ScalarOverlaps, left.Value.SVal, right.Value.SVal); handled {
			return v, nil
		}
	}
	lRaw := left.Value.Raw
	if len(lRaw) == 0 && (left.Direct || left.Exact) {
		lRaw = left.Cell.Raw
	}
	rRaw := right.Value.Raw
	if len(rRaw) == 0 && (right.Direct || right.Exact) {
		rRaw = right.Cell.Raw
	}
	if len(lRaw) >= 2 && lRaw[0] == '[' && len(rRaw) >= 2 && rRaw[0] == '[' {
		overlap := false
		_ = vibejson.EachArray(lRaw, func(_ int, le vibejson.RawValue) error {
			if le.Kind() == document.Null {
				return nil
			}
			lb := le.Bytes()
			_ = vibejson.EachArray(rRaw, func(_ int, re vibejson.RawValue) error {
				if re.Kind() == document.Null {
					return nil
				}
				if byteview.String(lb) == byteview.String(re.Bytes()) {
					overlap = true
					return errStopEach
				}
				return nil
			})
			if overlap {
				return errStopEach
			}
			return nil
		})
		return ScalarValue{Value: Scalar{Kind: KindBool, BVal: overlap}}, nil
	}
	return ScalarValue{}, fmt.Errorf("%w: && requires daterange or JSON array operands", ErrScalarType)
}

func rawJSONBytesForContains(v ScalarValue, arena *[]byte) []byte {
	if len(v.Value.Raw) > 0 {
		return v.Value.Raw
	}
	if (v.Direct || v.Exact) && len(v.Cell.Raw) > 0 {
		return v.Cell.Raw
	}
	if v.Direct && v.Cell.Flag != CellMissing {
		start := len(*arena)
		*arena = v.Cell.AppendJSON(*arena)
		return (*arena)[start:]
	}
	if v.Value.Kind == KindString {
		s := trimSQLSpace(v.Value.SVal)
		if len(s) > 0 && (s[0] == '{' || s[0] == '[' || s[0] == '"') {
			return byteview.Bytes(s)
		}
		return nil
	}
	start := len(*arena)
	*arena = appendScalarJSON(*arena, v)
	return (*arena)[start:]
}

func (s *State) evalScalarContains(left, right ScalarValue, arena *[]byte) (ScalarValue, error) {
	if left.isNull() || right.isNull() {
		return nullScalarValue(), nil
	}
	if left.Value.Kind == KindString && right.Value.Kind == KindString {
		if v, handled := tryEvalDateRangeBool(sqlast.ScalarContains, left.Value.SVal, right.Value.SVal); handled {
			return v, nil
		}
	}
	lRaw := rawJSONBytesForContains(left, arena)
	rRaw := rawJSONBytesForContains(right, arena)
	if len(lRaw) == 0 || len(rRaw) == 0 {
		return ScalarValue{}, fmt.Errorf("%w: @> requires daterange, JSONB, or array operands", ErrScalarType)
	}
	tapes := scalarJSONTapePool.Get()
	defer scalarJSONTapePool.Put(tapes)
	haystack, err := buildPooledJSONIndex(&tapes.haystack, lRaw)
	if err != nil {
		return ScalarValue{}, fmt.Errorf("%w: @> requires daterange, JSONB, or array operands", ErrScalarType)
	}
	needle, err := buildPooledJSONIndex(&tapes.needle, rRaw)
	if err != nil {
		return ScalarValue{}, fmt.Errorf("%w: @> requires daterange, JSONB, or array operands", ErrScalarType)
	}
	return ScalarValue{Value: Scalar{Kind: KindBool, BVal: haystack.Root().Contains(needle.Root())}}, nil
}

func (s *State) evalScalarContainedBy(left, right ScalarValue, arena *[]byte) (ScalarValue, error) {
	if left.isNull() || right.isNull() {
		return nullScalarValue(), nil
	}
	if left.Value.Kind == KindString && right.Value.Kind == KindString {
		if v, handled := tryEvalDateRangeBool(sqlast.ScalarContainedBy, left.Value.SVal, right.Value.SVal); handled {
			return v, nil
		}
	}
	return s.evalScalarContains(right, left, arena)
}

func looksLikeDateRange(s string) bool {
	if s == "empty" {
		return true
	}
	if len(s) < 3 {
		return false
	}
	first, last := s[0], s[len(s)-1]
	if (first != '[' && first != '(') || (last != ']' && last != ')') {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		if s[i] == ',' {
			return true
		}
	}
	return false
}

func tryEvalDateRangeBool(op sqlast.ScalarOp, left, right string) (ScalarValue, bool) {
	var ok bool
	switch op {
	case sqlast.ScalarContains:
		if !looksLikeDateRange(left) {
			return ScalarValue{}, false
		}
		a, err := ext.ParseDateRange(byteview.Bytes(left))
		if err != nil {
			return ScalarValue{}, false
		}
		if b, err := ext.ParseDateRange(byteview.Bytes(right)); err == nil {
			ok = a.ContainsRange(b)
		} else if d, err := ext.ParseISODate(byteview.Bytes(right)); err == nil {
			ok = a.ContainsDate(d)
		} else {
			return ScalarValue{}, false
		}
	case sqlast.ScalarContainedBy:
		if !looksLikeDateRange(right) {
			return ScalarValue{}, false
		}
		b, err := ext.ParseDateRange(byteview.Bytes(right))
		if err != nil {
			return ScalarValue{}, false
		}
		if a, err := ext.ParseDateRange(byteview.Bytes(left)); err == nil {
			ok = a.ContainedBy(b)
		} else if d, err := ext.ParseISODate(byteview.Bytes(left)); err == nil {
			ok = b.ContainsDate(d)
		} else {
			return ScalarValue{}, false
		}
	default:
		if !looksLikeDateRange(left) || !looksLikeDateRange(right) {
			return ScalarValue{}, false
		}
		a, err := ext.ParseDateRange(byteview.Bytes(left))
		if err != nil {
			return ScalarValue{}, false
		}
		b, err := ext.ParseDateRange(byteview.Bytes(right))
		if err != nil {
			return ScalarValue{}, false
		}
		switch op {
		case sqlast.ScalarOverlaps:
			ok = a.Overlaps(b)
		case sqlast.ScalarShiftLeft:
			ok = a.StrictlyLeft(b)
		case sqlast.ScalarShiftRight:
			ok = a.StrictlyRight(b)
		case sqlast.ScalarRangeNotExtendRight:
			ok = a.NotExtendRight(b)
		case sqlast.ScalarRangeNotExtendLeft:
			ok = a.NotExtendLeft(b)
		case sqlast.ScalarRangeAdjacent:
			ok = a.Adjacent(b)
		default:
			return ScalarValue{}, false
		}
	}
	return ScalarValue{Value: Scalar{Kind: KindBool, BVal: ok}}, true
}

func tryEvalDateRangeArith(op sqlast.ScalarOp, left, right string, arena *[]byte) (ScalarValue, bool, error) {
	if !looksLikeDateRange(left) || !looksLikeDateRange(right) {
		return ScalarValue{}, false, nil
	}
	a, err := ext.ParseDateRange(byteview.Bytes(left))
	if err != nil {
		return ScalarValue{}, false, nil
	}
	b, err := ext.ParseDateRange(byteview.Bytes(right))
	if err != nil {
		return ScalarValue{}, false, nil
	}
	var res ext.DateRange
	switch op {
	case sqlast.ScalarAdd:
		res, err = a.Union(b)
		if err != nil {
			return ScalarValue{}, true, err
		}
	case sqlast.ScalarMultiply:
		res = a.Intersect(b)
	case sqlast.ScalarSubtract:
		res, err = a.Diff(b)
		if err != nil {
			return ScalarValue{}, true, err
		}
	default:
		return ScalarValue{}, false, nil
	}
	start := len(*arena)
	*arena = res.AppendCanonical(*arena)
	return arenaStringValue(arena, start), true, nil
}

func pgByteaHexLen(s string) (int, bool) {
	if len(s) < 2 || s[0] != '\\' || (s[1] != 'x' && s[1] != 'X') || (len(s)-2)%2 != 0 {
		return 0, false
	}
	for i := 2; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return 0, false
		}
	}
	return (len(s) - 2) / 2, true
}

var errStopEach = fmt.Errorf("stop")

// Exported convenience helpers for callers checking the package's pure layer.
func IsASCII(s string) bool                                  { return isASCII(s) }
func RuneCountFast(s string) int                             { return runeCountFast(s) }
func IsASCIISpace(c byte) bool                               { return isASCIISpace(c) }
func TrimLeftSpaceFast(s string) string                      { return trimLeftSpaceFast(s) }
func TrimRightSpaceFast(s string) string                     { return trimRightSpaceFast(s) }
func TrimSQLSpace(s string) string                           { return trimSQLSpace(s) }
func ParsePGIdent(str string, strict bool) ([]string, error) { return parsePGIdent(str, strict) }
func PGInputIsValid(text, target string, cancel *qcell.CancelFlag) (bool, error) {
	return pgInputIsValid(text, target, cancel)
}
func FormatPGType(oid, typmod int64) string { return formatPGType(oid, typmod) }
func CachedCompiledPGRegexp(pat, flags string) (*CompiledPGRegexp, error) {
	return cachedCompiledPGRegexp(pat, flags)
}
func BuiltinScalarFuncValueType(name string) ValueType {
	var s State
	return s.builtinScalarFuncValueType(name)
}
func BuiltinScalarFuncRepresentation(name string) OutputRepresentation {
	var s State
	return s.builtinScalarFuncRepresentation(name)
}
func ParsePGInterval(s string) (years, months, days int, dur time.Duration, ok bool) {
	return parsePGInterval(s)
}
