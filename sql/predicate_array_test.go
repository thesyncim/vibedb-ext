package sql

import (
	"strings"
	"testing"
)

func TestQuantifiedArrayPredicates(t *testing.T) {
	tests := []struct {
		where string
		kind  ExprKind
		count int
	}{
		{"a = ANY(ARRAY[1, (2)::int])", ExprIn, 2},
		{"a <> ALL(ARRAY[1, 2])", ExprIn, 2},
		{"a > SOME(ARRAY[1])", ExprCompare, 0},
		{"a > ALL(ARRAY[1, 2])", ExprAnd, 2},
		{"a = ANY(ARRAY[1, 2 + b, c])", ExprOr, 3},
		{"a + 1 = ANY(ARRAY[2, b])", ExprOr, 2},
		{"a = ANY(ARRAY[])", ExprConstant, 0},
		{"a + 1 > ALL(ARRAY[])", ExprConstant, 0},
		{"a = ANY(pg_catalog.current_schemas(true))", ExprIn, 2},
		{"lower(a) = ANY(current_schemas(false))", ExprScalarCompare, 0},
		{"a = ANY(?::int[])", ExprArrayQuant, 0},
		{"a + 1 = ALL(b)", ExprArrayQuant, 0},
		{"a = ANY(string_to_array(b, ','))", ExprArrayQuant, 0},
	}
	var p Parser
	var stmt SelectStmt
	for _, tt := range tests {
		if err := p.Parse(&stmt, "SELECT id FROM docs WHERE "+tt.where); err != nil {
			t.Fatalf("%s: %v", tt.where, err)
		}
		e := stmt.Where
		if e == nil || e.Kind != tt.kind || len(e.List)+len(e.Kids) != tt.count {
			t.Fatalf("%s: unexpected predicate %+v", tt.where, e)
		}
		all := strings.Contains(tt.where, " ALL(")
		switch tt.kind {
		case ExprIn:
			if e.Negated != all {
				t.Fatalf("%s: negated = %v", tt.where, e.Negated)
			}
		case ExprConstant:
			if e.Value.Kind != OperandBool || e.Value.Bool != all {
				t.Fatalf("%s: constant = %+v", tt.where, e.Value)
			}
		case ExprArrayQuant:
			if e.Insensitive != all {
				t.Fatalf("%s: wrong quantifier", tt.where)
			}
		case ExprOr:
			for _, kid := range e.Kids {
				if kid.Kind != ExprScalarCompare || kid.ScalarLeft != e.Kids[0].ScalarLeft {
					t.Fatalf("%s: expected comparisons sharing a scalar left side", tt.where)
				}
			}
		}
	}
}

