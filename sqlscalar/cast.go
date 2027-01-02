package sqlscalar

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibeexpr/pginput"
	"github.com/thesyncim/vibeexpr/sqldecimal"
	"github.com/thesyncim/vibeexpr/sqljson"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/x/byteview"

	"github.com/thesyncim/vibedb-ext/qcell"
)

var ErrScalarInvalidText = errors.New("query: invalid text representation")

// ScalarInvalidTextError is intentionally value-redacting: CAST input may be
// application data, so neither database/sql nor pgwire should echo it into a
// log or ErrorResponse. Pos identifies the authored CAST, not a byte inside
// the runtime value.
type ScalarInvalidTextError struct {
	Pos    int
	Target string
}

func (e *ScalarInvalidTextError) Error() string {
	return fmt.Sprintf("query: invalid text representation for CAST AS %s at byte %d: %v",
		e.Target, e.Pos, ErrScalarInvalidText)
}
func (e *ScalarInvalidTextError) Unwrap() error { return ErrScalarInvalidText }
func (e *ScalarInvalidTextError) Position() int { return e.Pos }

func (r *State) evalCast(
	node *Node,
	left ScalarValue,
	arena *[]byte,
	budget *qcell.AggregateBudget,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
) (ScalarValue, error) {
	if left.isNull() {
		return ScalarValue{Value: Scalar{Kind: KindNull}}, nil
	}
	switch node.Cast {
	case sqlast.ScalarCastText, sqlast.ScalarCastVector:
		sourceNode := &r.Nodes[node.Left]
		if left.Value.Kind == KindNumber && node.Cast == sqlast.ScalarCastText {
			if sourceNode.SQLType.IsFloat() {
				if v, ok := scalarNumberToFloat64(left.Value); ok {
					res := pgFloatTypedResult(arena, v, sourceNode.SQLType == sqlast.SQLTypeFloat4)
					return ScalarValue{Value: Scalar{Kind: KindString, SVal: byteview.String(res.Value.Num)}}, nil
				}
			} else if len(left.Value.Num) > 0 && hasASCIIExponentBytes(left.Value.Num) {
				start := len(*arena)
				*arena = AppendPositionalNumber(*arena, left.Value.Num)
				return arenaStringValue(arena, start), nil
			}
		}
		if node.Cast == sqlast.ScalarCastText && left.Value.Kind == KindContainer &&
			len(left.Value.Raw) > 0 && left.Value.Raw[0] == '[' &&
			sourceNode.SQLType == sqlast.SQLTypeArray {
			start := len(*arena)
			if out, ok := appendJSONArrayAsPGArray(*arena, left.Value.Raw); ok {
				*arena = out
				return arenaStringValue(arena, start), nil
			}
			*arena = (*arena)[:start]
		}
		if node.Cast == sqlast.ScalarCastText && node.SQLType == sqlast.SQLTypeBytea {
			if left.Value.Kind != KindString {
				return ScalarValue{}, &ScalarTypeError{
					Pos: node.Pos, Operation: "cast to bytea", Left: valueTypeOfScalar(left.Value), Right: TypeAny,
				}
			}
			start := len(*arena)
			var err error
			if *arena, err = pginput.AppendByteaHex(*arena, left.Value.SVal); err != nil {
				*arena = (*arena)[:start]
				return ScalarValue{}, &ScalarInvalidTextError{Pos: node.Pos, Target: "BYTEA"}
			}
			return arenaStringValue(arena, start), nil
		}
		out := castScalarText(left)
		if node.Cast == sqlast.ScalarCastText && node.IsQChar && out.Value.Kind == KindString {
			start := len(*arena)
			*arena = appendPGQChar(*arena, out.Value.SVal)
			return arenaStringValue(arena, start), nil
		}
		if node.Cast == sqlast.ScalarCastText && node.SQLType == sqlast.SQLTypeBPChar && out.Value.Kind == KindString {
			s := out.Value.SVal
			if n := int(node.TypeMod); n > 0 {
				s = truncateRunes(s, n)
			}
			s = trimRightASCIISpace(s)
			return ScalarValue{Value: Scalar{Kind: KindString, SVal: s}}, nil
		}
		if node.Cast == sqlast.ScalarCastText && node.SQLType == sqlast.SQLTypeName && out.Value.Kind == KindString {
			s := sqlast.TruncatePGName(out.Value.SVal)
			return ScalarValue{Value: Scalar{Kind: KindString, SVal: s}}, nil
		}
		if (node.SQLType == sqlast.SQLTypeTime || node.SQLType == sqlast.SQLTypeTimeTZ) && out.Value.Kind == KindString {
			withZone := node.SQLType == sqlast.SQLTypeTimeTZ
			us, zone, err := pginput.ParseTime(out.Value.SVal, withZone, time.Now())
			if err != nil {
				return ScalarValue{}, newTimeCastError(node.Left, node.Pos, out.Value.SVal, withZone, err, r.Nodes)
			}
			if node.TypeMod > 0 {
				us = pginput.RoundTimeMicros(us, int(node.TypeMod-1))
			}
			start := len(*arena)
			*arena = pginput.AppendTime(*arena, us, zone, withZone)
			return arenaStringValue(arena, start), nil
		}
		if node.IsTimestamp && out.Value.Kind == KindString {
			var parsed time.Time
			var ok bool
			if node.TimestampKind == sqlast.TimestampTypeNoTZ {
				parsed, ok = sqlast.ParseTimestampNoTZ(out.Value.SVal)
			} else {
				parsed, ok = sqlast.ParseTimestamp(out.Value.SVal)
			}
			if ok {
				start := len(*arena)
				*arena = sqlast.AppendCanonicalTimestamptzUTC(*arena, parsed)
				return arenaStringValue(arena, start), nil
			}
			if infinite, ok := sqlast.InfiniteTimestamp(out.Value.SVal); ok {
				return ScalarValue{Value: Scalar{Kind: KindString, SVal: infinite}}, nil
			}
			target := "TIMESTAMPTZ"
			if node.TimestampKind == sqlast.TimestampTypeNoTZ {
				target = "TIMESTAMP"
			}
			return ScalarValue{}, &ScalarInvalidTextError{Pos: node.Pos, Target: target}
		}
		return out, nil
	case sqlast.ScalarCastBoolean:
		if left.Value.Kind == KindNumber && left.Value.IsInt {
			var source sqlast.SQLType
			if node.Left >= 0 && int(node.Left) < len(r.Nodes) {
				source = r.Nodes[node.Left].SQLType
			}
			if source == sqlast.SQLTypeInt4 || source == sqlast.SQLTypeInt2 {
				return ScalarValue{Value: Scalar{Kind: KindBool, BVal: left.Value.IVal != 0}}, nil
			}
		}
		return castScalarBoolean(node.Pos, left)
	case sqlast.ScalarCastNumeric:
		if node.IsOID {
			return r.castScalarOID(node, left)
		}
		if node.SQLType == sqlast.SQLTypeFloat4 || node.SQLType == sqlast.SQLTypeFloat8 {
			return castScalarFloat(node, left, arena)
		}
		if node.SQLType.IsInteger() {
			var source sqlast.SQLType
			if node.Left >= 0 && int(node.Left) < len(r.Nodes) {
				source = r.Nodes[node.Left].SQLType
			}
			return r.castScalarInteger(node, left, source)
		}
		return r.castScalarNumeric(node.Pos, left, arena, budget)
	case sqlast.ScalarCastJSON:
		return castScalarJSON(node.Pos, left, node.IsJSONB, arena, intermediate, intermediateCharge)
	case sqlast.ScalarCastArray:
		out, err := castScalarArray(node.Pos, left, arena, intermediate, intermediateCharge)
		if err != nil {
			return ScalarValue{}, err
		}
		if node.IsName && out.Value.Kind == KindContainer && len(out.Value.Raw) > 0 && out.Value.Raw[0] == '[' {
			start := len(*arena)
			if truncated, ok := truncateJSONStringArrayNames(*arena, out.Value.Raw); ok {
				*arena = truncated
				return arenaJSONValue(arena, start), nil
			}
			*arena = (*arena)[:start]
		}
		return out, nil
	default:
		return ScalarValue{}, fmt.Errorf("query: invalid Scalar CAST target %d", node.Cast)
	}
}

