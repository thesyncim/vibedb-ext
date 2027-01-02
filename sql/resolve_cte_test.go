package sql

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func tpchQ15Catalog() fakeDeclarations {
	return fakeDeclarations{
		"supplier": {"s_suppkey", "s_name", "s_address", "s_phone", "s_acctbal", "s_comment"},
		"lineitem": {"l_orderkey", "l_partkey", "l_suppkey", "l_extendedprice", "l_discount", "l_shipdate"},
		"t":        {"id", "a", "b"},
		"s":        {"id", "c", "d"},
		"doc":      nil,
	}
}

func TestCTELookupDeclaredTPCHQ15(t *testing.T) {
	catalog := tpchQ15Catalog()
	const q15 = `WITH revenue0 (supplier_no, total_revenue) AS (
	SELECT
		l_suppkey,
		sum(l_extendedprice * (1 - l_discount))
	FROM
		lineitem
	WHERE
		l_shipdate >= date '1996-01-01'
		AND l_shipdate < date '1996-04-01'
	GROUP BY
		l_suppkey
)
SELECT
	s_suppkey,
	s_name,
	s_address,
	s_phone,
	total_revenue
FROM
	supplier,
	revenue0
WHERE
	s_suppkey = supplier_no
	AND total_revenue = (
		SELECT
			max(total_revenue)
		FROM
			revenue0
	)
ORDER BY
	s_suppkey`

	var p Parser
	var st Statement
	if err := p.ParseStatementWithCatalog(context.Background(), &st, q15, catalog); err != nil {
		t.Fatalf("ParseStatementWithCatalog(Q15): %v", err)
	}
	sel := st.Select
	if len(sel.From) != 2 || sel.From[0].Kind != RelationTable || sel.From[1].Kind != RelationCTE {
		t.Fatalf("FROM = %+v, want [supplier, revenue0]", sel.From)
	}
	wantSources := []int{0, 0, 0, 0, 1}
	for i, want := range wantSources {
		if sel.Columns[i].Path == nil || sel.Columns[i].Path.Source != want {
			t.Errorf("column %d path = %+v, want Source=%d", i, sel.Columns[i].Path, want)
		}
	}
	// WHERE s_suppkey = supplier_no AND total_revenue = (SELECT max(total_revenue) FROM revenue0)
	eq1 := sel.Where.Kids[0]
	if eq1.Path.Source != 0 || eq1.RightPath.Source != 1 {
		t.Errorf("join predicate sources = (%d, %d), want (0, 1)", eq1.Path.Source, eq1.RightPath.Source)
	}
	eq2 := sel.Where.Kids[1]
	if eq2.Path.Source != 1 {
		t.Errorf("total_revenue source = %d, want 1", eq2.Path.Source)
	}
	if len(sel.OrderBy) != 1 || sel.OrderBy[0].Path.Source != 0 {
		t.Errorf("ORDER BY source = %+v, want 0", sel.OrderBy)
	}

	// Round-trip through AppendSelect and re-parse with catalog.
	printed, err := AppendSelect(nil, sel)
	if err != nil {
		t.Fatalf("AppendSelect(Q15): %v", err)
	}
	var p2 Parser
	var st2 Statement
	if err := p2.ParseStatementWithCatalog(context.Background(), &st2, string(printed), catalog); err != nil {
		t.Fatalf("re-parse printed Q15: %v\nSQL:\n%s", err, printed)
	}
	if diff := diffTrees(sel, st2.Select); diff != "" {
		t.Fatalf("Q15 round-trip AST mismatch: %s\nSQL:\n%s", diff, printed)
	}
}

