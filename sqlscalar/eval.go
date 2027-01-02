package sqlscalar

import (
	"fmt"
	"math"
	"strconv"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibejson/x/byteview"

	"github.com/thesyncim/vibedb-ext/qcell"
)

func (r *State) evalNodes(
	deps DependencySource,
	row, start, end int,
	arena *[]byte,
	budget *qcell.AggregateBudget,
	intermediate *qcell.IntermediateBudget,
	intermediateCharge *int64,
	cancel *qcell.CancelFlag,
) error {
	r.Values = resizeSlice(r.Values, len(r.Nodes))
	prevCtx := r.evalCtx
	r.evalCtx = EvalCtx{
		Deps:         deps,
		Row:          row,
		Arena:        arena,
		Budget:       budget,
		Intermediate: intermediate,
		Charge:       intermediateCharge,
		Cancel:       cancel,
	}
	var err error
	checkCancel := cancel != nil
	for i := start; i < end; i++ {
		if checkCancel {
			if err = cancel.Checkpoint(i - start); err != nil {
				break
			}
		}
		write := i
		node := &r.Nodes[i]
		var value ScalarValue
		switch node.Kind {
		case NodeDependency:
			cell := deps.Cell(int(node.Dependency), row)
			exactNull := node.JSONStep && cell.Kind == qcell.KindNull && cell.Flag&CellMissing == 0
			value = ScalarValue{
				Cell:   cell,
				Direct: true,
				Exact:  exactNull,
			}
			value.Value = scalarFromResultCell(cell, arena)
			if exactNull && len(value.Value.Raw) == 0 {
				value.Value.Raw = jsonNullLiteral
			}
		case NodeScore:
			if r.Host == nil {
				err = fmt.Errorf("%w: SCORE() requires Host", ErrScalarType)
				break
			}
			value, err = r.Host.EvalScore(&r.evalCtx, node)
			if err != nil {
				break
			}
		case NodeFunc:
			value, err = r.evalFunc(node, arena, intermediate, intermediateCharge, cancel)
			if err != nil {
				break
			}
		case NodeLiteral:
			value.Value = node.Bound
		case NodeNull:
			value.Value = Scalar{Kind: KindNull}
		case NodeUnary:
			value, err = r.evalUnaryNode(node, arena, budget)
			if err != nil {
				break
			}
		case NodeBinary:
			value, err = r.evalBinaryNode(node, arena, budget, intermediate, intermediateCharge)
			if err != nil {
				break
			}
		case NodeCast:
			left := r.Values[node.Left]
			if node.Cast != sqlast.ScalarCastNumeric || !node.SQLType.IsInteger() {
				left.materializeInt(arena)
			}
			value, err = r.evalCast(node, left, arena, budget, intermediate, intermediateCharge)
			if err != nil {
				break
			}
		case NodeBoolean:
			value = r.Values[node.Left]
			if !value.isNull() && value.Value.Kind != KindBool {
				err = &ScalarTypeError{Pos: node.Pos, Operation: "Boolean predicate", Left: valueTypeOfScalar(value.Value), Right: TypeBool}
				break
			}
		case NodeConditional, NodeCase, NodePredicate:
			switch node.Kind {
			case NodeConditional:
				if r.Host == nil {
					err = fmt.Errorf("%w: conditional expression requires Host", ErrScalarType)
					break
				}
				value, err = r.Host.EvalConditional(&r.evalCtx, node)
			case NodeCase:
				value, err = r.evalCase(&r.evalCtx, node)
			default:
				var truth Tri
				truth, err = r.evalCasePredicate(&r.evalCtx, node.Left)
				if err == nil {
					switch truth {
					case TriTrue:
						value = ScalarValue{Value: Scalar{Kind: KindBool, BVal: true}}
					case TriFalse:
						value = ScalarValue{Value: Scalar{Kind: KindBool, BVal: false}}
					default:
						value = ScalarValue{Value: Scalar{Kind: KindNull}}
					}
				}
			}
			if err != nil {
				break
			}
			if node.Skip <= int32(i) || int(node.Skip) > end {
				err = fmt.Errorf("query: malformed Scalar program skip range")
				break
			}
			i = int(node.Skip) - 1
		case NodeSubquery:
			if r.Host == nil {
				err = fmt.Errorf("%w: scalar subquery requires Host", ErrScalarType)
				break
			}
			value, err = r.Host.EvalSubquery(&r.evalCtx, node)
			if err != nil {
				break
			}
		}
		if err != nil {
			break
		}
		r.Values[write] = value
	}
	r.evalCtx = prevCtx
	return err
}