// OIDRangeError matches PostgreSQL's SQLSTATE 22003 "OID out of range".
type OIDRangeError struct{}

type timeCastError struct {
	pos  int
	code string
	msg  string
}

func (e *timeCastError) Error() string    { return e.msg }
func (e *timeCastError) SQLState() string { return e.code }
func (e *timeCastError) Position() int    { return e.pos }

func newTimeCastError(leftIdx int32, castPos int, text string, withZone bool, err error, nodes []Node) error {
	pos := castPos
	if leftIdx >= 0 && int(leftIdx) < len(nodes) && nodes[leftIdx].Pos > 0 {
		pos = nodes[leftIdx].Pos
	}
	var pe *pginput.Error
	if errors.As(err, &pe) && pe.SQLState() == "22008" {
		return &timeCastError{pos: pos, code: "22008", msg: fmt.Sprintf("date/time field value out of range: %q", text)}
	}
	label := "time"
	if withZone {
		label = "time with time zone"
	}
	return &timeCastError{pos: pos, code: "22007", msg: fmt.Sprintf("invalid input syntax for type %s: %q", label, text)}
}

func (e *OIDRangeError) Error() string    { return "OID out of range" }
func (e *OIDRangeError) SQLState() string { return "22003" }

func (r *State) castScalarOID(node *Node, left ScalarValue) (ScalarValue, error) {
	var v int64
	switch left.Value.Kind {
	case KindString:
		n, err := pginput.Integer(left.Value.SVal, 64, nil)
		if err == pginput.ErrIntegerRange || (err == nil && (n < 0 || n > math.MaxUint32)) {
			return ScalarValue{}, &OIDRangeError{}
		}
		if err != nil {
			return ScalarValue{}, &ScalarInvalidTextError{Pos: node.Pos, Target: "OID"}
		}
		v = n
	case KindNumber:
		if left.Value.IsInt {
			v = left.Value.IVal
		} else {
			n, ok := r.Decimal.roundToInt64(left.Value.Num, false)
			if !ok {
				return ScalarValue{}, &OIDRangeError{}
			}
			v = n
		}
		if v < 0 || v > math.MaxUint32 {
			return ScalarValue{}, &OIDRangeError{}
		}
	default:
		return ScalarValue{}, &ScalarTypeError{
			Pos: node.Pos, Operation: "cast to oid", Left: valueTypeOfScalar(left.Value), Right: TypeAny,
		}
	}
	return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: v}}, nil
}