func TestLeadingArrayConstructorPredicates(t *testing.T) {
	overlapQueries := []struct {
		name    string
		sql     string
		negated bool
		casted  bool
		filter  bool
	}{
		{"plain", "SELECT id FROM t WHERE ARRAY['core','beta'] && tags", false, false, false},
		{"paren", "SELECT id FROM t WHERE (ARRAY['core','beta'] && tags)", false, false, false},
		{"negated", "SELECT id FROM t WHERE NOT ARRAY['core','beta'] && tags", true, false, false},
		{"lowercase", "SELECT id FROM t WHERE array['core','beta'] && tags", false, false, false},
		{"cast_text_arr", "SELECT id FROM t WHERE ARRAY['core','beta']::text[] && tags", false, true, false},
		{"empty_cast", "SELECT id FROM t WHERE ARRAY[]::text[] && tags", false, true, false},
		{"int_arr", "SELECT id FROM t WHERE ARRAY[1,2] && ids", false, false, false},
		{"filter_where", "SELECT COUNT(*) FILTER (WHERE ARRAY['core','beta'] && tags) FROM t", false, false, true},
	}
	var p Parser
	var stmt SelectStmt
	for _, tc := range overlapQueries {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.Parse(&stmt, tc.sql); err != nil {
				t.Fatalf("parse %q: %v", tc.sql, err)
			}
			e := stmt.Where
			if tc.filter {
				if len(stmt.Columns) != 1 || stmt.Columns[0].AggFilter == nil {
					t.Fatalf("expected FILTER clause in %q, got %+v", tc.sql, stmt.Columns)
				}
				e = stmt.Columns[0].AggFilter
			}
			if tc.negated {
				if e == nil || e.Kind != ExprNot || len(e.Kids) != 1 {
					t.Fatalf("expected ExprNot wrapper for %q: %+v", tc.sql, e)
				}
				e = e.Kids[0]
			}
			if e == nil || e.Kind != ExprScalarTruth || e.Negated {
				t.Fatalf("unexpected expr for %q: %+v", tc.sql, e)
			}
			sc := e.ScalarLeft
			if sc == nil || sc.Kind != ScalarBinary || sc.Op != ScalarOverlaps {
				t.Fatalf("expected ScalarOverlaps for %q, got %+v", tc.sql, sc)
			}
			left := sc.Left
			if tc.casted {
				if left == nil || left.Kind != ScalarCast || left.Cast != ScalarCastArray {
					t.Fatalf("expected cast array left for %q, got %+v", tc.sql, left)
				}
				left = left.Left
			}
			if left == nil || left.Kind != ScalarFunc || left.Value.Text != "jsonb_build_array" {
				t.Fatalf("expected ARRAY constructor left for %q, got %+v", tc.sql, left)
			}
			if sc.Right == nil || sc.Right.Kind != ScalarPath {
				t.Fatalf("expected path right for %q, got %+v", tc.sql, sc.Right)
			}
		})
	}

	otherQueries := []struct {
		name string
		sql  string
		kind ExprKind
	}{
		{"eq_tags", "SELECT id FROM t WHERE ARRAY['core','beta'] = tags", ExprScalarCompare},
		{"is_not_null", "SELECT id FROM t WHERE ARRAY['core','beta'] IS NOT NULL", ExprScalarIsNull},
		{"subscript_reg", "SELECT id FROM t WHERE tags[1] = 'core'", ExprCompare},
		{"quoted_array_subscript", `SELECT id FROM t WHERE "array"[1] = 'core'`, ExprCompare},
		{"unquoted_array_col", "SELECT id FROM t WHERE array = 'foo'", ExprCompare},
	}
	for _, tc := range otherQueries {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.Parse(&stmt, tc.sql); err != nil {
				t.Fatalf("parse %q: %v", tc.sql, err)
			}
			if stmt.Where == nil || stmt.Where.Kind != tc.kind {
				t.Fatalf("%q: got %+v, want kind %v", tc.sql, stmt.Where, tc.kind)
			}
		})
	}
}

func TestPredicateExpressionShapes(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		kind ExprKind
	}{
		{"typed_rhs_add_interval", "SELECT id FROM t WHERE created_at > TIMESTAMP '2024-01-01' + INTERVAL '1 day'", ExprScalarCompare},
		{"typed_rhs_concat", "SELECT id FROM t WHERE s = TEXT 'a' || TEXT 'b'", ExprScalarCompare},
		{"typed_in_add_interval", "SELECT id FROM t WHERE ts IN (TIMESTAMP '2024-01-01' + INTERVAL '1 day')", ExprScalarCompare},
		{"typed_in_tz_add_interval", "SELECT id FROM t WHERE ts IN (TIMESTAMP WITH TIME ZONE '2024-01-01' + INTERVAL '1 day')", ExprScalarCompare},
		{"true_cast_eq", "SELECT id FROM t WHERE TRUE::text = 'true'", ExprScalarCompare},
		{"false_cast_eq", "SELECT id FROM t WHERE FALSE::text = 'false'", ExprScalarCompare},
		{"unary_bitnot_lhs", "SELECT id FROM t WHERE ~x = -2", ExprScalarCompare},
		{"unary_bitnot_rhs", "SELECT id FROM t WHERE x = ~1", ExprScalarCompare},
		{"array_constructor_rhs", "SELECT id FROM t WHERE arr = ARRAY[1, 2]", ExprScalarCompare},
	}
	var p Parser
	var stmt SelectStmt
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := p.Parse(&stmt, tc.sql); err != nil {
				t.Fatalf("parse %q: %v", tc.sql, err)
			}
			if stmt.Where == nil || stmt.Where.Kind != tc.kind {
				t.Fatalf("%q: got %+v, want kind %v", tc.sql, stmt.Where, tc.kind)
			}
		})
	}
}