func (r *State) evalUnaryNode(node *Node, arena *[]byte, budget *qcell.AggregateBudget) (ScalarValue, error) {
	left := r.Values[node.Left]
	if left.isNull() {
		return ScalarValue{Value: Scalar{Kind: KindNull}}, nil
	}
	if left.Value.Kind == KindString && r.Nodes[node.Left].IsInterval {
		if out, ok, err := evalIntervalUnary(arena, left.Value.SVal, node.Op == sqlast.ScalarNegative); ok {
			return ScalarValue{Value: out}, err
		}
	}
	if left.Value.Kind != KindNumber {
		return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: scalarOperationName(node.Op), Left: valueTypeOfScalar(left.Value), Right: TypeAny}
	}
	if node.SQLType.IsInteger() {
		v, err := node.evalIntegerNegate(left.Value)
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: v}}, err
	}
	if node.Op == sqlast.ScalarBitNot {
		a, ok := scalarInt64(left.Value)
		if !ok {
			return ScalarValue{}, &ScalarIntegerRangeError{Pos: node.Pos, Type: sqlast.SQLTypeInt8}
		}
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: ^a}}, nil
	}
	if node.Op == sqlast.ScalarPositive {
		return left, nil
	}
	if node.SQLType.IsFloat() || isNonFiniteFloat(left.Value) {
		f, ok := scalarFloat64(left.Value)
		if !ok {
			return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: scalarOperationName(node.Op), Left: valueTypeOfScalar(left.Value), Right: TypeAny}
		}
		return pgFloatTypedResult(arena, -f, node.SQLType == sqlast.SQLTypeFloat4), nil
	}
	if left.Value.IsInt && left.Value.IVal != math.MinInt64 {
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: -left.Value.IVal}}, nil
	}
	var leftBuf [24]byte
	start := len(*arena)
	var err error
	*arena, _, err = r.Decimal.binary(sqlScalarSubtract, zeroNumberBytes, scalarIntNum(left.Value, &leftBuf), node.Pos, *arena, budget)
	if err != nil {
		return ScalarValue{}, err
	}
	return ScalarValue{Value: classifyComputedNumber((*arena)[start:])}, nil
}