func castScalarFloat(node *Node, left ScalarValue, arena *[]byte) (ScalarValue, error) {
	isFloat4 := node.SQLType == sqlast.SQLTypeFloat4
	target := "DOUBLE PRECISION"
	bits := 64
	if isFloat4 {
		target = "REAL"
		bits = 32
	}
	var f float64
	switch left.Value.Kind {
	case KindNumber:
		if !left.Value.IsInt {
			if _, ferr := strconv.ParseFloat(byteview.String(left.Value.Num), bits); errors.Is(ferr, strconv.ErrRange) {
				return ScalarValue{}, &ScalarFloatRangeError{Pos: node.Pos, Type: node.SQLType}
			}
		}
		var ok bool
		f, ok = scalarFloat64(left.Value)
		if !ok {
			return ScalarValue{}, &ScalarInvalidTextError{Pos: node.Pos, Target: target}
		}
		if isFloat4 && !math.IsInf(f, 0) && math.IsInf(float64(float32(f)), 0) {
			return ScalarValue{}, &ScalarFloatRangeError{Pos: node.Pos, Type: node.SQLType}
		}
	case KindString:
		trimmed := strings.TrimSpace(left.Value.SVal)
		ok, err := pginput.Float(trimmed, bits, nil)
		if err != nil {
			return ScalarValue{}, err
		}
		if !ok {
			if _, ferr := strconv.ParseFloat(trimmed, bits); errors.Is(ferr, strconv.ErrRange) {
				return ScalarValue{}, &ScalarFloatRangeError{Pos: node.Pos, Type: node.SQLType}
			}
			return ScalarValue{}, &ScalarInvalidTextError{Pos: node.Pos, Target: target}
		}
		f, err = strconv.ParseFloat(trimmed, 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return ScalarValue{}, &ScalarInvalidTextError{Pos: node.Pos, Target: target}
		}
	default:
		return ScalarValue{}, &ScalarTypeError{
			Pos: node.Pos, Operation: "cast to " + node.SQLType.String(), Left: valueTypeOfScalar(left.Value), Right: TypeAny,
		}
	}
	return pgFloatTypedResult(arena, f, isFloat4), nil
}

// ScalarFloatRangeError reports an out-of-range real/double precision literal cast.
type ScalarFloatRangeError struct {
	Pos  int
	Type sqlast.SQLType
}

