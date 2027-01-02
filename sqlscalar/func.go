package sqlscalar

import (
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"strconv"

	ext "github.com/thesyncim/vibedb-ext"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibekit/nodemem"

	"github.com/thesyncim/vibedb-ext/qcell"
)

func (r *State) builtinScalarFuncValueType(name string) ValueType {
	switch name {
	case "length", "char_length", "character_length", "octet_length", "strpos", "ascii",
		"abs", "ceil", "ceiling", "floor", "round", "trunc", "power", "pow", "sqrt",
		"mod", "gcd", "lcm", "sign", "ln", "log", "log10", "exp", "pi", "random",
		"sinh", "cosh", "tanh", "asinh", "acosh", "atanh",
		"sind", "cosd", "tand", "asind", "acosd", "atand", "atan2d",
		"gamma", "lgamma", "erf", "erfc",
		"extract", "date_part", "json_array_length", "jsonb_array_length",
		"array_length", "array_lower", "array_ndims", "array_upper", "cardinality", "regexp_count",
		"graph_cost", "graph_distance", "graph_node_count", "nextval", "currval", "setval", "lastval":
		return TypeNumber
	case "graph_reachable", "starts_with", "regexp_like", "pg_table_is_visible", "pg_input_is_valid",
		"lower_inc", "upper_inc":
		return TypeBool
	case "graph_edges", "graph_path", "json_build_object", "jsonb_build_object", "json_build_array", "jsonb_build_array",
		"to_json", "to_jsonb", "json_extract_path", "jsonb_extract_path",
		"json_strip_nulls", "jsonb_strip_nulls", "jsonb_set", "json_set", "string_to_array",
		"current_schemas", "parse_ident":
		return TypeAny
	default:
		if vt, ok := r.extScalarFuncValueType(name); ok {
			return vt
		}
		if r.isBuiltinSQLStringFunc(name) {
			return TypeString
		}
		return TypeAny
	}
}

func (r *State) builtinScalarFuncRepresentation(name string) OutputRepresentation {
	switch r.builtinScalarFuncValueType(name) {
	case TypeNumber:
		return OutputSQLNumber
	case TypeBool:
		return OutputSQLBool
	case TypeString:
		return OutputSQLText
	default:
		return OutputJSON
	}
}

