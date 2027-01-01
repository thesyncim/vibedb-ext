package sqlscalar

import (
	"fmt"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibejson/document"
	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibemem/memlife"
)

func (r *State) evalCase(ctx *EvalCtx, node *Node) (ScalarValue, error) {
	program := &r.Cases[node.CaseIndex]
	var selector ScalarValue
	if program.Simple {
		if err := r.evalCaseRange(ctx, program.Selector); err != nil {
			return ScalarValue{}, err
		}
		selector = r.Values[program.Selector.Root]
		if program.Sem != SemanticJSONB {
			if err := validateScalarCaseComparisonValue(
				selector, program.SelectorDom, program.SimpleDom,
				program.SelectorPos,
			); err != nil {
				return ScalarValue{}, err
			}
		}
	}
	arms := r.CaseArms[program.ArmStart : program.ArmStart+program.ArmCount]
	for i := range arms {
		if err := ctx.Cancel.Checkpoint(i); err != nil {
			return ScalarValue{}, err
		}
		arm := &arms[i]
		matched := false
		if program.Simple {
			if err := r.evalCaseRange(ctx, arm.Match); err != nil {
				return ScalarValue{}, err
			}
			var err error
			matched, err = scalarCaseEqualSemantic(
				program.Sem,
				selector, program.SelectorDom, r.Values[arm.Match.Root],
				arm.MatchDom, program.SimpleDom, arm.MatchPos,
			)
			if err != nil {
				return ScalarValue{}, err
			}
		} else {
			truth, err := r.evalCasePredicate(ctx, arm.Condition)
			if err != nil {
				return ScalarValue{}, err
			}
			matched = truth == TriTrue
		}
		if !matched {
			continue
		}
		if err := r.evalCaseRange(ctx, arm.Result); err != nil {
			return ScalarValue{}, err
		}
		return validateScalarCaseResult(
			r.Values[arm.Result.Root], arm.ResultDom, program.Domain, arm.ResultPos,
		)
	}
	if program.Fallback.Root < 0 {
		return ScalarValue{Value: Scalar{Kind: KindNull}}, nil
	}
	if err := r.evalCaseRange(ctx, program.Fallback); err != nil {
		return ScalarValue{}, err
	}
	return validateScalarCaseResult(
		r.Values[program.Fallback.Root], program.FallbackDom, program.Domain, program.FallbackPos,
	)
}

func (r *State) evalCaseRange(ctx *EvalCtx, program CaseRange) error {
	if program.Start < 0 || program.End < program.Start ||
		program.Root < program.Start || program.Root >= program.End {
		return fmt.Errorf("query: malformed Scalar CASE branch range")
	}
	return r.evalNodes(ctx.Deps, ctx.Row, int(program.Start), int(program.End), ctx.Arena,
		ctx.Budget, ctx.Intermediate, ctx.Charge, ctx.Cancel)
}