func TestCTELookupDeclaredReversedAndProjectedAliases(t *testing.T) {
	catalog := tpchQ15Catalog()

	// Reversed FROM order flips bound sources cleanly.
	const reversed = `WITH revenue0 (supplier_no, total_revenue) AS (
		SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey
	)
	SELECT s_suppkey, total_revenue
	FROM revenue0, supplier
	WHERE supplier_no = s_suppkey`
	var p Parser
	var st Statement
	if err := p.ParseStatementWithCatalog(context.Background(), &st, reversed, catalog); err != nil {
		t.Fatalf("reversed Q15: %v", err)
	}
	if st.Select.Columns[0].Path.Source != 1 || st.Select.Columns[1].Path.Source != 0 {
		t.Fatalf("reversed sources = (%d, %d), want (1, 0)",
			st.Select.Columns[0].Path.Source, st.Select.Columns[1].Path.Source)
	}

	// No explicit CTE alias list; SELECT projection aliases define exact membership.
	const projected = `WITH revenue0 AS (
		SELECT l_suppkey AS supplier_no, sum(l_extendedprice) AS total_revenue
		FROM lineitem GROUP BY l_suppkey
	)
	SELECT s_suppkey, total_revenue
	FROM supplier, revenue0
	WHERE s_suppkey = supplier_no`
	if err := p.ParseStatementWithCatalog(context.Background(), &st, projected, catalog); err != nil {
		t.Fatalf("projected-alias Q15: %v", err)
	}
	if st.Select.Columns[0].Path.Source != 0 || st.Select.Columns[1].Path.Source != 1 {
		t.Fatalf("projected sources = (%d, %d), want (0, 1)",
			st.Select.Columns[0].Path.Source, st.Select.Columns[1].Path.Source)
	}

	// Round-trip projected-alias query.
	printed, err := AppendSelect(nil, st.Select)
	if err != nil {
		t.Fatalf("AppendSelect(projected): %v", err)
	}
	var st2 Statement
	if err := p.ParseStatementWithCatalog(context.Background(), &st2, string(printed), catalog); err != nil {
		t.Fatalf("re-parse projected: %v\nSQL:\n%s", err, printed)
	}
}

func TestCTELookupDeclaredAcceptedVariants(t *testing.T) {
	catalog := tpchQ15Catalog()
	cases := []struct {
		name string
		sql  string
	}{
		{
			name: "shorter CTE alias list joined with declared table",
			sql:  `WITH c(p) AS (SELECT a, b FROM t) SELECT p, b, s_suppkey FROM supplier, c WHERE p = s_suppkey`,
		},
		{
			name: "VALUES CTE default column names",
			sql:  `WITH v AS (VALUES (1, 2), (3, 4)) SELECT column1, column2, s_suppkey FROM supplier, v WHERE s_suppkey = column1`,
		},
		{
			name: "VALUES CTE explicit alias list",
			sql:  `WITH v(k, amt) AS (VALUES (1, 2), (3, 4)) SELECT k, amt, s_suppkey FROM supplier, v WHERE s_suppkey = k`,
		},
		{
			name: "UNION CTE with known projection",
			sql:  `WITH u AS (SELECT a, b FROM t UNION ALL SELECT c, d FROM s) SELECT a, b, s_suppkey FROM supplier, u WHERE s_suppkey = a`,
		},
		{
			name: "FROM-level table column aliases override CTE names",
			sql:  `WITH c(x, y) AS (SELECT a, b FROM t) SELECT p, q, s_suppkey FROM supplier, c AS r(p, q) WHERE s_suppkey = p`,
		},
		{
			name: "FROM-level partial table column aliases keep remaining CTE names",
			sql:  `WITH c(x, y) AS (SELECT a, b FROM t) SELECT p, y, s_suppkey FROM supplier, c AS r(p) WHERE s_suppkey = p`,
		},
		{
			name: "reserved $doc and $key stay valid on CTE",
			sql:  `WITH c(x, y) AS (SELECT a, b FROM t) SELECT "$doc", "$key", x FROM c`,
		},
		{
			name: "CTE over undeclared table with explicit projection still resolves",
			sql:  `WITH c AS (SELECT x, y FROM unknown_tbl) SELECT x, s_suppkey FROM supplier, c WHERE s_suppkey = x`,
		},
		{
			name: "correlated subquery referencing outer CTE unqualified and qualified",
			sql:  `WITH c(supplier_no, rev) AS (SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey) SELECT supplier_no FROM c WHERE EXISTS (SELECT 1 FROM supplier WHERE s_suppkey = supplier_no AND s_acctbal < c.rev)`,
		},
		{
			name: "nested WITH shadowing outer CTE uses exact definition identity",
			sql:  `WITH c(outer_col) AS (SELECT id FROM t) SELECT d.s_suppkey FROM (WITH c(inner_col) AS (SELECT id FROM s) SELECT inner_col, s_suppkey FROM supplier, c WHERE s_suppkey = inner_col) d`,
		},
		{
			name: "outer CTE and inner shadowed CTE both bind strictly",
			sql:  `WITH c(outer_col) AS (SELECT id FROM t) SELECT outer_col, (WITH c(inner_col) AS (SELECT id FROM s) SELECT inner_col FROM c, supplier WHERE s_suppkey = inner_col) AS inner_val FROM c, supplier WHERE s_suppkey = outer_col`,
		},
		{
			name: "DML RETURNING explicit columns resolves",
			sql:  `WITH d AS (DELETE FROM t RETURNING id, a) SELECT id, a, s_suppkey FROM supplier, d WHERE s_suppkey = id`,
		},
		{
			name: "explicit alias on wildcard CTE resolves known alias",
			sql:  `WITH c(first_col, second_col) AS (SELECT * FROM unknown_tbl) SELECT first_col, second_col FROM c`,
		},
		{
			name: "CTE self-chain resolves earlier sibling",
			sql:  `WITH c1(k) AS (SELECT id FROM t), c2(v) AS (SELECT id FROM s) SELECT k, v, s_suppkey FROM supplier, c1, c2 WHERE s_suppkey = k AND k = v`,
		},
		{
			name: "deferred scalar subquery referencing sibling CTE and supplier",
			sql:  `WITH c(k, amt) AS (SELECT id, a FROM t) SELECT s_suppkey, (SELECT max(amt) FROM c) AS mx FROM supplier, c WHERE s_suppkey = k`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p Parser
			var st Statement
			if err := p.ParseStatementWithCatalog(context.Background(), &st, tc.sql, catalog); err != nil {
				t.Fatalf("%s: %v", tc.sql, err)
			}
		})
	}
}