func (r *State) evalFunc(
	node *Node,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
	cancel *qcell.CancelFlag,
) (ScalarValue, error) {
	argIdx := node.FuncArgs
	argc := len(argIdx)
	name := node.FuncName
	if r.Replay {
		if err := r.ReplayError(name); err != nil {
			return ScalarValue{}, err
		}
	}

	// Non-strict functions (handle NULLs themselves).
	switch name {
	case "concat":
		var need int64
		for _, idx := range argIdx {
			a := r.Values[idx]
			if a.isNull() {
				continue
			}
			need = saturatedBytes(need, scalarDisplayLen(a))
		}
		if err := reserveScalarArena(intermediate, intermediateCharge, arena, need, "scalar concat workspace"); err != nil {
			return ScalarValue{}, err
		}
		growScalarArena(arena, int(need))
		start := len(*arena)
		for _, idx := range argIdx {
			a := r.Values[idx]
			if a.isNull() {
				continue
			}
			*arena = appendScalarDisplay(*arena, a)
		}
		return arenaStringValue(arena, start), nil
	case "concat_ws":
		return r.evalStringNonStrictFunc(name, argIdx, argc, arena, intermediate, intermediateCharge)
	case "now", "transaction_timestamp", "statement_timestamp", "clock_timestamp",
		"current_timestamp", "localtimestamp", "current_time", "localtime",
		"current_date":
		return r.evalDateTimeNonStrictFunc(name, argIdx, argc, arena)
	case "pi":
		return ScalarValue{Value: arenaFloatScalar(arena, math.Pi)}, nil
	case "json_build_array", "jsonb_build_array",
		"json_build_object", "jsonb_build_object",
		"to_json", "to_jsonb",
		"json_typeof", "jsonb_typeof":
		return r.evalJSONNonStrictFunc(name, argIdx, argc, arena, intermediate, intermediateCharge)
	case "gen_random_uuid",
		"graph_cost", "graph_edges", "graph_path", "graph_distance", "graph_node_count", "graph_reachable",
		"nextval", "currval", "lastval", "setval", "set_config", "current_setting",
		"current_schema", "current_database", "current_catalog",
		"current_user", "session_user", "current_role",
		"version", "format_type", "obj_description", "col_description":
		return r.evalMiscNonStrictFunc(name, argIdx, argc, arena, intermediate, intermediateCharge)
	}

	// Built-in ext/ extension functions and native plan functions manage their own
	// enablement checks and strict/non-strict NULL semantics.
	if r.isExtOrCustomFunc(name) {
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}

	// Array conversions accept a NULL marker, and a NULL split delimiter
	// selects character splitting. Other arguments are strict.
	for i, idx := range argIdx {
		if r.Values[idx].isNull() {
			if (name == "string_to_array" && i > 0) || (name == "array_to_string" && i == 2) {
				continue
			}
			return nullScalarValue(), nil
		}
	}

	switch name {
	case "lower":
		s, err := r.requireOneString(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		if v, ok := r.evalDateRangeBoundIfRange(s, false, arena); ok {
			return v, nil
		}
		out, err := appendLower(arena, s, intermediate, intermediateCharge)
		if err != nil {
			return ScalarValue{}, err
		}
		return ScalarValue{Value: Scalar{Kind: KindString, SVal: out}}, nil
	case "upper":
		s, err := r.requireOneString(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		if v, ok := r.evalDateRangeBoundIfRange(s, true, arena); ok {
			return v, nil
		}
		out, err := appendUpper(arena, s, intermediate, intermediateCharge)
		if err != nil {
			return ScalarValue{}, err
		}
		return ScalarValue{Value: Scalar{Kind: KindString, SVal: out}}, nil
	case "length", "char_length", "character_length":
		s, err := r.requireOneString(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		return ScalarValue{Value: arenaIntScalar(arena, int64(runeCountFast(s)))}, nil
	case "lower_inc", "upper_inc":
		s, err := r.requireOneString(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		dr, err := ext.ParseDateRange(byteview.Bytes(s))
		if err != nil {
			return ScalarValue{}, err
		}
		if name == "upper_inc" {
			return ScalarValue{Value: Scalar{Kind: KindBool, BVal: dr.UpperInc()}}, nil
		}
		return ScalarValue{Value: Scalar{Kind: KindBool, BVal: dr.LowerInc()}}, nil
	case "octet_length":
		s, err := r.requireOneString(name, argIdx)
		if err != nil {
			return ScalarValue{}, err
		}
		byteLen := len(s)
		if n := int(r.Nodes[argIdx[0]].TypeMod); n > 0 {
			if rc := runeCountFast(s); rc < n {
				byteLen += n - rc
			}
		} else if r.Nodes[argIdx[0]].SQLType == sqlast.SQLTypeBytea {
			if decoded, ok := pgByteaHexLen(s); ok {
				byteLen = decoded
			}
		}
		return ScalarValue{Value: arenaIntScalar(arena, int64(byteLen))}, nil
	case "trim", "btrim":
		if argc == 1 {
			s, err := requireStringArg(name, r.Values[argIdx[0]])
			if err != nil {
				return ScalarValue{}, err
			}
			return ScalarValue{Value: Scalar{Kind: KindString, SVal: trimRightSpaceFast(trimLeftSpaceFast(s))}}, nil
		}
		return r.evalStringFunc(node, name, argIdx, argc, arena, intermediate, intermediateCharge, cancel)
	case "ltrim", "rtrim", "replace", "substring", "substr", "left", "right",
		"split_part", "strpos", "reverse", "repeat", "lpad", "rpad",
		"initcap", "md5", "ascii", "chr", "starts_with", "translate",
		"regexp_like", "regexp_count", "regexp_substr", "similar_to_escape", "regexp_replace":
		return r.evalStringFunc(node, name, argIdx, argc, arena, intermediate, intermediateCharge, cancel)
	case "abs":
		if argc != 1 {
			return ScalarValue{}, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
		}
		arg0 := r.Values[argIdx[0]]
		if node.SQLType.IsInteger() {
			// int2abs/int4abs/int8abs: |minimum| does not fit the type.
			v, ok := scalarInt64(arg0.Value)
			if !ok || v == math.MinInt64 {
				return ScalarValue{}, &ScalarIntegerRangeError{Pos: node.Pos, Type: node.SQLType}
			}
			if v < 0 {
				v = -v
			}
			v, err := node.checkIntegerRange(v)
			if err != nil {
				return ScalarValue{}, err
			}
			return ScalarValue{Value: arenaIntScalar(arena, v)}, nil
		}
		if node.SQLType.IsFloat() || isNonFiniteFloat(arg0.Value) {
			f, ok := scalarFloat64(arg0.Value)
			if !ok {
				return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: name, Left: valueTypeOfScalar(arg0.Value), Right: TypeAny}
			}
			return pgFloatTypedResult(arena, math.Abs(f), node.SQLType == sqlast.SQLTypeFloat4), nil
		}
		if node.SQLType == sqlast.SQLTypeNumeric && arg0.Value.Kind == KindNumber && !arg0.Value.IsInt {
			// numeric_abs is exact and keeps the scale: abs(-1.50) is 1.50.
			num := arg0.Value.Num
			if len(num) > 0 && num[0] == '-' {
				num = num[1:]
			}
			return ScalarValue{Value: Scalar{Kind: KindNumber, Num: num}}, nil
		}
		if arg0.Value.Kind == KindNumber && arg0.Value.IsInt {
			if arg0.Value.IVal == math.MinInt64 {
				start := len(*arena)
				*arena = append(*arena, "9223372036854775808"...)
				return ScalarValue{Value: Scalar{Kind: KindNumber, Num: (*arena)[start:len(*arena):len(*arena)]}}, nil
			}
			v := arg0.Value.IVal
			if v < 0 {
				v = -v
			}
			return ScalarValue{Value: arenaIntScalar(arena, v)}, nil
		}
		n, err := requireNumberArg(name, arg0)
		if err != nil {
			return ScalarValue{}, err
		}
		return ScalarValue{Value: arenaFloatScalar(arena, math.Abs(n))}, nil
	case "ceil", "ceiling", "floor", "round", "trunc",
		"power", "pow", "sqrt", "mod", "gcd", "lcm", "sign", "ln", "log", "log10", "exp",
		"sinh", "cosh", "tanh", "asinh", "acosh", "atanh",
		"sind", "cosd", "tand", "asind", "acosd", "atand", "atan2d",
		"gamma", "lgamma", "erf", "erfc":
		return r.evalMathFunc(name, argIdx, argc, arena)
	case "to_timestamp", "date_trunc", "extract", "date_part":
		return r.evalDateTimeFunc(name, argIdx, argc, arena)
	case "json_array_length", "jsonb_array_length",
		"json_extract_path", "jsonb_extract_path", "json_extract_path_text", "jsonb_extract_path_text",
		"json_strip_nulls", "jsonb_strip_nulls", "jsonb_pretty", "jsonb_set", "json_set":
		return r.evalJSONFunc(name, argIdx, argc, arena, intermediate, intermediateCharge, cancel)
	case "current_schemas", "pg_get_expr", "pg_table_is_visible",
		"pg_get_serial_sequence", "pg_get_indexdef", "pg_get_constraintdef",
		"pg_input_is_valid",
		"array_dims", "array_length", "array_lower", "array_ndims", "array_upper", "cardinality",
		"array_to_string", "string_to_array":
		return r.evalMiscFunc(name, argIdx, argc, arena, intermediate, intermediateCharge, cancel)
	case "parse_ident":
		return r.evalParseIdent(argIdx, arena)
	case "random":
		if argc != 0 {
			return ScalarValue{}, fmt.Errorf("%w: function random expects 0 arguments, got %d", ErrScalarType, argc)
		}
		return ScalarValue{Value: arenaFloatScalar(arena, rand.Float64())}, nil
	default:
		return r.evalExtOrCustomFunc(name, argIdx, arena)
	}
}

func nullScalarValue() ScalarValue {
	return ScalarValue{Value: Scalar{Kind: KindNull}}
}

func arenaStringValue(arena *[]byte, start int) ScalarValue {
	return ScalarValue{
		Value: Scalar{Kind: KindString, SVal: byteview.String((*arena)[start:len(*arena):len(*arena)])},
	}
}

func arenaJSONValue(arena *[]byte, start int) ScalarValue {
	end := len(*arena)
	raw := (*arena)[start:end:end]
	val := classifyRawInto(vibejson.RawValue{Src: raw}, arena)
	return ScalarValue{Value: val, Cell: cellFromScalar(val), Exact: true}
}

func arenaJSONValueBounded(
	arena *[]byte,
	start int,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	resource string,
) (ScalarValue, error) {
	end := len(*arena)
	if end > start && (*arena)[start] == '"' {
		// Escaped JSON strings append decoded text into *arena during classifyRawInto.
		rawLen := int64(end - start)
		if err := reserveScalarArena(intermediate, charge, arena, rawLen, resource); err != nil {
			return ScalarValue{}, err
		}
		growScalarArena(arena, int(rawLen))
	}
	raw := (*arena)[start:end:end]
	val := classifyRawInto(vibejson.RawValue{Src: raw}, arena)
	return ScalarValue{Value: val, Cell: cellFromScalar(val), Exact: true}, nil
}

const maxUnboundedScalarEvalArenaBytes int64 = 256 << 20

var (
	emptyByteBacking [1]byte
	emptyNonNilBytes = emptyByteBacking[:0:0]
)

func isScalarControlErr(err error) bool {
	return errors.Is(err, qcell.ErrIntermediateBudget) ||
		errors.Is(err, nodemem.ErrQueryMemory) ||
		errors.Is(err, nodemem.ErrQueryShed) ||
		errors.Is(err, qcell.ErrCanceled)
}

func reserveScalarArena(
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	arena *[]byte,
	additional int64,
	resource string,
) error {
	if additional < 0 {
		return &qcell.IntermediateBudgetError{Resource: resource, Bytes: math.MaxInt64, Limit: intermediate.Limit()}
	}
	needLen := saturatedBytes(int64(len(*arena)), additional)
	if needLen > int64(math.MaxInt) {
		return &qcell.IntermediateBudgetError{Resource: resource, Bytes: math.MaxInt64, Limit: intermediate.Limit()}
	}
	if intermediate == nil || needLen <= *charge {
		return nil
	}
	if err := intermediate.Reserve(resource, needLen-*charge); err != nil {
		return err
	}
	*charge = needLen
	return nil
}

func growScalarArena(arena *[]byte, additional int) {
	if additional <= 0 || cap(*arena)-len(*arena) >= additional {
		return
	}
	need := len(*arena) + additional
	newCap := need
	if need <= maxRetainedScalarEvalArenaBytes {
		if doubled := cap(*arena) * 2; doubled > newCap {
			newCap = min(doubled, maxRetainedScalarEvalArenaBytes)
		}
	}
	buf := make([]byte, len(*arena), newCap)
	copy(buf, *arena)
	*arena = buf
}

func cellJSONLen(cell Cell) int64 {
	if len(cell.Raw) != 0 {
		return int64(len(cell.Raw))
	}
	switch cell.Kind {
	case qcell.KindNull:
		return 4
	case qcell.KindBool:
		if cell.Bool {
			return 4
		}
		return 5
	case qcell.KindString:
		return jsonStringEncodedLen(cell.Text)
	case qcell.KindNumber:
		var scratch [32]byte
		return int64(len(cell.AppendJSON(scratch[:0])))
	default:
		return 0
	}
}

func scalarDisplayLen(v ScalarValue) int64 {
	switch v.Value.Kind {
	case KindString:
		return int64(len(v.Value.SVal))
	case KindBool:
		if v.Value.BVal {
			return 4
		}
		return 5
	case KindNumber:
		if len(v.Value.Num) == 0 && v.Value.IsInt {
			return intDisplayLen(v.Value.IVal)
		}
		return int64(len(v.Value.Num))
	default:
		if v.Direct || v.Exact {
			return cellJSONLen(v.Cell)
		}
		return 0
	}
}

func scalarJSONEncodedLen(v ScalarValue) int64 {
	if v.isNull() {
		return 4
	}
	if v.Direct || v.Exact {
		return cellJSONLen(v.Cell)
	}
	switch v.Value.Kind {
	case KindString:
		return jsonStringEncodedLen(v.Value.SVal)
	case KindBool:
		if v.Value.BVal {
			return 4
		}
		return 5
	case KindNumber:
		if len(v.Value.Num) == 0 && v.Value.IsInt {
			return intDisplayLen(v.Value.IVal)
		}
		return int64(len(v.Value.Num))
	default:
		return 4
	}
}

func scalarJSONBytesBounded(
	v ScalarValue,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	resource string,
) ([]byte, error) {
	if v.isNull() {
		return nullBytes, nil
	}
	if (v.Direct || v.Exact) && v.Cell.Raw != nil {
		return v.Cell.Raw, nil
	}
	if v.Value.Kind == KindNumber && len(v.Value.Num) != 0 {
		return v.Value.Num, nil
	}
	if v.Value.Kind == KindBool {
		if v.Value.BVal {
			return trueBytes, nil
		}
		return falseBytes, nil
	}
	need := scalarJSONEncodedLen(v)
	if err := reserveScalarArena(intermediate, charge, arena, need, resource); err != nil {
		return nil, err
	}
	growScalarArena(arena, int(need))
	start := len(*arena)
	*arena = appendScalarJSON(*arena, v)
	return (*arena)[start:len(*arena):len(*arena)], nil
}

func (v ScalarValue) isNull() bool {
	if v.Direct {
		return v.Cell.Kind == qcell.KindNull && !v.Exact
	}
	return v.Value.Kind == KindNull && !v.Exact
}

func intDisplayLen(v int64) int64 {
	n := int64(intDigits64(v))
	if v < 0 {
		n++
	}
	return n
}

func arenaIntScalar(_ *[]byte, n int64) Scalar {
	return Scalar{Kind: KindNumber, IsInt: true, IVal: n}
}

func arenaFloatScalar(arena *[]byte, f float64) Scalar {
	if f == 0 {
		f = 0 // normalize -0 to +0
	}
	if math.Trunc(f) == f && f >= math.MinInt64 && f <= 9223372036854774784 {
		return Scalar{Kind: KindNumber, IsInt: true, IVal: int64(f)}
	}
	start := len(*arena)
	*arena = strconv.AppendFloat(*arena, f, 'f', -1, 64)
	return Scalar{Kind: KindNumber, Num: (*arena)[start:len(*arena):len(*arena)]}
}

func (r *State) requireOneString(name string, argIdx []int32) (string, error) {
	if len(argIdx) != 1 {
		return "", fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
	}
	return requireStringArg(name, r.Values[argIdx[0]])
}

func requireStringArg(name string, v ScalarValue) (string, error) {
	if v.Value.Kind == KindString {
		return v.Value.SVal, nil
	}
	return "", fmt.Errorf("%w: %s requires a string argument", ErrScalarType, name)
}

func (r *State) requireOneNumber(name string, argIdx []int32) (float64, error) {
	if len(argIdx) != 1 {
		return 0, fmt.Errorf("%w: %s requires 1 argument", ErrScalarType, name)
	}
	return requireNumberArg(name, r.Values[argIdx[0]])
}

func requireInt64Arg(name string, v ScalarValue) (int64, error) {
	if v.Value.Kind == KindNumber {
		if v.Value.IsInt {
			return v.Value.IVal, nil
		}
		if n, ok := parseASCIIInt64(v.Value.Num); ok {
			return n, nil
		}
		return 0, fmt.Errorf("%w: %s requires an integer argument", ErrScalarNumericRange, name)
	}
	if v.Exact && v.Cell.Kind == qcell.KindNumber {
		if v.Cell.IsInt {
			return v.Cell.Int, nil
		}
		var buf [64]byte
		raw := v.Cell.AppendJSON(buf[:0])
		if n, ok := parseASCIIInt64(raw); ok {
			return n, nil
		}
		return 0, fmt.Errorf("%w: %s requires an integer argument", ErrScalarNumericRange, name)
	}
	return 0, fmt.Errorf("%w: %s requires an integer argument", ErrScalarType, name)
}

func requireBoolArg(name string, v ScalarValue) (bool, error) {
	if v.Value.Kind == KindBool {
		return v.Value.BVal, nil
	}
	if v.Exact && v.Cell.Kind == qcell.KindBool {
		return v.Cell.Bool, nil
	}
	return false, fmt.Errorf("%w: %s requires a boolean argument", ErrScalarType, name)
}

func requireNumberArg(name string, v ScalarValue) (float64, error) {
	if v.Value.Kind == KindNumber {
		if v.Value.IsInt {
			return float64(v.Value.IVal), nil
		}
		f, ok := parseScalarFloat64(v.Value.Num)
		if !ok {
			return 0, ErrScalarNumericRange
		}
		return f, nil
	}
	if v.Exact && v.Cell.Kind == qcell.KindNumber {
		if v.Cell.IsInt {
			return float64(v.Cell.Int), nil
		}
		var buf [64]byte
		raw := v.Cell.AppendJSON(buf[:0])
		f, ok := parseScalarFloat64(raw)
		if !ok {
			return 0, ErrScalarNumericRange
		}
		return f, nil
	}
	return 0, fmt.Errorf("%w: %s requires a numeric argument", ErrScalarType, name)
}

func appendScalarDisplay(dst []byte, v ScalarValue) []byte {
	switch v.Value.Kind {
	case KindString:
		return append(dst, v.Value.SVal...)
	case KindBool:
		if v.Value.BVal {
			return append(dst, trueBytes...)
		}
		return append(dst, falseBytes...)
	case KindNumber:
		if len(v.Value.Num) == 0 && v.Value.IsInt {
			return strconv.AppendInt(dst, v.Value.IVal, 10)
		}
		return append(dst, v.Value.Num...)
	default:
		if v.Direct || v.Exact {
			return v.Cell.AppendJSON(dst)
		}
		return dst
	}
}

func appendScalarJSON(dst []byte, v ScalarValue) []byte {
	if v.isNull() {
		return append(dst, nullBytes...)
	}
	if v.Direct || v.Exact {
		return v.Cell.AppendJSON(dst)
	}
	switch v.Value.Kind {
	case KindString:
		return appendJSONString(dst, v.Value.SVal)
	case KindBool:
		if v.Value.BVal {
			return append(dst, trueBytes...)
		}
		return append(dst, falseBytes...)
	case KindNumber:
		if len(v.Value.Num) == 0 && v.Value.IsInt {
			return strconv.AppendInt(dst, v.Value.IVal, 10)
		}
		return append(dst, v.Value.Num...)
	default:
		return append(dst, nullBytes...)
	}
}

func scalarJSONBytes(v ScalarValue, arena *[]byte) []byte {
	if v.isNull() {
		return nullBytes
	}
	if (v.Direct || v.Exact) && v.Cell.Raw != nil {
		return v.Cell.Raw
	}
	if v.Value.Kind == KindNumber && len(v.Value.Num) != 0 {
		return v.Value.Num
	}
	if v.Value.Kind == KindBool {
		if v.Value.BVal {
			return trueBytes
		}
		return falseBytes
	}
	start := len(*arena)
	*arena = appendScalarJSON(*arena, v)
	return (*arena)[start:len(*arena):len(*arena)]
}
