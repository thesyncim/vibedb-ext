package sql

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestPG18V0150TableColumnAliasLists(t *testing.T) {
	cases := []struct {
		name        string
		src         string
		wantAlias   string
		wantHas     bool
		wantColumns []string
	}{
		{
			name:        "AS alias with column list",
			src:         `SELECT a.c1, a.c2 FROM t AS a (c1, c2)`,
			wantAlias:   "a",
			wantHas:     true,
			wantColumns: []string{"c1", "c2"},
		},
		{
			name:        "bare alias with column list",
			src:         `SELECT a.c1, a.c2 FROM t a (c1, c2)`,
			wantAlias:   "a",
			wantHas:     true,
			wantColumns: []string{"c1", "c2"},
		},
		{
			name:        "quoted column aliases",
			src:         `SELECT a.x FROM t AS a ("x", "order")`,
			wantAlias:   "a",
			wantHas:     true,
			wantColumns: []string{"x", "order"},
		},
		{
			name:        "derived SELECT with column alias list",
			src:         `SELECT d.x, d.y FROM (SELECT id, name FROM docs) AS d (x, y)`,
			wantAlias:   "d",
			wantHas:     true,
			wantColumns: []string{"x", "y"},
		},
		{
			name:        "derived SELECT bare alias with column list",
			src:         `SELECT d.x FROM (SELECT id FROM docs) d (x)`,
			wantAlias:   "d",
			wantHas:     true,
			wantColumns: []string{"x"},
		},
		{
			name:        "derived TABLE with column alias list",
			src:         `SELECT s.a, s.b FROM (TABLE int2_tbl) AS s (a, b)`,
			wantAlias:   "s",
			wantHas:     true,
			wantColumns: []string{"a", "b"},
		},
		{
			name:        "plain table named unnest with alias list",
			src:         `SELECT u.c1 FROM unnest AS u (c1, c2)`,
			wantAlias:   "u",
			wantHas:     true,
			wantColumns: []string{"c1", "c2"},
		},
		{
			name:        "VALUES with AS column alias list",
			src:         `SELECT v.x, v.y FROM (VALUES (1, 2), (3, 4)) AS v (x, y)`,
			wantAlias:   "v",
			wantHas:     true,
			wantColumns: nil, // VALUES renames query.Columns / Set.Outputs directly
		},
		{
			name:        "VALUES with bare column alias list",
			src:         `SELECT v.x, v.y FROM (VALUES (1, 2)) v (x, y)`,
			wantAlias:   "v",
			wantHas:     true,
			wantColumns: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := Parse(tc.src)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.src, err)
			}
			ref := &stmt.From[0]
			if ref.Alias != tc.wantAlias || ref.HasAlias != tc.wantHas {
				t.Fatalf("alias = %q/%v, want %q/%v", ref.Alias, ref.HasAlias, tc.wantAlias, tc.wantHas)
			}
			if !slices.Equal(ref.ColumnAliases, tc.wantColumns) {
				t.Fatalf("ColumnAliases = %v, want %v", ref.ColumnAliases, tc.wantColumns)
			}
			if ref.ColumnAliasCount != len(tc.wantColumns) {
				t.Fatalf("ColumnAliasCount = %d, want %d", ref.ColumnAliasCount, len(tc.wantColumns))
			}
			if err := checkPrint(t, stmt, tc.src, false); err != nil {
				t.Fatalf("AppendSelect round-trip refused: %v", err)
			}
			printed, err := AppendSelect(nil, stmt)
			if err != nil {
				t.Fatalf("AppendSelect: %v", err)
			}
			for _, col := range tc.wantColumns {
				if !strings.Contains(string(printed), `"`+col+`"`) {
					t.Fatalf("printed SQL %q missing column alias %q", printed, col)
				}
			}
		})
	}
}