func TestCTELookupDeclaredAmbiguousAndUndefined(t *testing.T) {
	catalog := tpchQ15Catalog()

	ambiguousCases := []struct {
		name string
		sql  string
		col  string
	}{
		{
			name: "CTE explicit alias collides with table",
			sql:  `WITH c(s_suppkey, total_revenue) AS (SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey) SELECT s_suppkey FROM supplier, c WHERE s_suppkey = total_revenue`,
			col:  "s_suppkey",
		},
		{
			name: "CTE projected name collides with table",
			sql:  `WITH c AS (SELECT id, a FROM t) SELECT id FROM s, c WHERE a = d`,
			col:  "id",
		},
		{
			name: "two CTEs share unqualified column",
			sql:  `WITH c1(k) AS (SELECT id FROM t), c2(k) AS (SELECT id FROM s) SELECT k FROM c1, c2`,
			col:  "k",
		},
		{
			name: "explicit alias on wildcard CTE collides with table",
			sql:  `WITH c(s_suppkey, other) AS (SELECT * FROM unknown_tbl) SELECT s_suppkey FROM supplier, c`,
			col:  "s_suppkey",
		},
	}
	for _, tc := range ambiguousCases {
		t.Run(tc.name, func(t *testing.T) {
			var p Parser
			var st Statement
			err := p.ParseStatementWithCatalog(context.Background(), &st, tc.sql, catalog)
			var amb *AmbiguousColumnError
			if !errors.As(err, &amb) || amb.Msg != `column reference "`+tc.col+`" is ambiguous` {
				t.Fatalf("%s: err=%v, want ambiguous column %q", tc.sql, err, tc.col)
			}
		})
	}

	undefinedCases := []struct {
		name string
		sql  string
		msg  string
	}{
		{
			name: "qualified missing column on CTE",
			sql:  `WITH c(supplier_no, total_revenue) AS (SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey) SELECT c.nope FROM c`,
			msg:  `column c.nope does not exist`,
		},
		{
			name: "unqualified missing column on single CTE",
			sql:  `WITH c(supplier_no, total_revenue) AS (SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey) SELECT nope FROM c`,
			msg:  `column "nope" does not exist`,
		},
		{
			name: "overridden original name is undefined after CTE alias list",
			sql:  `WITH c(p) AS (SELECT a, b FROM t) SELECT c.a FROM c`,
			msg:  `column c.a does not exist`,
		},
		{
			name: "overridden CTE name is undefined after FROM alias list",
			sql:  `WITH c(x, y) AS (SELECT a, b FROM t) SELECT r.x FROM c AS r(p, q)`,
			msg:  `column r.x does not exist`,
		},
		{
			name: "missing column across table and known CTE",
			sql:  `WITH c(supplier_no, total_revenue) AS (SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey) SELECT nope FROM supplier, c`,
			msg:  `column "nope" does not exist`,
		},
		{
			name: "correlated subquery missing qualified outer CTE column",
			sql:  `WITH c(supplier_no) AS (SELECT id FROM t) SELECT supplier_no FROM c WHERE EXISTS (SELECT 1 FROM supplier WHERE s_suppkey = c.nope)`,
			msg:  `column c.nope does not exist`,
		},
		{
			name: "VALUES CTE original column1 undefined when renamed",
			sql:  `WITH v(k, amt) AS (VALUES (1, 2)) SELECT v.column1 FROM v`,
			msg:  `column v.column1 does not exist`,
		},
	}
	for _, tc := range undefinedCases {
		t.Run(tc.name, func(t *testing.T) {
			var p Parser
			var st Statement
			err := p.ParseStatementWithCatalog(context.Background(), &st, tc.sql, catalog)
			var undef *UndefinedColumnError
			if !errors.As(err, &undef) || undef.Msg != tc.msg || !errors.Is(err, ErrUndefinedColumn) {
				t.Fatalf("%s: err=%v, want %q", tc.sql, err, tc.msg)
			}
		})
	}
}

