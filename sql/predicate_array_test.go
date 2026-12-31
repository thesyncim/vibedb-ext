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