func TestPG18V0150ParenthesizedDerivedTables(t *testing.T) {
	valid := []string{
		`SELECT ss.id FROM ((SELECT id FROM docs)) ss`,
		`SELECT ss.id FROM (((SELECT id FROM docs))) AS ss`,
		`SELECT ss.x FROM ((SELECT 1 AS x UNION SELECT 2 AS x)) ss`,
		`SELECT ss.a FROM ((VALUES (1, 2))) AS ss (a, b)`,
		`SELECT ss.id FROM ((TABLE docs)) AS ss`,
		`SELECT o.id, ss.x FROM o CROSS JOIN LATERAL ((SELECT o.id AS x FROM i)) ss`,
		`SELECT d.x FROM ((SELECT 1 AS x) ORDER BY 1 LIMIT 1) d`,
	}
	for _, src := range valid {
		t.Run(src, func(t *testing.T) {
			stmt, err := Parse(src)
			if err != nil {
				t.Fatalf("Parse(%q): %v", src, err)
			}
			if err := checkPrint(t, stmt, src, false); err != nil {
				t.Fatalf("AppendSelect round-trip refused: %v", err)
			}
		})
	}

	invalid := []string{
		`SELECT * FROM () AS d`,
		`SELECT * FROM (()) AS d`,
		`SELECT * FROM ((())) AS d`,
		`SELECT * FROM (docs) AS d`,
		`SELECT * FROM ((docs)) AS d`,
		`SELECT * FROM ((1 + 2)) AS d`,
		`SELECT * FROM ((SELECT 1) AS d`,
	}
	for _, src := range invalid {
		t.Run("reject/"+src, func(t *testing.T) {
			if _, err := Parse(src); err == nil {
				t.Fatalf("expected Parse(%q) to fail", src)
			}
		})
	}

	// Nesting bound must still reject deeply parenthesized derived tables.
	tooDeep := `SELECT * FROM ` + strings.Repeat("(", maxSubqueryDepth+2) + `SELECT 1` + strings.Repeat(")", maxSubqueryDepth+2) + ` AS d`
	if _, err := Parse(tooDeep); err == nil || !strings.Contains(err.Error(), "subqueries nest deeper") {
		t.Fatalf("expected nesting bound error, got %v", err)
	}
}

func TestPG18V0150NumericRadixAndUnderscoreLiterals(t *testing.T) {
	valid := []struct {
		src  string
		want string
	}{
		{`0x0`, "0x0"},
		{`0x1aF9`, "0x1aF9"},
		{`0X1_a_F`, "0X1_a_F"},
		{`0x_10`, "0x_10"},
		{`-0x10`, "-0x10"},
		{`0o0`, "0o0"},
		{`0o755`, "0o755"},
		{`0O7_5_5`, "0O7_5_5"},
		{`0o_7`, "0o_7"},
		{`-0o7`, "-0o7"},
		{`0b0`, "0b0"},
		{`0b1010`, "0b1010"},
		{`0B10_10`, "0B10_10"},
		{`0b_1`, "0b_1"},
		{`-0b11`, "-0b11"},
		{`1_000_000`, "1_000_000"},
		{`0_0`, "0_0"},
		{`0_1`, "0_1"},
		{`1_000.000_1`, "1_000.000_1"},
		{`1_0e+1_0`, "1_0e+1_0"},
		{`1e-1_2`, "1e-1_2"},
		{`123456789012345678_90`, "123456789012345678_90"},
		{`0x123456789abcdef0_1234`, "0x123456789abcdef0_1234"},
	}
	for _, tc := range valid {
		t.Run(tc.src, func(t *testing.T) {
			simd := lexAllTokens(tc.src)
			scalar := lexAllTokensScalar(tc.src)
			if !slices.Equal(simd, scalar) {
				t.Fatalf("SIMD/scalar mismatch: got %+v vs %+v", simd, scalar)
			}
			if len(simd) != 2 || simd[0].kind != tokNumber || simd[0].text != tc.want {
				t.Fatalf("tokens = %+v, want single tokNumber %q", simd, tc.want)
			}
			sql := "SELECT " + tc.src
			stmt, err := Parse(sql)
			if err != nil {
				t.Fatalf("Parse(%q): %v", sql, err)
			}
			if err := checkPrint(t, stmt, sql, false); err != nil {
				t.Fatalf("AppendSelect(%q) refused: %v", sql, err)
			}
		})
	}

	invalid := []string{
		`0x`, `0x_`, `0x1_`, `0x1__2`, `0x1g`,
		`0o`, `0o_`, `0o8`, `0o7_`, `0o7__1`, `0o78`,
		`0b`, `0b_`, `0b2`, `0b1_`, `0b1__0`, `0b12`,
		`007`, `00_1`, `1_`, `1__2`, `1_.5`, `1._5`, `1.5_`, `1e_5`, `1e5_`, `1.`, `1e`, `1x`,
	}
	for _, lit := range invalid {
		t.Run("invalid/"+lit, func(t *testing.T) {
			simd := lexAllTokens(lit)
			scalar := lexAllTokensScalar(lit)
			if !slices.Equal(simd, scalar) {
				t.Fatalf("SIMD/scalar mismatch for %q: %+v vs %+v", lit, simd, scalar)
			}
			if len(simd) == 0 || simd[0].kind != tokError {
				t.Fatalf("expected tokError for %q, got %+v", lit, simd)
			}
		})
	}

	// Ensure zero allocations on radix & underscore literals.
	if a := testing.AllocsPerRun(100, func() {
		if benchLexAll("SELECT 0x1_a, 0o7_5, 0b10_1, 1_000_000.50_0, 1e1_0") == 0 {
			t.Fatal("no tokens")
		}
	}); a != 0 {
		t.Fatalf("radix/underscore lex allocated %.2f times", a)
	}
}