func (r *State) evalCasePredicate(ctx *EvalCtx, index int32) (Tri, error) {
	node := &r.Predicates[index]
	switch node.Kind {
	case sqlast.ExprAnd, sqlast.ExprOr:
		shortCircuit, out := TriFalse, TriTrue
		if node.Kind == sqlast.ExprOr {
			shortCircuit, out = TriTrue, TriFalse
		}
		for i, kid := range node.Kids {
			if err := ctx.Cancel.Checkpoint(i); err != nil {
				return TriFalse, err
			}
			value, err := r.evalCasePredicate(ctx, kid)
			if err != nil {
				return TriFalse, err
			}
			if value == shortCircuit {
				return shortCircuit, nil
			}
			if value == TriUnknown {
				out = TriUnknown
			}
		}
		return out, nil
	case sqlast.ExprNot:
		value, err := r.evalCasePredicate(ctx, node.Kids[0])
		return notTri(value), err
	case sqlast.ExprConstant:
		return boolTri(node.Left != 0), nil
	}

	program := CaseRange{Start: node.Start, End: node.End, Root: node.Left}
	if err := r.evalCaseRange(ctx, program); err != nil {
		return TriFalse, err
	}
	arena := ctx.Arena
	left := r.Values[node.Left]
	var value Tri
	switch node.Kind {
	case sqlast.ExprIsNull, sqlast.ExprScalarIsNull:
		value = boolTri(left.isNull())
	case sqlast.ExprIsMissing:
		value = boolTri(left.Direct && left.Cell.Flag == CellMissing)
	case sqlast.ExprIn:
		if left.isNull() {
			if len(node.Kids) == 0 {
				value = TriFalse
			} else {
				value = TriUnknown
			}
		} else {
			hasNull, matched := false, false
			for _, kid := range node.Kids {
				right := r.Values[kid]
				if right.isNull() {
					hasNull = true
					continue
				}
				cmp, err := r.compareCaseOperand(node, left, right, kid)
				if err != nil {
					return TriFalse, err
				}
				if cmp == 0 {
					matched = true
					break
				}
			}
			switch {
			case matched:
				value = TriTrue
			case hasNull:
				value = TriUnknown
			default:
				value = TriFalse
			}
		}
	case sqlast.ExprBetween:
		ge, err := r.evalCaseBound(node, left, node.Kids[0], false)
		if err != nil {
			return TriFalse, err
		}
		le, err := r.evalCaseBound(node, left, node.Kids[1], true)
		if err != nil {
			return TriFalse, err
		}
		switch {
		case ge == TriFalse || le == TriFalse:
			value = TriFalse
		case ge == TriTrue && le == TriTrue:
			value = TriTrue
		default:
			value = TriUnknown
		}
	case sqlast.ExprLike, sqlast.ExprRegex:
		right := r.Values[node.Right]
		if left.isNull() || right.isNull() {
			value = TriUnknown
			break
		}
		opName := "LIKE pattern"
		if node.Kind == sqlast.ExprRegex {
			opName = "regular-expression pattern"
		}
		if right.Value.Kind != KindString {
			return TriFalse, &ScalarTypeError{Pos: node.Pos, Operation: opName, Left: valueTypeOfScalar(right.Value), Right: TypeString}
		}
		if node.Kind == sqlast.ExprLike {
			if err := validateLikePattern(right.Value.SVal); err != nil {
				return TriFalse, fmt.Errorf("query: invalid LIKE pattern: %w", err)
			}
			value = boolTri(left.Value.Kind == KindString && likeMatch(right.Value.SVal, left.Value.SVal, node.Insensitive))
		} else {
			re, err := cachedPGRegexp(right.Value.SVal, regexFlags(node.Insensitive))
			if err != nil {
				return TriFalse, fmt.Errorf("query: invalid regex pattern: %w", err)
			}
			value = boolTri(left.Value.Kind == KindString && re.MatchString(left.Value.SVal))
		}
	case sqlast.ExprContains:
		var needleRaw []byte
		var needleNull bool
		if len(node.Kids) > 0 {
			start := len(*arena)
			*arena = append(*arena, '[')
			for idx, kid := range node.Kids {
				if idx > 0 {
					*arena = append(*arena, ',')
				}
				kv := r.Values[kid].Value
				switch kv.Kind {
				case KindNull:
					*arena = append(*arena, "null"...)
				case KindBool:
					if kv.BVal {
						*arena = append(*arena, "true"...)
					} else {
						*arena = append(*arena, "false"...)
					}
				case KindNumber:
					var numBuf [24]byte
					*arena = append(*arena, scalarIntNum(kv, &numBuf)...)
				case KindString:
					*arena = appendJSONString(*arena, kv.SVal)
				default:
					*arena = append(*arena, kv.Raw...)
				}
			}
			*arena = append(*arena, ']')
			needleRaw = (*arena)[start:]
		} else {
			right := r.Values[node.Right]
			if right.isNull() {
				needleNull = true
			} else if right.Value.Kind == KindNull {
				needleRaw = jsonbScalarValue(right).Raw
			} else if right.Value.Kind != KindString {
				return TriFalse, &ScalarTypeError{
					Pos: node.Pos, Operation: "'@>' operand",
					Left: valueTypeOfScalar(right.Value), Right: TypeString,
				}
			} else {
				needleRaw = byteview.Bytes(right.Value.SVal)
			}
		}
		if needleNull || left.isNull() {
			value = TriUnknown
		} else {
			raw := left.Value.Raw
			if len(raw) == 0 && left.Direct && left.Cell.Flag != CellMissing {
				raw = left.Cell.Raw
			}
			if len(raw) == 0 && left.Exact && left.Value.Kind == KindNull {
				raw = jsonNullLiteral
			} else if len(raw) == 0 && !left.isNull() {
				start := len(*arena)
				*arena = left.Cell.AppendJSON(*arena)
				raw = (*arena)[start:]
			}
			if len(raw) == 0 {
				value = TriFalse
			} else {
				tapes := scalarJSONTapePool.Get()
				needle, err := buildPooledJSONIndex(&tapes.needle, needleRaw)
				if err != nil {
					scalarJSONTapePool.Put(tapes)
					return TriFalse, fmt.Errorf("query: Contains literal: %w", err)
				}
				haystack, err := buildPooledJSONIndex(&tapes.haystack, raw)
				if err != nil {
					value = TriFalse
				} else {
					value = boolTri(haystack.Root().Contains(needle.Root()))
				}
				scalarJSONTapePool.Put(tapes)
			}
		}
	case sqlast.ExprArrayQuant:
		value = r.evalArrayQuantNode(node, left.Value)
	case sqlast.ExprJSONExists:
		if left.isNull() {
			value = TriUnknown
		} else {
			raw := left.Value.Raw
			if left.Value.Kind == KindString {
				raw = byteview.Bytes(left.Value.SVal)
			} else if len(raw) == 0 && left.Exact && left.Value.Kind == KindNull {
				raw = jsonNullLiteral
			}
			var keysBuf [4]Scalar
			keys, unknown, err := r.evalCaseJSONKeys(node, keysBuf[:0])
			if err != nil {
				return TriFalse, err
			}
			if unknown {
				value = TriUnknown
			} else if len(raw) == 0 {
				value = TriFalse
			} else {
				tapes := scalarJSONTapePool.Get()
				idx, err := buildPooledJSONIndex(&tapes.haystack, raw)
				if err != nil {
					value = TriFalse
				} else {
					value = boolTri(evalJSONKeyExists(idx.Root(), keys, node.Insensitive))
				}
				scalarJSONTapePool.Put(tapes)
			}
		}
	case sqlast.ExprScalarTruth:
		if left.isNull() {
			value = TriUnknown
		} else if left.Value.Kind != KindBool {
			return TriFalse, &ScalarTypeError{
				Pos: node.Pos, Operation: "CASE WHEN condition",
				Left: valueTypeOfScalar(left.Value), Right: TypeBool,
			}
		} else {
			value = boolTri(left.Value.BVal)
		}
	default:
		right := r.Values[node.Right]
		if left.isNull() || right.isNull() {
			value = TriUnknown
		} else if node.PathCompare {
			var err error
			if r.Host == nil {
				return TriUnknown, fmt.Errorf("%w: path comparison requires Host", ErrScalarType)
			}
			value, err = r.Host.CompareSQLPathScalarsSemantic(
				node.Sem, node.Pos, jsonbScalarValue(left), Op(node.Op), jsonbScalarValue(right),
			)
			if err != nil {
				return TriFalse, err
			}
		} else if node.Sem == SemanticJSONB {
			value = boolTri(acceptSign(compareJSONBScalars(jsonbScalarValue(left), jsonbScalarValue(right)), Op(node.Op)))
		} else if err := scalarCaseComparable(
			left, node.LeftDom, right, node.RightDom, node.Pos,
		); err != nil {
			return TriFalse, err
		} else {
			value = boolTri(acceptSign(compareSemanticSQL(node.Sem, left.Value, right.Value), Op(node.Op)))
		}
	}
	if node.Negated {
		value = notTri(value)
	}
	return value, nil
}