func (e *ScalarFloatRangeError) Error() string {
	return fmt.Sprintf("query: %s out of range at byte %d: %v", e.Type, e.Pos, ErrScalarNumericRange)
}
func (e *ScalarFloatRangeError) Unwrap() error { return ErrScalarNumericRange }
func (e *ScalarFloatRangeError) Position() int { return e.Pos }

func appendPGQChar(dst []byte, s string) []byte {
	var b byte
	if len(s) >= 4 && s[0] == '\\' &&
		s[1] >= '0' && s[1] <= '3' &&
		s[2] >= '0' && s[2] <= '7' &&
		s[3] >= '0' && s[3] <= '7' {
		b = (s[1]-'0')<<6 | (s[2]-'0')<<3 | (s[3] - '0')
	} else if len(s) > 0 {
		b = s[0]
	}
	if b == 0 {
		return dst
	}
	if b >= 0x20 && b <= 0x7e {
		return append(dst, b)
	}
	return append(dst, '\\', '0'+(b>>6), '0'+((b>>3)&7), '0'+(b&7))
}

func castScalarText(left ScalarValue) ScalarValue {
	if left.Value.Kind == KindString {
		return left
	}
	var text string
	switch left.Value.Kind {
	case KindBool:
		text = "false"
		if left.Value.BVal {
			text = "true"
		}
	case KindNumber:
		text = byteview.String(left.Value.Num)
	default:
		text = byteview.String(left.Value.Raw)
	}
	return ScalarValue{Value: Scalar{Kind: KindString, SVal: text}}
}

func castScalarBoolean(pos int, left ScalarValue) (ScalarValue, error) {
	if left.Value.Kind == KindBool {
		return left, nil
	}
	if left.Value.Kind != KindString {
		return ScalarValue{}, &ScalarTypeError{
			Pos: pos, Operation: "cast to boolean", Left: valueTypeOfScalar(left.Value), Right: TypeAny,
		}
	}
	value, ok := pginput.Boolean(left.Value.SVal)
	if !ok {
		return ScalarValue{}, &ScalarInvalidTextError{Pos: pos, Target: "BOOLEAN"}
	}
	return ScalarValue{Value: Scalar{Kind: KindBool, BVal: value}}, nil
}

func (r *State) castScalarNumeric(
	pos int,
	left ScalarValue,
	arena *[]byte,
	budget *qcell.AggregateBudget,
) (ScalarValue, error) {
	var number []byte
	switch left.Value.Kind {
	case KindNumber:
		number = left.Value.Num
	case KindString:
		var ok bool
		*arena, number, ok = appendSQLNumeric(*arena, left.Value.SVal)
		if !ok {
			return ScalarValue{}, &ScalarInvalidTextError{Pos: pos, Target: "NUMERIC"}
		}
	default:
		return ScalarValue{}, &ScalarTypeError{
			Pos: pos, Operation: "cast to numeric", Left: valueTypeOfScalar(left.Value), Right: TypeAny,
		}
	}
	start := len(*arena)
	var err error
	*arena, _, err = r.Decimal.binary(sqlScalarAdd, number, zeroNumberBytes, pos, *arena, budget)
	if err != nil {
		return ScalarValue{}, scalarCastNumericError(pos, err)
	}
	return ScalarValue{Value: classifyComputedNumber((*arena)[start:])}, nil
}

func scalarCastNumericError(pos int, err error) error {
	var bounded *ScalarNumericRangeError
	if errors.As(err, &bounded) {
		return &ScalarNumericRangeError{
			Pos: pos, Operation: "cast to numeric", Requested: bounded.Requested, Limit: bounded.Limit,
		}
	}
	var budget *ScalarAggregateBudgetError
	if errors.As(err, &budget) {
		return &ScalarAggregateBudgetError{Pos: pos, Operation: "cast to numeric", Err: budget.Err}
	}
	return err
}