func TestPG18V0150SubqueriesInScalarPredicateAndReturning(t *testing.T) {
	selects := []string{
		`SELECT 1 IN (SELECT 1)`,
		`SELECT 1 NOT IN (SELECT 1)`,
		`SELECT (a + 1) IN (SELECT b FROM u) FROM t`,
		`SELECT (a) IN (SELECT b FROM u) FROM t`,
		`SELECT EXISTS(SELECT 1)`,
		`SELECT EXISTS(SELECT 1) AS e`,
		`SELECT NOT EXISTS(SELECT 1)`,
		`SELECT EXISTS((SELECT 1))`,
		`SELECT EXISTS(VALUES (1))`,
		`SELECT 1 IN ((SELECT 1))`,
		`SELECT 1 IN (VALUES (1), (2))`,
		`SELECT * FROM t WHERE 1 IN (SELECT 1)`,
		`SELECT * FROM t WHERE 1 NOT IN (SELECT x FROM u)`,
		`SELECT * FROM t WHERE (a + 1) IN (SELECT x FROM u WHERE u.id = t.id)`,
		`SELECT * FROM t WHERE f1 IN (VALUES (1), (2))`,
		`SELECT * FROM t WHERE f1 IN ((SELECT x FROM u))`,
		`SELECT * FROM t WHERE EXISTS((SELECT 1 FROM u WHERE u.id = t.id))`,
		`SELECT *, f1 IN (SELECT x FROM u) FROM t`,
		`SELECT *, f1 IN (SELECT x FROM u WHERE u.id = t.id) FROM t`,
	}
	for _, src := range selects {
		t.Run(src, func(t *testing.T) {
			stmt, err := Parse(src)
			if err != nil {
				t.Fatalf("Parse(%q): %v", src, err)
			}
			if err := checkPrint(t, stmt, src, false); err != nil {
				t.Fatalf("AppendSelect(%q) refused: %v", src, err)
			}
		})
	}

	// JOIN ON subquery remains a typed FeatureNotSupportedError (0A000).
	for _, src := range []string{
		`SELECT * FROM a JOIN b ON 1 IN (SELECT 1)`,
		`SELECT * FROM a JOIN b ON a.id IN (VALUES (1))`,
	} {
		_, err := Parse(src)
		var unsupported *FeatureNotSupportedError
		if !errors.As(err, &unsupported) {
			t.Fatalf("Parse(%q) = %T %v, want *FeatureNotSupportedError", src, err, err)
		}
	}

	// RETURNING *, f1 IN (SELECT ...) and 1 IN (SELECT ...) across INSERT/UPDATE/DELETE.
	mutations := []string{
		`INSERT INTO t (f1) VALUES (1) RETURNING *, f1 IN (SELECT 1)`,
		`INSERT INTO t (f1) VALUES (1) RETURNING *, 1 IN (SELECT 1)`,
		`INSERT INTO t (f1) VALUES (1) RETURNING *, EXISTS(SELECT 1)`,
		`INSERT INTO t (f1) VALUES (1) RETURNING *, f1 IN (SELECT x FROM u WHERE u.id = t.f1)`,
		`UPDATE t SET f1 = 2 RETURNING *, f1 IN (SELECT 1)`,
		`DELETE FROM t RETURNING *, f1 IN (SELECT 1)`,
	}
	for _, src := range mutations {
		t.Run(src, func(t *testing.T) {
			stmt, err := ParseStatement(src)
			if err != nil {
				t.Fatalf("ParseStatement(%q): %v", src, err)
			}
			var ret *SelectStmt
			switch stmt.Kind {
			case KindInsert:
				ret = stmt.Insert.Returning
			case KindUpdate:
				ret = stmt.Update.Returning
			case KindDelete:
				ret = stmt.Delete.Returning
			}
			if ret == nil || len(ret.Columns) != 2 {
				t.Fatalf("unexpected RETURNING AST for %q: %+v", src, ret)
			}
			if err := checkPrint(t, ret, src, false); err != nil {
				t.Fatalf("AppendSelect(RETURNING) for %q refused: %v", src, err)
			}
		})
	}
}

