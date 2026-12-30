package cte

import (
	"errors"
	"strings"
	"testing"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

func TestColumnAliasArityErrorAndExecutionMode(t *testing.T) {
	err := &ColumnAliasArityError{Name: "t", Aliases: 3, Outputs: 2, Pos: 17}
	if !strings.Contains(err.Error(), `common table expression "t"`) || err.Position() != 17 {
		t.Fatalf("unexpected error: %q pos=%d", err.Error(), err.Position())
	}
	var nilErr *ColumnAliasArityError
	if nilErr.Position() != 0 {
		t.Fatalf("nil Position()=%d, want 0", nilErr.Position())
	}
	cases := map[ExecutionMode]string{
		ReferenceLocal:     "reference-local",
		SharedMaterialized: "materialized",
		Independent:        "not-materialized",
		Fused:              "fused",
	}
	for mode, want := range cases {
		if got := mode.String(); got != want {
			t.Errorf("ExecutionMode(%d).String()=%q want %q", mode, got, want)
		}
	}
}

func TestReachableSetInlineAndOverflow(t *testing.T) {
	var stmts [20]sqlast.SelectStmt
	var set ReachableSet
	for i := 0; i < 20; i++ {
		if !set.Add(&stmts[i]) {
			t.Fatalf("Add(%d) returned false", i)
		}
		if set.Add(&stmts[i]) {
			t.Fatalf("duplicate Add(%d) returned true", i)
		}
	}
	for i := 0; i < 20; i++ {
		if !set.Has(&stmts[i]) {
			t.Fatalf("Has(%d) returned false", i)
		}
	}
	var other sqlast.SelectStmt
	if set.Has(&other) {
		t.Fatal("Has(other) returned true")
	}

	// Zero-alloc inline path.
	allocs := testing.AllocsPerRun(100, func() {
		var r ReachableSet
		r.Add(&stmts[0])
		r.Add(&stmts[1])
		if !r.Has(&stmts[0]) || r.Has(&other) {
			t.Fatal("bad ReachableSet")
		}
	})
	if allocs != 0 {
		t.Fatalf("inline ReachableSet allocs=%v, want 0", allocs)
	}
}

func TestCollectReachableAndCatalogChecks(t *testing.T) {
	tree, err := sqlast.Parse("WITH a AS (SELECT x FROM t1), unused AS (SELECT y FROM t2) SELECT x FROM a")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	reach := CollectReachable(tree)
	if !reach.Has(tree.With.CTEs[0].Query) {
		t.Fatal("expected CTE a reachable")
	}
	if reach.Has(tree.With.CTEs[1].Query) {
		t.Fatal("expected dormant CTE unused unreachable")
	}
	if RequiresCatalog(tree) {
		t.Fatal("single-table CTE query should not require catalog")
	}
	if dt := DrivingTable(tree, nil); dt != "t1" {
		t.Fatalf("DrivingTable=%q want t1", dt)
	}
	if !HasReachablePhysical(tree, nil) {
		t.Fatal("expected HasReachablePhysical=true")
	}

	multi, err := sqlast.Parse("SELECT t1.x FROM t1 JOIN t2 ON t1.id = t2.id")
	if err != nil {
		t.Fatalf("Parse multi: %v", err)
	}
	if !RequiresCatalog(multi) {
		t.Fatal("join across two tables must require catalog")
	}

	// ConjunctivePredicate checks.
	if !ConjunctivePredicate(nil) {
		t.Fatal("nil expr must be conjunctive")
	}
	leaf := &sqlast.Expr{Kind: sqlast.ExprCompare}
	andExpr := &sqlast.Expr{Kind: sqlast.ExprAnd, Kids: []*sqlast.Expr{leaf, leaf}}
	orExpr := &sqlast.Expr{Kind: sqlast.ExprOr, Kids: []*sqlast.Expr{leaf, leaf}}
	subExpr := &sqlast.Expr{Kind: sqlast.ExprExists, Subquery: tree}
	if !ConjunctivePredicate(andExpr) || ConjunctivePredicate(orExpr) || ConjunctivePredicate(subExpr) {
		t.Fatal("ConjunctivePredicate classification mismatch")
	}
}

func TestRecursivePlanAndOuterStopAfterRows(t *testing.T) {
	src := "WITH RECURSIVE r(n) AS (SELECT 1 UNION ALL SELECT n FROM r WHERE n < 10) SELECT * FROM r LIMIT 5 OFFSET 2"
	tree, err := sqlast.Parse(src)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if req, _ := RecursiveSQLStatementRequired(tree); !req {
		t.Fatal("expected RecursiveSQLStatementRequired=true")
	}
	plans, err := PlanRecursiveDefinitions(src, tree)
	if err != nil {
		t.Fatalf("PlanRecursiveDefinitions: %v", err)
	}
	if len(plans) != 1 {
		t.Fatalf("got %d plans want 1", len(plans))
	}
	if plans[0].StopAfterRows != 7 {
		t.Fatalf("StopAfterRows=%d want 7", plans[0].StopAfterRows)
	}

	// FullFrameTermTree rewrites self-reference to private delta CTE.
	termTree, deltaName, err := plans[0].FullFrameTermTree([]string{"n"}, tree.Params)
	if err != nil {
		t.Fatalf("FullFrameTermTree: %v", err)
	}
	if !strings.HasPrefix(deltaName, "\x00recursive-delta:") {
		t.Fatalf("unexpected delta name %q", deltaName)
	}
	if termTree.With == nil || len(termTree.With.CTEs) != 1 || termTree.With.CTEs[0].Name != deltaName {
		t.Fatal("expected synthetic private delta CTE")
	}

	// RewriteReferences + journal restore.
	var journal []ReferenceRewrite
	placeholder := &sqlast.SelectStmt{}
	origQuery := tree.From[0].Query
	RewriteReferences(tree, origQuery, placeholder, &journal)
	if len(journal) == 0 || tree.From[0].Query != placeholder {
		t.Fatal("expected reference rewrite")
	}
	for i := len(journal) - 1; i >= 0; i-- {
		journal[i].Ref.Query = journal[i].Query
	}
	if tree.From[0].Query != origQuery {
		t.Fatal("expected journal restore")
	}
}

func TestParamBaseAndCloneRebase(t *testing.T) {
	if base, err := ParamBase(2, 3, 1, 8); err != nil || base != 5 {
		t.Fatalf("ParamBase=(%d,%v) want (5,nil)", base, err)
	}
	if _, err := ParamBase(5, 4, 1, 8); !errors.Is(err, ErrInvalidRecursiveDefinition) {
		t.Fatalf("expected overflow error, got %v", err)
	}
	if _, err := ParamBase(-1, 0, 0, 4); !errors.Is(err, ErrInvalidRecursiveDefinition) {
		t.Fatalf("expected negative base error, got %v", err)
	}

	if n, ok := ParseNonNegativeLiteralInt(&sqlast.Operand{Kind: sqlast.OperandNumber, Text: "42"}); !ok || n != 42 {
		t.Fatalf("ParseNonNegativeLiteralInt=(%d,%v)", n, ok)
	}
	if _, ok := ParseNonNegativeLiteralInt(&sqlast.Operand{Kind: sqlast.OperandNumber, Text: "-1"}); ok {
		t.Fatal("negative literal should fail")
	}

	source := &sqlast.SelectStmt{
		ParamBase: 1,
		Params:    2,
		Columns: []sqlast.ResultColumn{
			{
				Scalar: &sqlast.ScalarExpr{
					Kind: sqlast.ScalarCase,
					Whens: []sqlast.ScalarWhen{
						{
							Predicate: &sqlast.Expr{
								Kind:  sqlast.ExprCompare,
								Path:  &sqlast.PathExpr{Source: 0, Segments: []sqlast.Segment{{Key: "a"}}},
								Value: sqlast.Operand{Kind: sqlast.OperandParam, Ordinal: 0},
							},
							Result: &sqlast.ScalarExpr{
								Kind:  sqlast.ScalarLiteral,
								Value: sqlast.Operand{Kind: sqlast.OperandParam, Ordinal: 1},
							},
						},
					},
				},
				Window: &sqlast.WindowExpr{
					Offset: sqlast.Operand{Kind: sqlast.OperandParam, Ordinal: 0},
					Spec: sqlast.WindowSpec{
						Frame: sqlast.WindowFrame{
							Explicit: true,
							Start:    sqlast.WindowFrameBound{Offset: sqlast.Operand{Kind: sqlast.OperandParam, Ordinal: 1}},
						},
					},
				},
			},
		},
		Limit: &sqlast.Operand{Kind: sqlast.OperandParam, Ordinal: 0},
	}

	cloned, err := CloneFullFrameTree(source, 3, 6)
	if err != nil {
		t.Fatalf("CloneFullFrameTree: %v", err)
	}
	if cloned.ParamBase != 0 || cloned.Params != 6 {
		t.Fatalf("cloned frame=(%d,%d) want (0,6)", cloned.ParamBase, cloned.Params)
	}
	if cloned.Columns[0].Scalar.Whens[0].Predicate.Value.Ordinal != 3 {
		t.Fatalf("CASE predicate ordinal not rebased: %d", cloned.Columns[0].Scalar.Whens[0].Predicate.Value.Ordinal)
	}
	if cloned.Columns[0].Scalar.Whens[0].Result.Value.Ordinal != 4 {
		t.Fatalf("CASE result ordinal not rebased: %d", cloned.Columns[0].Scalar.Whens[0].Result.Value.Ordinal)
	}
	if cloned.Columns[0].Window.Offset.Ordinal != 3 || cloned.Columns[0].Window.Spec.Frame.Start.Offset.Ordinal != 4 {
		t.Fatal("window parameter ordinals not rebased")
	}
	if cloned.Limit.Ordinal != 3 {
		t.Fatalf("limit ordinal=%d want 3", cloned.Limit.Ordinal)
	}
	// Original AST must be untouched.
	if source.Columns[0].Scalar.Whens[0].Predicate.Value.Ordinal != 0 || source.Limit.Ordinal != 0 {
		t.Fatal("source AST was mutated by CloneFullFrameTree")
	}

	// Out-of-bounds physical source guard.
	if _, ok := PhysicalSource(source, nil, 3000); ok {
		t.Fatal("expected PhysicalSource depth guard")
	}
}