func castScalarJSON(
	pos int,
	left ScalarValue,
	canonicalJSONB bool,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
) (ScalarValue, error) {
	// exact marks a value already admitted by CAST AS JSON. In particular, a
	// JSON string's semantic Scalar kind is KindString, but casting json to json
	// is identity: reparsing its decoded contents as SQL text would reject
	// CAST(CAST('"x"' AS JSON) AS JSON) and lose authored escapes.
	if left.Exact && !canonicalJSONB {
		return left, nil
	}
	if left.Value.Kind != KindString {
		if canonicalJSONB && left.Value.Kind == KindContainer && len(left.Value.Raw) > 0 {
			start := len(*arena)
			*arena = appendCanonicalJSONB(*arena, left.Value.Raw)
			end := len(*arena)
			raw := (*arena)[start:end:end]
			value := Scalar{Kind: KindContainer, Raw: raw}
			return ScalarValue{Value: value, Cell: cellFromScalar(value), Exact: true}, nil
		}
		return left, nil
	}
	text := trimSQLSpace(left.Value.SVal)
	rawText := byteview.Bytes(text)
	if len(rawText) == 0 || vibejson.Validate(rawText) != nil {
		return ScalarValue{}, &ScalarInvalidTextError{Pos: pos, Target: "JSON"}
	}
	charge := saturatedProduct(int64(len(rawText)), 2)
	if err := intermediate.Reserve("scalar CAST JSON workspace", charge); err != nil {
		return ScalarValue{}, err
	}
	*intermediateCharge = saturatedBytes(*intermediateCharge, charge)

	// Copy the exact JSON spelling into this row's arena, then reserve enough
	// capacity for worst-case string unescaping before classifying it. The
	// second append is capacity-only and is discarded; reconstructing raw by
	// offsets keeps it valid if either append grows the arena.
	start := len(*arena)
	if canonicalJSONB {
		*arena = appendCanonicalJSONB(*arena, rawText)
	} else {
		*arena = append(*arena, rawText...)
	}
	end := len(*arena)
	if cap(*arena)-end < len(rawText) {
		*arena = append(*arena, rawText...)
		*arena = (*arena)[:end]
	}
	raw := (*arena)[start:end:end]
	value := classifyRawInto(vibejson.RawValue{Src: raw}, arena)
	return ScalarValue{Value: value, Cell: cellFromScalar(value), Exact: true}, nil
}

// castScalarArray converts a PostgreSQL array text literal ('{}', '{a,b}',
// '{"a,b","c\"d"}') or JSON array text ('[]', '["a","b"]') into a JSON array
// value stored in *arena with zero heap allocations on warm runs.
func castScalarArray(
	pos int,
	left ScalarValue,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
) (ScalarValue, error) {
	if left.Value.Kind == KindContainer && len(left.Value.Raw) > 0 && left.Value.Raw[0] == '[' {
		return left, nil
	}
	if left.Value.Kind != KindString {
		return ScalarValue{}, &ScalarTypeError{
			Pos: pos, Operation: "cast to array", Left: valueTypeOfScalar(left.Value), Right: TypeAny,
		}
	}
	text := trimSQLSpace(left.Value.SVal)
	if len(text) < 2 {
		return ScalarValue{}, &ScalarInvalidTextError{Pos: pos, Target: "ARRAY"}
	}
	// Accept JSON array syntax directly when already formatted as '[...]'.
	if text[0] == '[' && text[len(text)-1] == ']' {
		return castScalarJSON(pos, left, false, arena, intermediate, intermediateCharge)
	}
	if text[0] != '{' || text[len(text)-1] != '}' {
		return ScalarValue{}, &ScalarInvalidTextError{Pos: pos, Target: "ARRAY"}
	}
	charge := saturatedProduct(int64(len(text))+2, 2)
	if err := intermediate.Reserve("scalar CAST ARRAY workspace", charge); err != nil {
		return ScalarValue{}, err
	}
	*intermediateCharge = saturatedBytes(*intermediateCharge, charge)

	inner := text[1 : len(text)-1]
	start := len(*arena)
	badArray := func() (ScalarValue, error) {
		*arena = (*arena)[:start]
		return ScalarValue{}, &ScalarInvalidTextError{Pos: pos, Target: "ARRAY"}
	}
	*arena = append(*arena, '[')
	if len(trimSQLSpace(inner)) > 0 {
		first := true
		for i := 0; i < len(inner); {
			if !first {
				*arena = append(*arena, ',')
			}
			first = false
			for i < len(inner) && isASCIISpace(inner[i]) {
				i++
			}
			if i >= len(inner) {
				return badArray()
			}
			if inner[i] == '"' {
				i++
				*arena = append(*arena, '"')
				closed := false
				for i < len(inner) {
					c := inner[i]
					if c == '\\' && i+1 < len(inner) {
						i++
						c = inner[i]
						*arena = appendJSONEscapedByte(*arena, c)
						i++
						continue
					}
					if c == '"' {
						i++
						closed = true
						break
					}
					*arena = appendJSONEscapedByte(*arena, c)
					i++
				}
				if !closed {
					return badArray()
				}
				*arena = append(*arena, '"')
				for i < len(inner) && isASCIISpace(inner[i]) {
					i++
				}
				if i < len(inner) {
					if inner[i] != ',' || i+1 >= len(inner) {
						return badArray()
					}
					i++
				}
				continue
			}
			elemStart := i
			hasEscape := false
			lastEnd := i
			for i < len(inner) && inner[i] != ',' {
				c := inner[i]
				if c == '\\' {
					if i+1 >= len(inner) {
						return badArray()
					}
					hasEscape = true
					i += 2
					lastEnd = i
					continue
				}
				i++
				if !isASCIISpace(c) {
					lastEnd = i
				}
			}
			elem := inner[elemStart:lastEnd]
			if len(elem) == 0 {
				return badArray()
			}
			if i < len(inner) && inner[i] == ',' {
				i++
				if i >= len(inner) {
					return badArray()
				}
			}
			if !hasEscape && len(elem) == 4 &&
				(elem[0]|0x20) == 'n' && (elem[1]|0x20) == 'u' &&
				(elem[2]|0x20) == 'l' && (elem[3]|0x20) == 'l' {
				*arena = append(*arena, "null"...)
			} else {
				*arena = append(*arena, '"')
				for k := 0; k < len(elem); k++ {
					c := elem[k]
					if c == '\\' && k+1 < len(elem) {
						k++
						c = elem[k]
					}
					*arena = appendJSONEscapedByte(*arena, c)
				}
				*arena = append(*arena, '"')
			}
		}
	}
	*arena = append(*arena, ']')
	end := len(*arena)
	raw := (*arena)[start:end:end]
	value := classifyRawInto(vibejson.RawValue{Src: raw}, arena)
	return ScalarValue{Value: value, Cell: cellFromScalar(value), Exact: true}, nil
}