func TestPG18V0150EmptyCreateTableAndDatabaseDDL(t *testing.T) {
	// Zero-column CREATE TABLE t () sets EmptyColumnList with nil Columns.
	stmt, err := ParseStatement(`CREATE TABLE t ()`)
	if err != nil {
		t.Fatalf("ParseStatement(CREATE TABLE t ()): %v", err)
	}
	if stmt.Kind != KindCreateTable || stmt.CreateTable == nil {
		t.Fatalf("unexpected stmt: %+v", stmt)
	}
	if !stmt.CreateTable.EmptyColumnList || len(stmt.CreateTable.Columns) != 0 {
		t.Fatalf("CreateTable = %+v, want EmptyColumnList=true and 0 columns", stmt.CreateTable)
	}

	// Schemaless CREATE TABLE t leaves EmptyColumnList false.
	stmt, err = ParseStatement(`CREATE TABLE t`)
	if err != nil {
		t.Fatalf("ParseStatement(CREATE TABLE t): %v", err)
	}
	if stmt.CreateTable.EmptyColumnList {
		t.Fatalf("schemaless CREATE TABLE t unexpectedly set EmptyColumnList")
	}

	// Optional ALL quantifier inside aggregates (2,093 sqllogictest random/ errors).
	for _, src := range []string{
		`SELECT MIN(ALL - + 32) FROM t`,
		`SELECT COUNT(ALL x) FROM t`,
		`SELECT SUM(ALL x) FROM t`,
		`SELECT AVG(ALL x) FROM t`,
		`SELECT MAX(ALL x) FROM t`,
	} {
		sel, err := Parse(src)
		if err != nil {
			t.Fatalf("Parse(%q): %v", src, err)
		}
		if err := checkPrint(t, sel, src, false); err != nil {
			t.Fatalf("AppendSelect(%q) refused: %v", src, err)
		}
	}

	// Valid DROP DATABASE / CREATE DATABASE return typed FeatureNotSupportedError (0A000).
	for _, src := range []string{
		`DROP DATABASE mydb`,
		`DROP DATABASE IF EXISTS mydb`,
		`DROP DATABASE IF EXISTS mydb WITH (FORCE)`,
		`CREATE DATABASE mydb`,
		`CREATE DATABASE "my db"`,
		`CREATE DATABASE mydb WITH ENCODING = 'UTF8' TEMPLATE = template0 CONNECTION LIMIT = -1`,
		`CREATE DATABASE mydb OWNER bob`,
	} {
		_, err := ParseStatement(src)
		var unsupported *FeatureNotSupportedError
		if !errors.As(err, &unsupported) {
			t.Fatalf("ParseStatement(%q) = %T %v, want *FeatureNotSupportedError", src, err, err)
		}
	}

	// Malformed DROP DATABASE / CREATE DATABASE remain ParseError (42601).
	for _, src := range []string{
		`DROP DATABASE`,
		`DROP DATABASE IF EXISTS`,
		`DROP DATABASE mydb WITH (BAD)`,
		`CREATE DATABASE`,
		`CREATE DATABASE ""`,
		`CREATE DATABASE mydb WITH ENCODING =`,
		`CREATE DATABASE mydb WITH CONNECTION = 5`,
	} {
		_, err := ParseStatement(src)
		var unsupported *FeatureNotSupportedError
		if errors.As(err, &unsupported) {
			t.Fatalf("malformed %q returned FeatureNotSupportedError: %v", src, err)
		}
		var parseErr *ParseError
		if !errors.As(err, &parseErr) {
			t.Fatalf("ParseStatement(%q) = %T %v, want *ParseError", src, err, err)
		}
	}
}