func TestContainsArrayFastPathAndScalarFallback(t *testing.T) {
	// Verify iota stability: ScalarContains is appended after ScalarBitNot and
	// does not widen any existing predicate-category helper.
	if ScalarContains <= ScalarBitNot {
		t.Fatalf("ScalarContains (%d) must be after ScalarBitNot (%d)", ScalarContains, ScalarBitNot)
	}
	if ScalarContains.RangePredicate() || ScalarContains.Bitwise() || ScalarContains.Conditional() || ScalarContains.VectorDistance() {
		t.Fatalf("ScalarContains must not be classified under existing ScalarOp helper groups")
	}

	fastCases := []struct {
		name     string
		src      string
		wantJSON string
		params   int
	}{
		{"strings", `SELECT id FROM t WHERE col @> ARRAY['a', 'b']`, `["a","b"]`, 0},
		{"negative_int", `SELECT id FROM t WHERE col @> ARRAY[-1]`, `[-1]`, 0},
		{"spaced_negative_int", `SELECT id FROM t WHERE col @> ARRAY[- 1]`, `[-1]`, 0},
		{"double_minus_spaced", `SELECT id FROM t WHERE col @> ARRAY[- -1]`, `[1]`, 0},
		{"positive_int", `SELECT id FROM t WHERE col @> ARRAY[+1]`, `[1]`, 0},
		{"spaced_positive_int", `SELECT id FROM t WHERE col @> ARRAY[+ 1]`, `[1]`, 0},
		{"null_elem", `SELECT id FROM t WHERE col @> ARRAY[NULL]`, `[null]`, 0},
		{"mixed_casts", `SELECT id FROM t WHERE col @> ARRAY['a'::text, '1'::int, 'true'::bool]`, `["a",1,true]`, 0},
		{"empty_cast", `SELECT id FROM t WHERE col @> ARRAY[]::text[]`, `[]`, 0},
		{"mixed_with_param", `SELECT id FROM t WHERE col @> ARRAY['a', NULL, -1, ?]`, "", 1},
	}
	var p Parser
	var stmt SelectStmt
	for _, tc := range fastCases {
		t.Run("fast_"+tc.name, func(t *testing.T) {
			if err := p.Parse(&stmt, tc.src); err != nil {
				t.Fatalf("Parse(%q): %v", tc.src, err)
			}
			checkStatementInvariants(t, &stmt)
			if stmt.Params != tc.params {
				t.Fatalf("Params = %d, want %d", stmt.Params, tc.params)
			}
			if stmt.Where == nil || stmt.Where.Kind != ExprContains {
				t.Fatalf("Where = %+v, want ExprContains", stmt.Where)
			}
			if tc.params > 0 {
				if len(stmt.Where.List) != 4 || stmt.Where.List[1].Kind != OperandNull || stmt.Where.List[2].Text != "-1" || stmt.Where.List[3].Kind != OperandParam {
					t.Fatalf("List = %+v", stmt.Where.List)
				}
			} else if stmt.Where.Value.Kind != OperandJSON || stmt.Where.Value.Text != tc.wantJSON {
				t.Fatalf("Value = %+v, want OperandJSON(%q)", stmt.Where.Value, tc.wantJSON)
			}
		})
	}

	// Verify warm parse zero-alloc for fast path with negative/NULL elements.
	fastSrc := `SELECT id FROM t WHERE col @> ARRAY[-1, NULL, 'a']`
	run := func() {
		if err := p.Parse(&stmt, fastSrc); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	if n := testing.AllocsPerRun(100, run); n != 0 {
		t.Fatalf("%s: %g allocations, want 0", fastSrc, n)
	}

	fallbackCases := []struct {
		name   string
		src    string
		params int
	}{
		{"add_expr", `SELECT id FROM t WHERE col @> ARRAY[1 + 2]`, 0},
		{"func_expr", `SELECT id FROM t WHERE col @> ARRAY[lower('A')]`, 0},
		{"concat_expr", `SELECT id FROM t WHERE col @> ARRAY['a' || 'b']`, 0},
		{"col_expr", `SELECT id FROM t WHERE col @> ARRAY[other_col]`, 0},
		{"date_cast", `SELECT id FROM t WHERE col @> ARRAY['today'::date]`, 0},
		{"trailing_array_cast", `SELECT id FROM t WHERE col @> ARRAY['a', 1 + 2]::text[]`, 0},
		{"trailing_jsonb_cast", `SELECT id FROM t WHERE col @> ARRAY['a', 1 + 2]::jsonb`, 0},
		{"param_before_computed", `SELECT id FROM t WHERE col @> ARRAY[?, 1 + 2]`, 1},
		{"param_and_computed_and_and", `SELECT id FROM t WHERE col @> ARRAY[1, 2 + 3] AND x = 1`, 0},
		{"paren_double_minus", `SELECT id FROM t WHERE col @> ARRAY[-(-1)]`, 0},
		{"scalar_array_cast_param", `SELECT ARRAY['a', 'b']::text[] @> ARRAY[?]::text[]`, 1},
		{"scalar_jsonb_cast", `SELECT '{"a":1,"b":2}'::jsonb @> '{"a":1}'::jsonb`, 0},
	}
	for _, tc := range fallbackCases {
		t.Run("scalar_"+tc.name, func(t *testing.T) {
			parsed, err := Parse(tc.src)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.src, err)
			}
			checkStatementInvariants(t, parsed)
			if parsed.Params != tc.params {
				t.Fatalf("Params = %d, want %d", parsed.Params, tc.params)
			}
			var sc *ScalarExpr
			if parsed.Where != nil {
				w := parsed.Where
				if w.Kind == ExprAnd {
					w = w.Kids[0]
				}
				if w.Kind != ExprScalarTruth || w.Negated {
					t.Fatalf("Where = %+v, want ExprScalarTruth", w)
				}
				sc = w.ScalarLeft
			} else if len(parsed.Columns) == 1 && parsed.Columns[0].Scalar != nil {
				c := parsed.Columns[0].Scalar
				if c.Kind == ScalarPredicate && c.Predicate() != nil && c.Predicate().Kind == ExprScalarTruth {
					sc = c.Predicate().ScalarLeft
				}
			}
			if sc == nil || sc.Kind != ScalarBinary || sc.Op != ScalarContains {
				t.Fatalf("expected ScalarContains for %q, got %+v", tc.src, sc)
			}
			if gotType := ScalarType(sc); gotType != SQLTypeBool {
				t.Fatalf("ScalarType(%q) = %v, want SQLTypeBool", tc.src, gotType)
			}
			if printed, err := AppendSelect(nil, parsed); err != nil {
				t.Fatalf("AppendSelect(%q): %v", tc.src, err)
			} else if _, err := Parse(string(printed)); err != nil {
				t.Fatalf("re-parse printed %q (from %q): %v", printed, tc.src, err)
			}
		})
	}

	// Verify CASE WHEN col @> ARRAY[1 + 2] THEN 1 ELSE 0 END.
	caseStmt, err := Parse(`SELECT CASE WHEN col @> ARRAY[1 + 2] THEN 1 ELSE 0 END FROM t`)
	if err != nil {
		t.Fatalf("Parse CASE WHEN contains: %v", err)
	}
	checkStatementInvariants(t, caseStmt)
	caseExpr := caseStmt.Columns[0].Scalar
	if caseExpr == nil || caseExpr.Kind != ScalarCase || len(caseExpr.Whens) != 1 {
		t.Fatalf("unexpected CASE AST: %+v", caseExpr)
	}
	whenPred := caseExpr.Whens[0].Predicate
	if whenPred == nil || whenPred.Kind != ExprScalarTruth || whenPred.ScalarLeft == nil || whenPred.ScalarLeft.Op != ScalarContains {
		t.Fatalf("unexpected CASE WHEN predicate: %+v", whenPred)
	}
}