func (r *State) evalBinaryNode(
	node *Node, arena *[]byte, budget *qcell.AggregateBudget,
	intermediate *qcell.IntermediateBudget, intermediateCharge *int64,
) (ScalarValue, error) {
	left, right := r.Values[node.Left], r.Values[node.Right]
	if left.isNull() || right.isNull() {
		return ScalarValue{Value: Scalar{Kind: KindNull}}, nil
	}
	switch node.Op {
	case sqlast.ScalarSubscript:
		return evalScalarSubscript(left, right, arena)
	case sqlast.ScalarTSMatch:
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		return ScalarValue{}, fmt.Errorf("%w: @@ requires Host", ErrScalarType)
	case sqlast.ScalarOverlaps:
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		return r.evalScalarOverlaps(left, right)
	case sqlast.ScalarContains:
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		return r.evalScalarContains(left, right, arena)
	case sqlast.ScalarContainedBy:
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		return r.evalScalarContainedBy(left, right, arena)
	case sqlast.ScalarRangeNotExtendRight, sqlast.ScalarRangeNotExtendLeft, sqlast.ScalarRangeAdjacent:
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		if left.Value.Kind == KindString && right.Value.Kind == KindString {
			if v, handled := tryEvalDateRangeBool(node.Op, left.Value.SVal, right.Value.SVal); handled {
				return v, nil
			}
		}
		return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: scalarOperationName(node.Op), Left: valueTypeOfScalar(left.Value), Right: valueTypeOfScalar(right.Value)}
	case sqlast.ScalarConcat:
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		if left.Value.Kind == KindContainer || right.Value.Kind == KindContainer ||
			r.Nodes[node.Left].IsJSON || r.Nodes[node.Right].IsJSON ||
			(left.Exact && left.Value.Kind == KindNull) || (right.Exact && right.Value.Kind == KindNull) {
			return evalJSONBConcat(left, right, arena, intermediate, intermediateCharge)
		}
		if left.Value.Kind != KindString || right.Value.Kind != KindString {
			return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: "concatenation", Left: valueTypeOfScalar(left.Value), Right: valueTypeOfScalar(right.Value)}
		}
		need := saturatedBytes(int64(len(left.Value.SVal)), int64(len(right.Value.SVal)))
		if err := reserveScalarArena(intermediate, intermediateCharge, arena, need, "scalar concatenation workspace"); err != nil {
			return ScalarValue{}, err
		}
		growScalarArena(arena, int(need))
		start := len(*arena)
		*arena = append(*arena, left.Value.SVal...)
		*arena = append(*arena, right.Value.SVal...)
		return arenaStringValue(arena, start), nil
	}
	if node.Op.VectorDistance() {
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		return ScalarValue{}, fmt.Errorf("%w: vector operator requires Host", ErrScalarType)
	}
	if node.Op == sqlast.ScalarSubtract && left.Value.Kind == KindContainer {
		return evalJSONBDelete(node.Pos, left, right, arena, intermediate, intermediateCharge)
	}
	if (node.Op == sqlast.ScalarAdd || node.Op == sqlast.ScalarSubtract) &&
		left.Value.Kind == KindString && right.Value.Kind == KindString {
		if node.Left >= 0 && int(node.Left) < len(r.Nodes) && node.Right >= 0 && int(node.Right) < len(r.Nodes) {
			lt, rt := r.Nodes[node.Left].SQLType, r.Nodes[node.Right].SQLType
			if node.Op == sqlast.ScalarAdd && lt == sqlast.SQLTypeTime && rt == sqlast.SQLTypeTime {
				return ScalarValue{}, &timeOperatorError{
					pos:  node.Pos,
					code: "42725",
					msg:  "operator is not unique: time without time zone + time without time zone",
					hint: "Could not choose a best candidate operator. You might need to add explicit type casts.",
				}
			}
			if lt == sqlast.SQLTypeTimeTZ && rt == sqlast.SQLTypeTimeTZ {
				op := "+"
				if node.Op == sqlast.ScalarSubtract {
					op = "-"
				}
				return ScalarValue{}, &timeOperatorError{
					pos:  node.Pos,
					code: "42883",
					msg:  "operator does not exist: time with time zone " + op + " time with time zone",
					hint: "No operator matches the given name and argument types. You might need to add explicit type casts.",
				}
			}
		}
		if r.Nodes[node.Left].IsInterval && r.Nodes[node.Right].IsInterval {
			if out, ok, err := evalIntervalBinary(arena, left.Value.SVal, right.Value.SVal, node.Op == sqlast.ScalarSubtract); ok {
				return ScalarValue{Value: out}, err
			}
		}
		if out, ok := evalTimestampIntervalArith(arena, left.Value.SVal, right.Value.SVal, node.Op == sqlast.ScalarSubtract); ok {
			return ScalarValue{Value: out}, nil
		}
		if v, handled, err := tryEvalDateRangeArith(node.Op, left.Value.SVal, right.Value.SVal, arena); handled {
			return v, err
		}
	}
	if node.Op == sqlast.ScalarMultiply && left.Value.Kind == KindString && right.Value.Kind == KindString {
		if v, handled, err := tryEvalDateRangeArith(node.Op, left.Value.SVal, right.Value.SVal, arena); handled {
			return v, err
		}
	}
	if (node.Op == sqlast.ScalarShiftLeft || node.Op == sqlast.ScalarShiftRight) &&
		left.Value.Kind == KindString && right.Value.Kind == KindString {
		if v, handled := tryEvalDateRangeBool(node.Op, left.Value.SVal, right.Value.SVal); handled {
			return v, nil
		}
	}
	if node.Op == sqlast.ScalarMultiply {
		num, iv := left.Value, right.Value
		ivNode := r.Nodes[node.Right].IsInterval
		if left.Value.Kind == KindString && right.Value.Kind == KindNumber {
			num, iv, ivNode = right.Value, left.Value, r.Nodes[node.Left].IsInterval
		}
		if ivNode && num.Kind == KindNumber && iv.Kind == KindString {
			if factor, ok := scalarNumberToFloat64(num); ok {
				if out, scaled := evalIntervalScale(arena, iv.SVal, factor, false); scaled {
					return ScalarValue{Value: out}, nil
				}
			}
		}
	}
	if node.Op == sqlast.ScalarDivide && left.Value.Kind == KindString && right.Value.Kind == KindNumber && r.Nodes[node.Left].IsInterval {
		if factor, ok := scalarNumberToFloat64(right.Value); ok {
			if _, _, _, _, isInterval := parsePGInterval(left.Value.SVal); isInterval {
				if factor == 0 {
					return ScalarValue{}, &ScalarDivisionByZeroError{Pos: node.Pos}
				}
				if out, scaled := evalIntervalScale(arena, left.Value.SVal, factor, true); scaled {
					return ScalarValue{Value: out}, nil
				}
			}
		}
	}
	if node.Op == sqlast.ScalarModulo && left.Value.Kind == KindString && right.Value.Kind == KindString {
		if r.Host != nil {
			if out, ok, err := r.Host.EvalBinaryExt(r, node, left, right, arena); ok {
				return out, err
			}
		}
		return ScalarValue{}, fmt.Errorf("%w: trigram similarity operator requires Host", ErrScalarType)
	}
	if left.Value.Kind != KindNumber || right.Value.Kind != KindNumber {
		return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: scalarOperationName(node.Op), Left: valueTypeOfScalar(left.Value), Right: valueTypeOfScalar(right.Value)}
	}
	if node.SQLType.IsInteger() {
		v, err := node.evalIntegerBinary(left.Value, right.Value)
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: v}}, err
	}
	if isNonFiniteFloat(left.Value) || isNonFiniteFloat(right.Value) ||
		(node.SQLType.IsFloat() && (node.Op == sqlast.ScalarAdd || node.Op == sqlast.ScalarSubtract ||
			node.Op == sqlast.ScalarMultiply || node.Op == sqlast.ScalarDivide)) {
		return evalFloatBinary(node, left.Value, right.Value, arena)
	}
	if left.Value.IsInt && right.Value.IsInt {
		if fast, ok := evalInt64Binary(node.Op, left.Value.IVal, right.Value.IVal); ok {
			return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: fast}}, nil
		}
	}
	op, ok := decimalOperation(node.Op)
	if !ok {
		return ScalarValue{}, fmt.Errorf("query: invalid Scalar operation %d", node.Op)
	}
	var leftBuf, rightBuf [24]byte
	start := len(*arena)
	var err error
	*arena, _, err = r.Decimal.binary(op, scalarIntNum(left.Value, &leftBuf), scalarIntNum(right.Value, &rightBuf), node.Pos, *arena, budget)
	if err != nil {
		return ScalarValue{}, err
	}
	return ScalarValue{Value: classifyComputedNumber((*arena)[start:])}, nil
}