func (r *State) evalCaseJSONKeys(node *Predicate, dst []Scalar) ([]Scalar, bool, error) {
	if len(node.Kids) == 0 {
		kv := r.Values[node.Right]
		if kv.isNull() {
			return nil, true, nil
		}
		if kv.Value.Kind != KindString {
			return nil, false, &ScalarTypeError{Pos: node.Pos, Operation: "JSONB key existence", Left: valueTypeOfScalar(kv.Value), Right: TypeString}
		}
		return append(dst, kv.Value), false, nil
	}
	for _, kid := range node.Kids {
		kv := r.Values[kid]
		if kv.isNull() {
			return nil, true, nil
		}
		if kv.Value.Kind != KindString {
			return nil, false, &ScalarTypeError{Pos: node.Pos, Operation: "JSONB key existence", Left: valueTypeOfScalar(kv.Value), Right: TypeString}
		}
		dst = append(dst, kv.Value)
	}
	return dst, false, nil
}

func (r *State) compareCaseOperand(node *Predicate, left, right ScalarValue, rightIdx int32) (int, error) {
	if node.Sem != SemanticJSONB {
		if err := scalarCaseComparable(left, node.LeftDom, right, CaseDomainAny, node.Pos); err != nil {
			return 0, err
		}
	}
	return compareSemantic(node.Sem, jsonbScalarValue(left), jsonbScalarValue(right)), nil
}

func (r *State) evalCaseBound(node *Predicate, left ScalarValue, boundIdx int32, upper bool) (Tri, error) {
	bound := r.Values[boundIdx]
	if left.isNull() || bound.isNull() {
		return TriUnknown, nil
	}
	cmp, err := r.compareCaseOperand(node, left, bound, boundIdx)
	if err != nil {
		return TriFalse, err
	}
	if upper {
		return boolTri(cmp <= 0), nil
	}
	return boolTri(cmp >= 0), nil
}