func TestUnnestAndRowValueSignedNumericLiterals(t *testing.T) {
	unnestCases := []struct {
		sql  string
		want []string
	}{
		{`SELECT x FROM UNNEST(ARRAY[-1, +2, - 3, NULL]) AS u(x)`, []string{"-1", "2", "-3", "NULL"}},
		{`SELECT x FROM UNNEST(ARRAY[+1, -2]) AS u(x)`, []string{"1", "-2"}},
	}
	for _, tc := range unnestCases {
		stmt, err := Parse(tc.sql)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.sql, err)
		}
		checkStatementInvariants(t, stmt)
		if len(stmt.From) != 1 || stmt.From[0].Kind != RelationDerived || stmt.From[0].Query == nil || stmt.From[0].Query.Set == nil ||
			stmt.From[0].Query.Set.Root == nil || stmt.From[0].Query.Set.Root.Values == nil {
			t.Fatalf("%q: unexpected FROM %+v", tc.sql, stmt.From)
		}
		rows := stmt.From[0].Query.Set.Root.Values.Rows
		if len(rows) != len(tc.want) {
			t.Fatalf("%q: got %d rows, want %d", tc.sql, len(rows), len(tc.want))
		}
		for i, want := range tc.want {
			v := rows[i].Values[0]
			if want == "NULL" {
				if !v.Null {
					t.Fatalf("%q[%d]: got %+v, want NULL", tc.sql, i, v)
				}
				continue
			}
			if v.Null || v.Operand.Kind != OperandNumber || v.Operand.Text != want {
				t.Fatalf("%q[%d]: got %+v, want number %q", tc.sql, i, v, want)
			}
		}
	}

	rowCases := []struct {
		sql  string
		want [2]string
	}{
		{`SELECT id FROM t WHERE (a, b) = (-1, 2)`, [2]string{"-1", "2"}},
		{`SELECT id FROM t WHERE (a, b) = (- 1, +2)`, [2]string{"-1", "2"}},
		{`SELECT id FROM t WHERE (a, b) = (+1, - 2)`, [2]string{"1", "-2"}},
		{`SELECT id FROM t WHERE (a, b) = (NULL, -1)`, [2]string{"NULL", "-1"}},
	}
	for _, tc := range rowCases {
		stmt, err := Parse(tc.sql)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.sql, err)
		}
		checkStatementInvariants(t, stmt)
		if stmt.Where == nil || stmt.Where.Kind != ExprAnd || len(stmt.Where.Kids) != 2 {
			t.Fatalf("%q: unexpected WHERE %+v", tc.sql, stmt.Where)
		}
		for i, want := range tc.want {
			kid := stmt.Where.Kids[i]
			if want == "NULL" {
				if kid.Kind != ExprScalarCompare || kid.ScalarRight == nil || kid.ScalarRight.Kind != ScalarNull {
					t.Fatalf("%q[%d]: got %+v, want ScalarNull compare", tc.sql, i, kid)
				}
				continue
			}
			if kid.Kind != ExprCompare || kid.Value.Kind != OperandNumber || kid.Value.Text != want {
				t.Fatalf("%q[%d]: got %+v, want number %q", tc.sql, i, kid, want)
			}
		}
	}
}