func appendJSONEscapedByte(dst []byte, c byte) []byte {
	return sqljson.AppendEscapedByte(dst, c)
}

// evalScalarSubscript evaluates PostgreSQL 1-based array subscripting expr[idx]
// over JSON arrays (or PostgreSQL array text literals) with zero allocations.
func evalScalarSubscript(
	left, right ScalarValue,
	arena *[]byte,
) (ScalarValue, error) {
	if left.isNull() || right.isNull() {
		return nullScalarValue(), nil
	}
	var idx int64
	switch {
	case right.Value.Kind == KindNumber && right.Value.IsInt:
		idx = right.Value.IVal
	case right.Value.Kind == KindNumber && len(right.Value.Num) > 0:
		v, ok := parseASCIIInt64(right.Value.Num)
		if !ok {
			return nullScalarValue(), nil
		}
		idx = v
	default:
		return ScalarValue{}, &ScalarTypeError{
			Operation: "array subscript",
			Left:      valueTypeOfScalar(left.Value),
			Right:     valueTypeOfScalar(right.Value),
		}
	}
	if idx < 1 {
		return nullScalarValue(), nil
	}
	raw := left.Value.Raw
	if len(raw) == 0 && (left.Direct || left.Exact) {
		raw = left.Cell.Raw
	}
	if len(raw) == 0 && left.Value.Kind == KindString {
		s := trimSQLSpace(left.Value.SVal)
		if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
			raw = byteview.Bytes(s)
		}
	}
	if len(raw) < 2 || raw[0] != '[' {
		return nullScalarValue(), nil
	}
	target := idx - 1
	var found vibejson.RawValue
	hasFound := false
	_ = vibejson.EachArray(raw, func(i int, elem vibejson.RawValue) error {
		if int64(i) == target {
			found = elem
			hasFound = true
		}
		return nil
	})
	if !hasFound || len(found.Src) == 0 {
		return nullScalarValue(), nil
	}
	val := classifyRawInto(found, arena)
	return ScalarValue{Value: val, Cell: cellFromScalar(val), Exact: val.Kind == KindContainer}, nil
}

func trimSQLSpace(text string) string {
	return sqldecimal.TrimSQLSpace(text)
}

// appendSQLNumeric accepts the exact decimal grammar SQL users expect from a
// text cast (optional sign, either side of '.', optional exponent), and emits
// a JSON-number spelling for the executor's exact decimal kernel. It strips
// only syntax JSON forbids: a leading plus, redundant integer leading zeroes,
// and an empty fractional side in "1.". No value passes through float64.
func appendSQLNumeric(dst []byte, text string) ([]byte, []byte, bool) {
	return sqldecimal.AppendSQLNumeric(dst, text)
}