func scalarCaseEqualSemantic(
	sem SemanticOrder,
	left ScalarValue,
	leftDomain CaseDomain,
	right ScalarValue,
	rightDomain CaseDomain,
	expected CaseDomain,
	pos int,
) (bool, error) {
	if left.isNull() || right.isNull() {
		return false, nil
	}
	if sem == SemanticJSONB {
		return compareJSONBScalars(jsonbScalarValue(left), jsonbScalarValue(right)) == 0, nil
	}
	if err := validateScalarCaseComparisonValue(
		right, rightDomain, expected, pos,
	); err != nil {
		return false, err
	}
	if err := scalarCaseComparable(left, leftDomain, right, rightDomain, pos); err != nil {
		return false, err
	}
	return compareSemanticSQL(sem, left.Value, right.Value) == 0, nil
}

func checkScalarCaseDomain(
	value ScalarValue,
	actual, expected CaseDomain,
	op string,
	pos int,
) error {
	if value.isNull() || expected == CaseDomainAny || expected == CaseDomainNull {
		return nil
	}
	if actual == CaseDomainAny {
		actual = scalarValDomain(value)
	}
	if actual == expected {
		return nil
	}
	return &ScalarTypeError{
		Pos: pos, Operation: op,
		Left: actual.valueType(), Right: expected.valueType(),
	}
}

func validateScalarCaseComparisonValue(
	value ScalarValue,
	actual, expected CaseDomain,
	pos int,
) error {
	return checkScalarCaseDomain(value, actual, expected, "CASE comparison", pos)
}

func scalarCaseComparable(
	left ScalarValue,
	leftDomain CaseDomain,
	right ScalarValue,
	rightDomain CaseDomain,
	pos int,
) error {
	liveLeft, liveRight := leftDomain, rightDomain
	if liveLeft == CaseDomainAny {
		liveLeft = scalarValDomain(left)
	}
	if liveRight == CaseDomainAny {
		liveRight = scalarValDomain(right)
	}
	if liveLeft == liveRight {
		return nil
	}
	return &ScalarTypeError{
		Pos: pos, Operation: "CASE comparison",
		Left: liveLeft.valueType(), Right: liveRight.valueType(),
	}
}

func validateScalarCaseResult(
	value ScalarValue,
	actual, expected CaseDomain,
	pos int,
) (ScalarValue, error) {
	if err := checkScalarCaseDomain(value, actual, expected, "CASE result", pos); err != nil {
		return ScalarValue{}, err
	}
	return value, nil
}

type scalarJSONTapes struct {
	haystack []vibejson.IndexEntry
	needle   []vibejson.IndexEntry
}

var scalarJSONTapePool = memlife.NewPool(nil, func(t *scalarJSONTapes) bool {
	// Index entries are offsets into the input, with no borrowed pointers.
	t.haystack = memlife.ReuseCap(t.haystack, 4096)
	t.needle = memlife.ReuseCap(t.needle, 4096)
	return true
})

func buildPooledJSONIndex(buf *[]vibejson.IndexEntry, src []byte) (vibejson.Index, error) {
	need := max(len(src)/8+8, 1)
	limit := len(src) + 2
	for {
		if cap(*buf) < need {
			*buf = make([]vibejson.IndexEntry, need)
		}
		idx, err := vibejson.BuildIndex(src, (*buf)[:cap(*buf)])
		if err != document.ErrIndexFull || cap(*buf) >= limit {
			return idx, err
		}
		next := cap(*buf) * 2
		if next < need || next > limit {
			next = limit
		}
		need = next
	}
}

func jsonbScalarValue(v ScalarValue) Scalar {
	s := v.Value
	if v.Exact && s.Kind == KindNull && len(s.Raw) == 0 {
		s.Raw = jsonNullLiteral
	}
	return s
}

func scalarValDomain(value ScalarValue) CaseDomain {
	if value.Exact && value.Value.Kind == KindNull {
		return CaseDomainJSON
	}
	return scalarValueDomain(value.Value)
}

func scalarValueDomain(value Scalar) CaseDomain {
	switch value.Kind {
	case KindNull:
		return CaseDomainNull
	case KindBool:
		return CaseDomainBool
	case KindNumber:
		return CaseDomainNumber
	case KindString:
		return CaseDomainString
	default:
		return CaseDomainJSON
	}
}

func (d CaseDomain) valueType() ValueType {
	switch d {
	case CaseDomainNull:
		return TypeNull
	case CaseDomainBool:
		return TypeBool
	case CaseDomainNumber:
		return TypeNumber
	case CaseDomainString:
		return TypeString
	case CaseDomainJSON:
		return TypeJSON
	default:
		return TypeAny
	}
}