func TestQuantifiedSubqueryPredicates(t *testing.T) {
	tests := []struct {
		name       string
		sql        string
		wantAll    bool
		wantOp     CmpOp
		correlated bool
		scalarLeft bool
		params     int
	}{
		{
			name:   "any_select",
			sql:    `SELECT a FROM t1 WHERE a = ANY(SELECT b FROM t2)`,
			wantOp: OpEq,
		},
		{
			name:    "all_select",
			sql:     `SELECT a FROM t1 WHERE a <> ALL(SELECT b FROM t2)`,
			wantAll: true,
			wantOp:  OpNe,
		},
		{
			name:   "some_select",
			sql:    `SELECT a FROM t1 WHERE a > SOME(SELECT b FROM t2)`,
			wantOp: OpGt,
		},
		{
			name:       "correlated_any",
			sql:        `SELECT o.id FROM outer_docs o WHERE o.x = ANY(SELECT i.y FROM inner_docs i WHERE i.owner = o.id)`,
			wantOp:     OpEq,
			correlated: true,
		},
		{
			name:       "correlated_all",
			sql:        `SELECT o.id FROM outer_docs o WHERE o.x > ALL(SELECT i.y FROM inner_docs i WHERE i.owner = o.id)`,
			wantAll:    true,
			wantOp:     OpGt,
			correlated: true,
		},
		{
			name:       "scalar_left_any",
			sql:        `SELECT a FROM t1 WHERE a + 1 = ANY(SELECT b FROM t2 WHERE c = ?)`,
			wantOp:     OpEq,
			scalarLeft: true,
			params:     1,
		},
		{
			name:   "with_cte_inside_any",
			sql:    `SELECT a FROM t1 WHERE a = ANY(WITH c AS (SELECT b FROM t2) SELECT b FROM c)`,
			wantOp: OpEq,
		},
		{
			name:    "values_inside_all",
			sql:     `SELECT a FROM t1 WHERE a > ALL(VALUES (1), (2))`,
			wantAll: true,
			wantOp:  OpGt,
		},
		{
			name:   "union_inside_any",
			sql:    `SELECT a FROM t1 WHERE a = ANY((SELECT b FROM t2) UNION (SELECT c FROM t3))`,
			wantOp: OpEq,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := Parse(tc.sql)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.sql, err)
			}
			checkStatementInvariants(t, stmt)
			if stmt.Params != tc.params {
				t.Fatalf("Params = %d, want %d", stmt.Params, tc.params)
			}
			e := stmt.Where
			if e == nil || e.Kind != ExprArrayQuant || e.Subquery == nil {
				t.Fatalf("Where = %+v, want ExprArrayQuant with Subquery", e)
			}
			if e.Insensitive != tc.wantAll || e.Op != tc.wantOp {
				t.Fatalf("quantifier = (all=%v, op=%v), want (all=%v, op=%v)", e.Insensitive, e.Op, tc.wantAll, tc.wantOp)
			}
			if tc.scalarLeft {
				if e.ScalarLeft == nil || e.Path != nil {
					t.Fatalf("expected ScalarLeft only, got %+v", e)
				}
			} else if e.Path == nil || e.ScalarLeft != nil {
				t.Fatalf("expected Path only, got %+v", e)
			}
			if tc.correlated {
				if e.Subquery.Correlation == nil || len(e.Subquery.Correlation.Bindings) == 0 {
					t.Fatalf("expected correlation bindings, got %+v", e.Subquery.Correlation)
				}
				wantPos := strings.LastIndex(tc.sql, "o.id")
				if got := e.Subquery.Correlation.Bindings[0].Pos; got != wantPos {
					t.Fatalf("binding pos = %d, want %d", got, wantPos)
				}
			} else if e.Subquery.Correlation != nil {
				t.Fatalf("unexpected correlation metadata: %+v", e.Subquery.Correlation)
			}
			printed, err := AppendSelect(nil, stmt)
			if err != nil {
				t.Fatalf("AppendSelect(%q): %v", tc.sql, err)
			}
			if _, err := Parse(string(printed)); err != nil {
				t.Fatalf("re-parse printed %q (from %q): %v", printed, tc.sql, err)
			}
		})
	}

	// SELECT-list / CASE WHEN deferred resolution.
	selStmt, err := Parse(`SELECT CASE WHEN a = ANY(SELECT b FROM t2 WHERE t2.owner = t1.id) THEN 1 ELSE 0 END FROM t1`)
	if err != nil {
		t.Fatalf("Parse CASE WHEN ANY(SELECT ...): %v", err)
	}
	checkStatementInvariants(t, selStmt)
	whenPred := selStmt.Columns[0].Scalar.Whens[0].Predicate
	if whenPred == nil || whenPred.Kind != ExprArrayQuant || whenPred.Subquery == nil ||
		whenPred.Subquery.Correlation == nil || len(whenPred.Subquery.Correlation.Bindings) != 1 {
		t.Fatalf("unexpected CASE WHEN ANY(SELECT ...) AST: %+v", whenPred)
	}

	// JOIN ON refuses quantified subqueries like other predicate subqueries.
	if _, err := Parse(`SELECT t1.a FROM t1 JOIN t2 ON t1.a = ANY(SELECT t3.b FROM t3)`); err == nil {
		t.Fatal("expected JOIN ON ANY(SELECT ...) to fail")
	} else if !strings.Contains(err.Error(), "predicate subqueries in JOIN ON") {
		t.Fatalf("unexpected JOIN ON error: %v", err)
	}

	// HAVING rejects quantified subqueries.
	if _, err := Parse(`SELECT a FROM t1 GROUP BY a HAVING a = ANY(SELECT b FROM t2)`); err == nil {
		t.Fatal("expected HAVING ANY(SELECT ...) to fail")
	}
}
