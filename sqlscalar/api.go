package sqlscalar

import (
	"regexp"
	"time"

	"github.com/thesyncim/vibedb-ext/qcell"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

// EvalNodes evaluates postorder nodes [start, end) for the given row, reusing
// s.Values and arena.
func (s *State) EvalNodes(
	deps DependencySource,
	row, start, end int,
	arena *[]byte,
	budget *qcell.AggregateBudget,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	cancel *qcell.CancelFlag,
) error {
	return s.evalNodes(deps, row, start, end, arena, budget, intermediate, charge, cancel)
}

// EvalFunc evaluates a compiled NodeFunc node.
func (s *State) EvalFunc(
	node *Node,
	arena *[]byte,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	cancel *qcell.CancelFlag,
) (ScalarValue, error) {
	return s.evalFunc(node, arena, intermediate, charge, cancel)
}

// EvalCast evaluates a compiled NodeCast node on left.
func (s *State) EvalCast(
	node *Node,
	left ScalarValue,
	arena *[]byte,
	budget *qcell.AggregateBudget,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) (ScalarValue, error) {
	return s.evalCast(node, left, arena, budget, intermediate, charge)
}

// EvalUnary evaluates a compiled NodeUnary node.
func (s *State) EvalUnary(node *Node, arena *[]byte, budget *qcell.AggregateBudget) (ScalarValue, error) {
	return s.evalUnaryNode(node, arena, budget)
}

// EvalBinary evaluates a compiled NodeBinary node.
func (s *State) EvalBinary(
	node *Node,
	arena *[]byte,
	budget *qcell.AggregateBudget,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
) (ScalarValue, error) {
	return s.evalBinaryNode(node, arena, budget, intermediate, charge)
}

// EvalCase evaluates a compiled NodeCase node.
func (s *State) EvalCase(ctx *EvalCtx, node *Node) (ScalarValue, error) {
	return s.evalCase(ctx, node)
}

// EvalCasePredicate evaluates a compiled CASE predicate root.
func (s *State) EvalCasePredicate(ctx *EvalCtx, index int32) (Tri, error) {
	return s.evalCasePredicate(ctx, index)
}

// EvalPredicate evaluates a compiled boolean predicate root.
func (s *State) EvalPredicate(index int32) Tri {
	return s.evalPredicate(index)
}

// ResultCell converts a ScalarValue into a qcell.Cell copying arena-borrowed
// slices into arena when provided.
func (s *State) ResultCell(value ScalarValue, arena *[]byte) Cell {
	return s.resultCell(value, arena)
}

// CastScalarInteger casts left to node.SQLType with exact range checking.
func (s *State) CastScalarInteger(node *Node, left ScalarValue, source sqlast.SQLType) (ScalarValue, error) {
	return s.castScalarInteger(node, left, source)
}

// Regexp returns the underlying compiled RE2 regexp.
func (cr *CompiledPGRegexp) Regexp() *regexp.Regexp {
	if cr == nil {
		return nil
	}
	return cr.re
}

// Count counts non-overlapping matches in src with optional cancellation.
func (cr *CompiledPGRegexp) Count(src string, cancel *qcell.CancelFlag) (int64, error) {
	return cr.count(src, cancel)
}

// AppendRegexpReplace replaces the first or all matches of cr in src with repl.
func AppendRegexpReplace(
	arena *[]byte,
	cr *CompiledPGRegexp,
	src, repl string,
	global bool,
	intermediate *qcell.IntermediateBudget,
	charge *int64,
	cancel *qcell.CancelFlag,
) (string, error) {
	return appendRegexpReplace(arena, cr, src, repl, global, intermediate, charge, cancel)
}

// String helpers.
func AppendLower(arena *[]byte, s string, intermediate *qcell.IntermediateBudget, charge *int64) (string, error) {
	return appendLower(arena, s, intermediate, charge)
}
func AppendUpper(arena *[]byte, s string, intermediate *qcell.IntermediateBudget, charge *int64) (string, error) {
	return appendUpper(arena, s, intermediate, charge)
}
func AppendReplaceAll(arena *[]byte, s, oldS, newS string, intermediate *qcell.IntermediateBudget, charge *int64, cancel *qcell.CancelFlag) (string, error) {
	return appendReplaceAll(arena, s, oldS, newS, intermediate, charge, cancel)
}
func AppendReverse(arena *[]byte, s string, intermediate *qcell.IntermediateBudget, charge *int64) (string, error) {
	return appendReverse(arena, s, intermediate, charge)
}
func AppendPad(arena *[]byte, s string, n int, fill string, leftPad bool, intermediate *qcell.IntermediateBudget, charge *int64) (string, error) {
	return appendPad(arena, s, n, fill, leftPad, intermediate, charge)
}
func AppendInitcap(arena *[]byte, s string, intermediate *qcell.IntermediateBudget, charge *int64) (string, error) {
	return appendInitcap(arena, s, intermediate, charge)
}
func AppendTranslate(arena *[]byte, s, from, to string, intermediate *qcell.IntermediateBudget, charge *int64) (string, error) {
	return appendTranslate(arena, s, from, to, intermediate, charge)
}
func SubstrSlice(s string, startF float64, hasLen bool, nF float64) string {
	return substrSlice(s, startF, hasLen, nF)
}
func LeftSlice(s string, nF float64) string            { return leftSlice(s, nF) }
func RightSlice(s string, nF float64) string           { return rightSlice(s, nF) }
func SplitPartSlice(s, delim string, field int) string { return splitPartSlice(s, delim, field) }

// Value classification, comparison, and JSON helpers.
func CompareScalar(a, b Scalar) int                    { return compareScalar(a, b) }
func CompareScalarSQL(a, b Scalar) int                 { return compareScalarSQL(a, b) }
func CompareSemantic(o SemanticOrder, a, b Scalar) int { return compareSemantic(o, a, b) }
func CompareJSONBScalars(a, b Scalar) int              { return compareJSONBScalars(a, b) }
func AppendCanonicalJSONB(dst, raw []byte) []byte      { return appendCanonicalJSONB(dst, raw) }
func AppendJSONArrayAsPGArray(dst, raw []byte) ([]byte, bool) {
	return appendJSONArrayAsPGArray(dst, raw)
}
func AppendJSONString(dst []byte, s string) []byte { return appendJSONString(dst, s) }
func JSONStringEncodedLen(s string) int64          { return jsonStringEncodedLen(s) }
func AppendPGQChar(dst []byte, s string) []byte    { return appendPGQChar(dst, s) }
func AppendSQLNumeric(dst []byte, text string) ([]byte, []byte, bool) {
	return appendSQLNumeric(dst, text)
}
func ScalarFromResultCell(cell Cell, scratch *[]byte) Scalar {
	return scalarFromResultCell(cell, scratch)
}
func ValueTypeOfScalar(value Scalar) ValueType   { return valueTypeOfScalar(value) }
func ScalarValueTypeName(value ValueType) string { return scalarValueTypeName(value) }
func CastScalarBoolean(pos int, left ScalarValue) (ScalarValue, error) {
	return castScalarBoolean(pos, left)
}
func CastScalarText(left ScalarValue) ScalarValue                  { return castScalarText(left) }
func EvalInt64Binary(op sqlast.ScalarOp, a, b int64) (int64, bool) { return evalInt64Binary(op, a, b) }
func TruncateJSONStringArrayNames(dst, raw []byte) ([]byte, bool) {
	return truncateJSONStringArrayNames(dst, raw)
}
func EvalJSONBConcat(left, right ScalarValue, arena *[]byte, intermediate *qcell.IntermediateBudget, charge *int64) (ScalarValue, error) {
	return evalJSONBConcat(left, right, arena, intermediate, charge)
}
func EvalJSONBDelete(pos int, left, right ScalarValue, arena *[]byte, intermediate *qcell.IntermediateBudget, charge *int64) (ScalarValue, error) {
	return evalJSONBDelete(pos, left, right, arena, intermediate, charge)
}

// Date/time and interval helpers.
func EqualFoldASCII(a, lower string) bool          { return equalFoldASCII(a, lower) }
func AppendISODate(dst []byte, t time.Time) []byte { return appendISODate(dst, t) }
func AppendCanonicalTimestampUTC(dst []byte, tm time.Time) []byte {
	return appendCanonicalTimestampUTC(dst, tm)
}
func AppendPGTimeOfDay(dst []byte, t time.Time, withTZ bool) []byte {
	return appendPGTimeOfDay(dst, t, withTZ)
}
func TimestampFromEpochSeconds(secs float64) (time.Time, error) {
	return timestampFromEpochSeconds(secs)
}
func ParseFlexibleTimestamp(s string) (time.Time, error) { return parseFlexibleTimestamp(s) }
func EvalTimestampIntervalArith(arena *[]byte, tsStr, intervalStr string, subtract bool) (Scalar, bool) {
	return evalTimestampIntervalArith(arena, tsStr, intervalStr, subtract)
}
func EvalIntervalBinary(arena *[]byte, leftStr, rightStr string, subtract bool) (Scalar, bool, error) {
	return evalIntervalBinary(arena, leftStr, rightStr, subtract)
}
func EvalIntervalUnary(arena *[]byte, s string, negate bool) (Scalar, bool, error) {
	return evalIntervalUnary(arena, s, negate)
}