func TestPG18V0150ArrayColumnSQLTypePreserved(t *testing.T) {
	ddl := `CREATE TABLE arr_tbl (
		tags TEXT[],
		nums BIGINT[],
		ints INTEGER[],
		smalls SMALLINT[],
		flags BOOLEAN[],
		amts NUMERIC(10, 2)[],
		ids UUID[],
		ts TIMESTAMPTZ[],
		docs JSONB[],
		names VARCHAR[],
		codes VARCHAR(8)[],
		times TIME(3)[],
		vecs VECTOR(3)[],
		raw ARRAY
	)`
	stmt, err := ParseStatement(ddl)
	if err != nil {
		t.Fatalf("ParseStatement(arr_tbl): %v", err)
	}
	want := []string{
		"TEXT[]",
		"BIGINT[]",
		"INTEGER[]",
		"SMALLINT[]",
		"BOOLEAN[]",
		"NUMERIC(10,2)[]",
		"UUID[]",
		"TIMESTAMPTZ[]",
		"JSONB[]",
		"VARCHAR[]",
		"VARCHAR(8)[]",
		"TIME(3)[]",
		"VECTOR(3)[]",
		"",
	}
	cols := stmt.CreateTable.Columns
	if len(cols) != len(want) {
		t.Fatalf("len(Columns) = %d, want %d", len(cols), len(want))
	}
	for i, w := range want {
		if cols[i].Type&TypeArray == 0 {
			t.Errorf("col %d (%s): Type = %v, want TypeArray", i, cols[i].Path.Segments[0].Key, cols[i].Type)
		}
		if cols[i].SQLType != w {
			t.Errorf("col %d (%s): SQLType = %q, want %q", i, cols[i].Path.Segments[0].Key, cols[i].SQLType, w)
		}
	}

	// ScalarExpr.CastTypeName distinguishes jsonb from json (F8 PR #2947).
	if got := (&ScalarExpr{Kind: ScalarCast, Cast: ScalarCastJSON, CastHint: ScalarCastHintJSONB}).CastTypeName(); got != "jsonb" {
		t.Fatalf("CastTypeName(jsonb) = %q, want %q", got, "jsonb")
	}
	if got := (&ScalarExpr{Kind: ScalarCast, Cast: ScalarCastJSON}).CastTypeName(); got != "json" {
		t.Fatalf("CastTypeName(json) = %q, want %q", got, "json")
	}
}