func scalarFloat64(v Scalar) (float64, bool) {
	if v.Kind != KindNumber {
		return 0, false
	}
	if v.IsInt {
		return float64(v.IVal), true
	}
	f, err := strconv.ParseFloat(byteview.String(v.Num), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func isNonFiniteFloat(v Scalar) bool {
	if v.Kind != KindNumber || v.IsInt || len(v.Num) == 0 {
		return false
	}
	c := v.Num[0]
	return c == 'N' || c == 'n' || c == 'I' || c == 'i' || (c == '-' && len(v.Num) > 1 && (v.Num[1] == 'I' || v.Num[1] == 'i'))
}

func evalFloatBinary(node *Node, left, right Scalar, arena *[]byte) (ScalarValue, error) {
	a, okA := scalarFloat64(left)
	b, okB := scalarFloat64(right)
	if !okA || !okB {
		return ScalarValue{}, &ScalarTypeError{Pos: node.Pos, Operation: scalarOperationName(node.Op), Left: valueTypeOfScalar(left), Right: valueTypeOfScalar(right)}
	}
	var res float64
	switch node.Op {
	case sqlast.ScalarAdd:
		res = a + b
	case sqlast.ScalarSubtract:
		res = a - b
	case sqlast.ScalarMultiply:
		res = a * b
	case sqlast.ScalarDivide:
		if b == 0 && !math.IsNaN(a) {
			return ScalarValue{}, &ScalarDivisionByZeroError{Pos: node.Pos}
		}
		res = a / b
	default:
		return ScalarValue{}, fmt.Errorf("query: invalid float operation %d", node.Op)
	}
	if node.SQLType == sqlast.SQLTypeFloat4 {
		if math.IsInf(float64(float32(res)), 0) && !math.IsInf(a, 0) && !math.IsInf(b, 0) {
			return ScalarValue{}, ErrFloat8Overflow
		}
		return pgFloatTypedResult(arena, res, true), nil
	}
	if math.IsInf(res, 0) && !math.IsInf(a, 0) && !math.IsInf(b, 0) {
		return ScalarValue{}, ErrFloat8Overflow
	}
	return pgFloatTypedResult(arena, res, false), nil
}

func evalInt64Binary(op sqlast.ScalarOp, a, b int64) (int64, bool) {
	switch op {
	case sqlast.ScalarAdd:
		return checkedAddInt64(a, b)
	case sqlast.ScalarSubtract:
		return checkedSubInt64(a, b)
	case sqlast.ScalarMultiply:
		return checkedMulInt64(a, b)
	case sqlast.ScalarShiftLeft:
		return evalIntShiftLeft(a, b, sqlast.SQLTypeInt8), true
	case sqlast.ScalarShiftRight:
		return evalIntShiftRight(a, b, sqlast.SQLTypeInt8), true
	case sqlast.ScalarBitAnd:
		return a & b, true
	case sqlast.ScalarBitOr:
		return a | b, true
	case sqlast.ScalarBitXor:
		return a ^ b, true
	default:
		return 0, false
	}
}

func scalarIntNum(v Scalar, buf *[24]byte) []byte {
	if len(v.Num) == 0 && v.IsInt {
		return strconv.AppendInt(buf[:0], v.IVal, 10)
	}
	return v.Num
}

func (v *ScalarValue) materializeInt(arena *[]byte) {
	if v.Value.Kind == KindNumber && v.Value.IsInt && len(v.Value.Num) == 0 {
		start := len(*arena)
		*arena = strconv.AppendInt(*arena, v.Value.IVal, 10)
		raw := (*arena)[start:len(*arena):len(*arena)]
		v.Value.Num = raw
		v.Value.Raw = raw
	}
}

func decimalOperation(op sqlast.ScalarOp) (ArithmeticOp, bool) {
	switch op {
	case sqlast.ScalarAdd:
		return sqlScalarAdd, true
	case sqlast.ScalarSubtract:
		return sqlScalarSubtract, true
	case sqlast.ScalarMultiply:
		return sqlScalarMultiply, true
	case sqlast.ScalarDivide:
		return sqlScalarDivide, true
	case sqlast.ScalarModulo:
		return sqlScalarModulo, true
	default:
		return 0, false
	}
}

func scalarOperationName(op sqlast.ScalarOp) string {
	switch op {
	case sqlast.ScalarAdd:
		return "addition"
	case sqlast.ScalarSubtract:
		return "subtraction"
	case sqlast.ScalarMultiply:
		return "multiplication"
	case sqlast.ScalarDivide:
		return "division"
	case sqlast.ScalarModulo:
		return "modulo"
	case sqlast.ScalarShiftLeft:
		return "bitwise shift left"
	case sqlast.ScalarShiftRight:
		return "bitwise shift right"
	case sqlast.ScalarBitAnd:
		return "bitwise and"
	case sqlast.ScalarBitOr:
		return "bitwise or"
	case sqlast.ScalarBitXor:
		return "bitwise xor"
	case sqlast.ScalarBitNot:
		return "bitwise not"
	case sqlast.ScalarConcat:
		return "concatenation"
	case sqlast.ScalarSubscript:
		return "array subscript"
	case sqlast.ScalarTSMatch:
		return "text search match"
	case sqlast.ScalarOverlaps:
		return "overlaps"
	case sqlast.ScalarContains:
		return "contains"
	case sqlast.ScalarContainedBy:
		return "contained by"
	case sqlast.ScalarRangeNotExtendRight:
		return "does not extend to the right of"
	case sqlast.ScalarRangeNotExtendLeft:
		return "does not extend to the left of"
	case sqlast.ScalarRangeAdjacent:
		return "is adjacent to"
	case sqlast.ScalarPositive:
		return "unary plus"
	default:
		return "unary minus"
	}
}

func scalarFromResultCell(cell Cell, scratch *[]byte) Scalar {
	switch cell.Kind {
	case qcell.KindNull:
		return Scalar{Kind: KindNull, Raw: cell.Raw}
	case qcell.KindBool:
		return Scalar{Kind: KindBool, BVal: cell.Bool, Raw: cell.Raw}
	case qcell.KindNumber:
		out := Scalar{Kind: KindNumber, Num: cell.Raw, Raw: cell.Raw}
		if cell.IsInt {
			out.IsInt = true
			out.IVal = cell.Int
			var buf [24]byte
			if len(out.Num) == 0 {
				*scratch = append(*scratch, strconv.AppendInt(buf[:0], out.IVal, 10)...)
				out.Num = (*scratch)[len(*scratch)-len(strconv.AppendInt(buf[:0], out.IVal, 10)):]
				out.Raw = out.Num
			}
		}
		return out
	case qcell.KindString:
		return Scalar{Kind: KindString, SVal: cell.Text, Raw: cell.Raw}
	default:
		return Scalar{Kind: KindContainer, Raw: cell.Raw}
	}
}

func classifyComputedNumber(raw []byte) Scalar {
	value := Scalar{Kind: KindNumber, Num: raw, Raw: raw}
	if len(raw) != 0 && raw[0] != '+' {
		if integer, ok := parseASCIIInt64(raw); ok {
			value.IsInt, value.IVal = true, integer
		}
	}
	return value
}

func valueTypeOfScalar(value Scalar) ValueType {
	switch value.Kind {
	case KindNull:
		return TypeNull
	case KindBool:
		return TypeBool
	case KindNumber:
		return TypeNumber
	case KindString:
		return TypeString
	default:
		return TypeJSON
	}
}

func scalarValueTypeName(value ValueType) string {
	switch value {
	case TypeNull:
		return "NULL"
	case TypeBool:
		return "boolean"
	case TypeNumber:
		return "number"
	case TypeString:
		return "string"
	case TypeJSON:
		return "JSON container"
	default:
		return "dynamic value"
	}
}

func (r *State) evalArrayQuantNode(node *Predicate, left Scalar) Tri {
	if r.Host != nil {
		return r.Host.EvalArrayQuant(r, node, left)
	}
	return TriUnknown
}

func (r *State) evalPredicate(index int32) Tri {
	node := &r.Predicates[index]
	var out Tri
	switch node.Kind {
	case sqlast.ExprAnd, sqlast.ExprOr:
		shortCircuit := TriFalse
		out = TriTrue
		if node.Kind == sqlast.ExprOr {
			shortCircuit, out = TriTrue, TriFalse
		}
		for _, kid := range node.Kids {
			value := r.evalPredicate(kid)
			if value == shortCircuit {
				out = shortCircuit
				break
			}
			if value == TriUnknown {
				out = TriUnknown
			}
		}
	case sqlast.ExprNot:
		out = notTri(r.evalPredicate(node.Kids[0]))
	case sqlast.ExprScalarIsNull:
		out = boolTri(r.Values[node.Left].isNull())
	case sqlast.ExprScalarTruth:
		lv := r.Values[node.Left]
		if lv.isNull() {
			out = TriUnknown
		} else {
			out = boolTri(lv.Value.Kind == KindBool && lv.Value.BVal)
		}
	case sqlast.ExprArrayQuant:
		out = r.evalArrayQuantNode(node, r.Values[node.Left].Value)
	case sqlast.ExprLike:
		lv, rv := r.Values[node.Left], r.Values[node.Right]
		if lv.isNull() || rv.isNull() {
			out = TriUnknown
		} else if rv.Value.Kind != KindString || validateLikePattern(rv.Value.SVal) != nil {
			out = TriFalse
		} else {
			out = boolTri(lv.Value.Kind == KindString && likeMatch(rv.Value.SVal, lv.Value.SVal, node.Insensitive))
		}
	default:
		lv, rv := r.Values[node.Left], r.Values[node.Right]
		if lv.isNull() || rv.isNull() {
			out = TriUnknown
		} else if node.Sem != SemanticDefault {
			out = boolTri(acceptSign(compareSemantic(node.Sem, jsonbScalarValue(lv), jsonbScalarValue(rv)), Op(node.Op)))
		} else if lv.Value.Kind == KindNumber && rv.Value.Kind == KindNumber && lv.Value.IsInt && rv.Value.IsInt {
			var sign int
			if lv.Value.IVal < rv.Value.IVal {
				sign = -1
			} else if lv.Value.IVal > rv.Value.IVal {
				sign = 1
			}
			out = boolTri(acceptSign(sign, Op(node.Op)))
		} else {
			out = boolTri(acceptSign(compareScalarSQL(lv.Value, rv.Value), Op(node.Op)))
		}
	}
	if node.Negated {
		return notTri(out)
	}
	return out
}

func (r *State) keep() bool {
	for _, root := range r.PredRoots {
		if root < 0 {
			break
		}
		if r.evalPredicate(root) != TriTrue {
			return false
		}
	}
	return true
}

func (r *State) keepHaving() bool {
	having := false
	for _, root := range r.PredRoots {
		if root < 0 {
			having = true
			continue
		}
		if having && r.evalPredicate(root) != TriTrue {
			return false
		}
	}
	return true
}

func (r *State) resultCell(value ScalarValue, arena *[]byte) Cell {
	if value.Direct {
		return value.Cell
	}
	if value.Exact {
		cell := value.Cell
		if len(cell.Raw) > 0 && arena != nil {
			start := len(*arena)
			*arena = append(*arena, cell.Raw...)
			cell.Raw = (*arena)[start:len(*arena):len(*arena)]
		}
		return cell
	}
	v := value.Value
	switch v.Kind {
	case KindNull:
		return qcell.NullCell()
	case KindBool:
		return qcell.BoolCell(v.BVal)
	case KindNumber:
		if v.IsInt {
			c := qcell.IntCell(v.IVal)
			c.Raw = v.Num
			return c
		}
		num := v.Num
		if len(num) > 0 && arena != nil {
			start := len(*arena)
			*arena = append(*arena, num...)
			num = (*arena)[start:len(*arena):len(*arena)]
		}
		c := qcell.NumberCell(num)
		if f, ok := v.float64OfNumber(); ok {
			c.Word = math.Float64bits(f)
		}
		return c
	case KindString:
		sv := v.SVal
		if len(sv) > 0 && arena != nil {
			start := len(*arena)
			*arena = append(*arena, sv...)
			sv = byteview.String((*arena)[start:len(*arena):len(*arena)])
		}
		return qcell.TextCell(sv)
	default:
		raw := v.Raw
		if len(raw) > 0 && arena != nil {
			start := len(*arena)
			*arena = append(*arena, raw...)
			raw = (*arena)[start:len(*arena):len(*arena)]
		}
		return qcell.RawCell(qcell.KindContainer, raw)
	}
}

type timeOperatorError struct {
	pos  int
	code string
	msg  string
	hint string
}

func (e *timeOperatorError) Error() string    { return e.msg }
func (e *timeOperatorError) SQLState() string { return e.code }
func (e *timeOperatorError) SQLHint() string  { return e.hint }
func (e *timeOperatorError) Position() int    { return e.pos }
