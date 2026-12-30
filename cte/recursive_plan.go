package cte

import (
	"errors"
	"math"
	"strconv"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

// ErrInvalidRecursiveDefinition reports malformed or out-of-range recursive
// CTE AST metadata or placeholder offsets.
var ErrInvalidRecursiveDefinition = errors.New(
	"query: invalid owning Statement recursive CTE definition",
)

// RecursiveDefinitionPlan captures validated metadata for one WITH RECURSIVE
// definition in a statement's top-level WITH clause.
type RecursiveDefinitionPlan struct {
	Definition *sqlast.CommonTableExpr
	Index      int
	Authored   *sqlast.SelectStmt
	Anchor     *sqlast.SelectStmt
	Term       *sqlast.SelectStmt
	Operation  sqlast.SetOperation

	RelativeAnchorBase int
	AbsoluteAnchorBase int
	AbsoluteTermBase   int
	StopAfterRows      int
}

// RecursiveSQLStatementRequired reports whether tree contains a nested
// WITH RECURSIVE definition and returns its byte offset when true.
func RecursiveSQLStatementRequired(tree *sqlast.SelectStmt) (required bool, pos int) {
	definition := FindNestedRecursiveDefinition(tree, nil)
	if definition == nil {
		return false, 0
	}
	return true, definition.Pos
}

// PlanRecursiveDefinitions validates and plans every top-level WITH RECURSIVE
// definition in tree.
func PlanRecursiveDefinitions(src string, tree *sqlast.SelectStmt) ([]RecursiveDefinitionPlan, error) {
	if nested := FindNestedRecursiveDefinition(tree, tree.With); nested != nil {
		return nil, sqlast.NewFeatureNotSupportedError(src, nested.Pos,
			"nested WITH RECURSIVE preparation is not connected to the isolated owning-Statement hook yet")
	}
	if tree.With == nil {
		return nil, nil
	}
	plans := make([]RecursiveDefinitionPlan, 0, len(tree.With.CTEs))
	for i := range tree.With.CTEs {
		definition := &tree.With.CTEs[i]
		recursive := definition.Recursive
		if recursive.Anchor == nil {
			continue
		}
		if recursive.Term == nil || definition.Query == nil || (recursive.Operation != sqlast.SetUnionAll && recursive.Operation != sqlast.SetUnionDistinct) {
			return nil, sqlast.NewFeatureNotSupportedError(src, definition.Pos,
				"recursive CTE metadata is incomplete or was not produced by the SQL parser")
		}
		if ref := UnsupportedTermReference(recursive.Anchor, definition.Name, recursive.Anchor, tree.With.CTEs, i); ref != nil {
			return nil, sqlast.NewFeatureNotSupportedError(src, ref.Pos,
				"a recursive anchor may read only preceding definitions from its lexical WITH scope")
		}
		if ref := UnsupportedTermReference(recursive.Term, definition.Name, recursive.Anchor, tree.With.CTEs, i); ref != nil {
			return nil, sqlast.NewFeatureNotSupportedError(src, ref.Pos,
				"a recursive term may read only its direct delta and preceding definitions from its lexical WITH scope")
		}
		anchorBase, err := ParamBase(definition.Query.ParamBase, recursive.Anchor.ParamBase, recursive.Anchor.Params, tree.Params)
		if err != nil {
			return nil, sqlast.NewFeatureNotSupportedError(src, SelectPos(recursive.Anchor),
				"recursive anchor placeholder range overflows its owning statement")
		}
		termBase, err := ParamBase(definition.Query.ParamBase, recursive.Term.ParamBase, recursive.Term.Params, tree.Params)
		if err != nil {
			return nil, sqlast.NewFeatureNotSupportedError(src, SelectPos(recursive.Term),
				"recursive term placeholder range overflows its owning statement")
		}
		plans = append(plans, RecursiveDefinitionPlan{
			Definition: definition, Index: i, Authored: definition.Query,
			Anchor: recursive.Anchor, Term: recursive.Term, Operation: recursive.Operation,
			RelativeAnchorBase: recursive.Anchor.ParamBase, AbsoluteAnchorBase: anchorBase,
			AbsoluteTermBase: termBase, StopAfterRows: -1,
		})
	}
	if stopAfter := OuterStopAfterRows(tree, plans); stopAfter >= 0 {
		plans[0].StopAfterRows = stopAfter
	}
	return plans, nil
}

// OuterStopAfterRows returns the exact number of rows needed from a sole
// top-level recursive CTE when an outer LIMIT (plus optional OFFSET) can stop
// the breadth-first fixpoint without changing output rows or order.
func OuterStopAfterRows(tree *sqlast.SelectStmt, plans []RecursiveDefinitionPlan) int {
	if tree == nil || tree.Set != nil || tree.With == nil || len(tree.With.CTEs) != 1 || len(plans) != 1 {
		return -1
	}
	if len(tree.From) != 1 || tree.From[0].Kind != sqlast.RelationCTE || tree.From[0].Query != plans[0].Authored {
		return -1
	}
	if tree.Where != nil || len(tree.GroupBy) != 0 || tree.Having != nil ||
		tree.Distinct || len(tree.Windows) != 0 || len(tree.OrderBy) != 0 || len(tree.DistinctOnExprs()) != 0 {
		return -1
	}
	for i := range tree.Columns {
		col := &tree.Columns[i]
		if col.Agg != sqlast.AggNone || col.Window != nil || col.Scalar != nil {
			return -1
		}
	}
	limit, ok := ParseNonNegativeLiteralInt(tree.Limit)
	if !ok {
		return -1
	}
	if tree.Offset == nil {
		return limit
	}
	offset, ok := ParseNonNegativeLiteralInt(tree.Offset)
	if !ok || offset > math.MaxInt-limit {
		return -1
	}
	return offset + limit
}

// ParseNonNegativeLiteralInt parses op as a non-negative base-10 integer literal.
func ParseNonNegativeLiteralInt(op *sqlast.Operand) (int, bool) {
	if op == nil || op.Kind != sqlast.OperandNumber {
		return 0, false
	}
	n, err := strconv.Atoi(op.Text)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// SelectPos returns the first stable source position available for tree.
func SelectPos(tree *sqlast.SelectStmt) int {
	if tree == nil {
		return 0
	}
	if tree.Set != nil {
		return tree.Set.Pos
	}
	if tree.With != nil {
		return tree.With.Pos
	}
	if len(tree.Columns) != 0 {
		return tree.Columns[0].Pos
	}
	if len(tree.From) != 0 {
		return tree.From[0].Pos
	}
	return 0
}

// ParamBase computes the validated absolute placeholder base for a recursive
// arm inside its owning statement's parameter frame.
func ParamBase(bodyBase, leafBase, leafParams, ownerParams int) (int, error) {
	if bodyBase < 0 || leafBase < 0 || leafParams < 0 || ownerParams < 0 || bodyBase > math.MaxInt-leafBase {
		return 0, ErrInvalidRecursiveDefinition
	}
	base := bodyBase + leafBase
	if base > ownerParams || leafParams > ownerParams-base {
		return 0, ErrInvalidRecursiveDefinition
	}
	return base, nil
}

// UnsupportedTermReference returns the first table reference in tree that
// violates the supported lexical WITH scoping rule for definitionIndex.
func UnsupportedTermReference(tree *sqlast.SelectStmt, selfName string, selfQuery *sqlast.SelectStmt, definitions []sqlast.CommonTableExpr, definitionIndex int) *sqlast.TableRef {
	if tree == nil {
		return nil
	}
	if tree.With != nil {
		return &sqlast.TableRef{Pos: tree.With.Pos}
	}
	for i := range tree.From {
		ref := &tree.From[i]
		if ref.Kind == sqlast.RelationCTE {
			if ref.Name == selfName && ref.Query == selfQuery {
				continue
			}
			if dep := DefinitionIndex(definitions, ref.Query); dep < 0 || dep >= definitionIndex {
				return ref
			}
		} else if ref.Kind == sqlast.RelationDerived {
			if nested := UnsupportedTermReference(ref.Query, selfName, selfQuery, definitions, definitionIndex); nested != nil {
				return nested
			}
		}
	}
	var bad *sqlast.TableRef
	WalkSelectPredicateSubqueries(tree, 0, func(sub *sqlast.SelectStmt, _ int) bool {
		bad = UnsupportedTermReference(sub, selfName, selfQuery, definitions, definitionIndex)
		return bad == nil
	})
	return bad
}

// DefinitionIndex returns the index of query in definitions, or -1 if absent.
func DefinitionIndex(definitions []sqlast.CommonTableExpr, query *sqlast.SelectStmt) int {
	for i := range definitions {
		if definitions[i].Query == query || definitions[i].Recursive.Anchor == query {
			return i
		}
	}
	return -1
}

// ReferenceRewrite records one temporary TableRef.Query rewrite so callers can
// restore the AST cleanly after preparation.
type ReferenceRewrite struct {
	Ref   *sqlast.TableRef
	Query *sqlast.SelectStmt
}

// RewriteReferences rewrites every CTE reference targeting from to target to,
// appending the prior edges to journal.
func RewriteReferences(tree, from, to *sqlast.SelectStmt, journal *[]ReferenceRewrite) {
	if tree == nil {
		return
	}
	if tree.Set != nil {
		WalkSetSelects(tree.Set.Root, 0, func(sub *sqlast.SelectStmt, _ int) bool {
			RewriteReferences(sub, from, to, journal)
			return true
		})
		return
	}
	if tree.With != nil {
		for i := range tree.With.CTEs {
			RewriteReferences(tree.With.CTEs[i].Query, from, to, journal)
		}
	}
	for i := range tree.From {
		ref := &tree.From[i]
		if ref.Kind == sqlast.RelationCTE && ref.Query == from {
			*journal = append(*journal, ReferenceRewrite{Ref: ref, Query: from})
			ref.Query = to
		}
		if ref.Kind == sqlast.RelationDerived {
			RewriteReferences(ref.Query, from, to, journal)
		}
	}
	WalkSelectPredicateSubqueries(tree, 0, func(sub *sqlast.SelectStmt, _ int) bool {
		RewriteReferences(sub, from, to, journal)
		return true
	})
}

// FindNestedRecursiveDefinition returns the first recursive CTE defined outside
// top (or anywhere in tree when top is nil).
func FindNestedRecursiveDefinition(tree *sqlast.SelectStmt, top *sqlast.WithClause) *sqlast.CommonTableExpr {
	if tree == nil {
		return nil
	}
	var found *sqlast.CommonTableExpr
	if tree.Set != nil {
		WalkSetSelects(tree.Set.Root, 0, func(sub *sqlast.SelectStmt, _ int) bool {
			found = FindNestedRecursiveDefinition(sub, top)
			return found == nil
		})
		return found
	}
	if tree.With != nil {
		for i := range tree.With.CTEs {
			definition := &tree.With.CTEs[i]
			if definition.Recursive.Anchor != nil && tree.With != top {
				return definition
			}
			if nested := FindNestedRecursiveDefinition(definition.Query, top); nested != nil {
				return nested
			}
		}
	}
	for i := range tree.From {
		if tree.From[i].Kind == sqlast.RelationDerived {
			if nested := FindNestedRecursiveDefinition(tree.From[i].Query, top); nested != nil {
				return nested
			}
		}
	}
	WalkSelectPredicateSubqueries(tree, 0, func(sub *sqlast.SelectStmt, _ int) bool {
		found = FindNestedRecursiveDefinition(sub, top)
		return found == nil
	})
	return found
}

// WalkSetSelects visits every SelectStmt in expr until fn returns false.
func WalkSetSelects(expr *sqlast.SetExpr, depth int, fn func(*sqlast.SelectStmt, int) bool) bool {
	return WalkSetSelectsWithTable(expr, false, depth, fn)
}

// WalkSetSelectsWithTable visits every SelectStmt in expr, optionally including
// SetTableExpr leaves, until fn returns false.
func WalkSetSelectsWithTable(expr *sqlast.SetExpr, includeTable bool, depth int, fn func(*sqlast.SelectStmt, int) bool) bool {
	if expr == nil {
		return true
	}
	switch expr.Kind {
	case sqlast.SetSelectExpr:
		return fn(expr.Select, depth+1)
	case sqlast.SetTableExpr:
		if !includeTable {
			return true
		}
		return fn(expr.Select, depth+1)
	case sqlast.SetBinaryExpr:
		return WalkSetSelectsWithTable(expr.Left, includeTable, depth+1, fn) &&
			WalkSetSelectsWithTable(expr.Right, includeTable, depth+1, fn)
	case sqlast.SetGroupExpr:
		return WalkSetSelectsWithTable(expr.Child, includeTable, depth+1, fn)
	default:
		return true
	}
}

// WalkSelectPredicateSubqueries visits subqueries in tree.Where and tree.Having.
func WalkSelectPredicateSubqueries(tree *sqlast.SelectStmt, depth int, fn func(*sqlast.SelectStmt, int) bool) bool {
	if tree == nil {
		return true
	}
	return WalkExprSubqueries(tree.Where, depth, fn) &&
		WalkExprSubqueries(tree.Having, depth, fn)
}

// WalkExprSubqueries visits every Subquery in expr until fn returns false.
func WalkExprSubqueries(expr *sqlast.Expr, depth int, fn func(*sqlast.SelectStmt, int) bool) bool {
	if expr == nil {
		return true
	}
	if expr.Subquery != nil && !fn(expr.Subquery, depth+1) {
		return false
	}
	for _, child := range expr.Kids {
		if !WalkExprSubqueries(child, depth+1, fn) {
			return false
		}
	}
	return true
}