func TestCTELookupDeclaredOpaqueRemainsUnchecked(t *testing.T) {
	catalog := tpchQ15Catalog()

	// Unqualified column against table + opaque CTE must NOT bind via declarations
	// (stays unchecked and falls back to the multi-table qualification error).
	uncheckedMulti := []struct {
		name string
		sql  string
	}{
		{
			name: "bare star over undeclared table",
			sql:  `WITH c AS (SELECT * FROM unknown_tbl) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "partial star projection",
			sql:  `WITH c AS (SELECT l_suppkey, * FROM lineitem) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "star CTE with shorter explicit alias list",
			sql:  `WITH c(first_col) AS (SELECT * FROM unknown_tbl) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "TABLE operand CTE",
			sql:  `WITH c AS (TABLE unknown_tbl) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "UNION with deferred arity",
			sql:  `WITH c AS (SELECT id FROM t UNION ALL TABLE unknown_tbl) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "unaliased aggregate output",
			sql:  `WITH c AS (SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "unaliased constant expression output",
			sql:  `WITH c AS (SELECT 1, 2) SELECT s_suppkey FROM supplier, c`,
		},
		{
			name: "DML CTE with RETURNING *",
			sql:  `WITH d AS (DELETE FROM t RETURNING *) SELECT s_suppkey FROM supplier, d`,
		},
		{
			name: "FROM over-arity alias list stays unchecked",
			sql:  `WITH c(x, y) AS (SELECT a, b FROM t) SELECT s_suppkey FROM supplier, c AS r(p, q, extra)`,
		},
	}
	for _, tc := range uncheckedMulti {
		t.Run(tc.name, func(t *testing.T) {
			var p Parser
			var st Statement
			err := p.ParseStatementWithCatalog(context.Background(), &st, tc.sql, catalog)
			if err == nil || !strings.Contains(err.Error(), "is unqualified and the statement declares 2 tables") {
				t.Fatalf("%s: err=%v, want unqualified multi-table error (ColumnUnchecked)", tc.sql, err)
			}
		})
	}

	// Single opaque CTE must allow arbitrary qualified and unqualified names.
	uncheckedSingle := []string{
		`WITH c AS (SELECT * FROM unknown_tbl) SELECT anything, c.other FROM c`,
		`WITH c(first_col) AS (SELECT * FROM unknown_tbl) SELECT anything, c.other FROM c`,
		`WITH c AS (TABLE unknown_tbl) SELECT anything FROM c`,
		`WITH d AS (DELETE FROM t RETURNING *) SELECT anything FROM d`,
		`WITH d AS (DELETE FROM t) SELECT anything FROM d`,
	}
	for _, sql := range uncheckedSingle {
		var p Parser
		var st Statement
		if err := p.ParseStatementWithCatalog(context.Background(), &st, sql, catalog); err != nil {
			t.Errorf("%s: unexpected error on opaque CTE: %v", sql, err)
		}
	}
}

func TestCTELookupDeclaredParserReuse(t *testing.T) {
	catalog := tpchQ15Catalog()
	var p Parser
	var st Statement

	const first = `WITH revenue0 (supplier_no, total_revenue) AS (
		SELECT l_suppkey, sum(l_extendedprice) FROM lineitem GROUP BY l_suppkey
	)
	SELECT s_suppkey, total_revenue FROM supplier, revenue0 WHERE s_suppkey = supplier_no`
	if err := p.ParseStatementWithCatalog(context.Background(), &st, first, catalog); err != nil {
		t.Fatalf("first parse: %v", err)
	}

	const second = `WITH revenue0 (other_col) AS (SELECT id FROM t) SELECT revenue0.supplier_no FROM revenue0`
	err := p.ParseStatementWithCatalog(context.Background(), &st, second, catalog)
	var undef *UndefinedColumnError
	if !errors.As(err, &undef) || undef.Msg != `column revenue0.supplier_no does not exist` {
		t.Fatalf("second parse leaked prior CTE schema: err=%v", err)
	}

	// Plain ParseStatement without catalog still behaves identically.
	if err := p.ParseStatement(&st, `WITH c(a) AS (SELECT id FROM t) SELECT c.nope FROM c`); err != nil {
		t.Fatalf("catalog-less parse rejected unchecked column: %v", err)
	}
}
