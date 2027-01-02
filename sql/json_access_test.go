package sql

import (
	"errors"
	"testing"
)

func TestJSONAccessCompiledPathsAndEquality(t *testing.T) {
	for _, source := range []string{
		`SELECT * FROM documents WHERE "$doc"->>'city' = 'Lisbon'`,
		`SELECT * FROM documents WHERE documents."$doc"->>'city' = 'Lisbon'`,
		`SELECT * FROM documents d WHERE d."$doc"->>'city' = 'Lisbon'`,
		`SELECT * FROM documents WHERE 'Lisbon' = "$doc"->>'city'`,
	} {
		stmt, err := Parse(source)
		if err != nil {
			t.Fatalf("%s: %v", source, err)
		}
		if stmt.Where.Kind != ExprCompare || stmt.Where.Path.Spec() != "city" || stmt.Where.Path.Source != 0 {
			t.Fatalf("not the native path predicate: %s", stmt.dump())
		}
	}
	stmt, err := Parse(`SELECT d."$doc"->'address'->>'city', "$doc"->'items'->>'name' FROM documents d`)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"address.city", "items.name"} {
		s := stmt.Columns[i].Scalar
		if s.Kind != ScalarCast || s.Cast != ScalarCastText || s.Left.Path.Spec() != want || s.Left.Path.Source != 0 {
			t.Fatalf("column %d: %s", i, stmt.dump())
		}
	}
	for _, literal := range []string{"92", "-1", "true", "false", "{}", "[]"} {
		stmt, err := Parse(`SELECT * FROM documents WHERE "$doc"->>'value' = '` + literal + `'`)
		if err != nil {
			t.Fatal(err)
		}
		if stmt.Where.Kind != ExprScalarCompare {
			t.Fatalf("unsafe conversion removal for %q", literal)
		}
	}
}

func TestJSONAccessRejectsUnsupportedAndIncomplete(t *testing.T) {
	for _, source := range []string{
		`SELECT "$doc"->>? FROM documents`,
		`SELECT "$doc"->>-1 FROM documents`,
		`SELECT "$doc"->>'0' FROM documents`,
		`SELECT "$doc"->>1.5 FROM documents`,
		`SELECT "$doc"->>'a'->>'b' FROM documents`,
		`SELECT absent."$doc"->>'city' FROM documents`,
		`SELECT "$doc"->>'city' FROM documents a JOIN documents b ON a.id=b.id`,
	} {
		if _, err := Parse(source); err == nil {
			t.Fatalf("accepted %s", source)
		}
	}
}

func TestJSONAccessWarmParserZeroAlloc(t *testing.T) {
	var p Parser
	var stmt SelectStmt
	for _, source := range []string{
		`SELECT * FROM documents WHERE "$doc"->>'city' = 'Lisbon'`,
		`SELECT "$doc"->'items'->>'name' FROM documents WHERE "$doc"->>'score' = ?`,
	} {
		run := func() {
			if err := p.Parse(&stmt, source); err != nil {
				t.Fatal(err)
			}
		}
		run()
		run()
		if n := testing.AllocsPerRun(100, run); n != 0 {
			t.Fatalf("%s: %g allocations", source, n)
		}
	}
}

func TestJSONHashArrowOperators(t *testing.T) {
	tests := []struct {
		name     string
		sql      string
		wantFunc string
		wantArgs []string
	}{
		{
			name:     "hash_arrow_pg_array",
			sql:      `SELECT doc #> '{a,b}' FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_text_pg_array",
			sql:      `SELECT doc #>> '{a,b}' FROM docs`,
			wantFunc: "jsonb_extract_path_text",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_arrow_quoted_and_index",
			sql:      `SELECT doc #> '{items,0,"key,1"}' FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: []string{"items", "0", "key,1"},
		},
		{
			name:     "hash_arrow_escaped_quote",
			sql:      `SELECT doc #> '{a,"b\"c"}' FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: []string{"a", `b"c`},
		},
		{
			name:     "hash_arrow_empty_path",
			sql:      `SELECT doc #> '{}' FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: nil,
		},
		{
			name:     "hash_arrow_array_constructor",
			sql:      `SELECT doc #> ARRAY['a', 'b'] FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_text_array_constructor_cast",
			sql:      `SELECT doc #>> ARRAY['a', 'b']::text[] FROM docs`,
			wantFunc: "jsonb_extract_path_text",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_arrow_pg_array_cast",
			sql:      `SELECT doc #> '{a,b}'::text[] FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_arrow_no_spaces",
			sql:      `SELECT doc#>'{a,b}' FROM docs`,
			wantFunc: "jsonb_extract_path",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_text_no_spaces",
			sql:      `SELECT doc#>>'{a,b}' FROM docs`,
			wantFunc: "jsonb_extract_path_text",
			wantArgs: []string{"a", "b"},
		},
		{
			name:     "hash_text_on_jsonb_cast",
			sql:      `SELECT '{"a":{"b":1}}'::jsonb #>> '{a,b}' FROM docs`,
			wantFunc: "jsonb_extract_path_text",
			wantArgs: []string{"a", "b"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := Parse(tc.sql)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.sql, err)
			}
			checkStatementInvariants(t, stmt)
			sc := stmt.Columns[0].Scalar
			if sc == nil || sc.Kind != ScalarFunc || sc.Value.Text != tc.wantFunc {
				t.Fatalf("col0 = %+v, want ScalarFunc %q", sc, tc.wantFunc)
			}
			if len(sc.Whens) != 1+len(tc.wantArgs) {
				t.Fatalf("argc = %d, want %d", len(sc.Whens), 1+len(tc.wantArgs))
			}
			for i, want := range tc.wantArgs {
				arg := sc.Whens[i+1].Result
				if arg == nil || arg.Kind != ScalarLiteral || arg.Value.Kind != OperandString || arg.Value.Text != want {
					t.Fatalf("arg[%d] = %+v, want string %q", i, arg, want)
				}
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

	// WHERE predicate and chained arrow after hash-arrow.
	for _, src := range []string{
		`SELECT id FROM docs WHERE doc #>> '{a,b}' = 'foo'`,
		`SELECT id FROM docs WHERE doc #> '{a,b}' = '{"c":1}'::jsonb`,
		`SELECT doc #> '{a}' -> 'b' FROM docs`,
		`SELECT doc #> '{a}' #>> '{b,c}' FROM docs`,
		`SELECT 5 # 3 FROM docs`,
		`SELECT a <#> b FROM docs`,
	} {
		stmt, err := Parse(src)
		if err != nil {
			t.Fatalf("Parse(%q): %v", src, err)
		}
		checkStatementInvariants(t, stmt)
	}

	// Malformed array literals return InvalidTextRepresentationError.
	for _, bad := range []string{
		`SELECT doc #> '{a,b' FROM docs`,
		`SELECT doc #> 'a,b' FROM docs`,
		`SELECT doc #> '{a,,b}' FROM docs`,
		`SELECT doc #> '{"unterminated}' FROM docs`,
	} {
		_, err := Parse(bad)
		var inv *InvalidTextRepresentationError
		if !errors.As(err, &inv) {
			t.Fatalf("%q: err = %T %v, want InvalidTextRepresentationError", bad, err, err)
		}
	}

	// Unsupported operand shapes return FeatureNotSupportedError.
	for _, bad := range []string{
		`SELECT doc #> ? FROM docs`,
		`SELECT 1 #> '{a}' FROM docs`,
	} {
		_, err := Parse(bad)
		var unsup *FeatureNotSupportedError
		if !errors.As(err, &unsup) {
			t.Fatalf("%q: err = %T %v, want FeatureNotSupportedError", bad, err, err)
		}
	}

	// Warm parse is zero-allocation.
	var p Parser
	var stmt SelectStmt
	const src = `SELECT doc #> '{a,b}' FROM docs WHERE doc #>> '{x,y}' = 'z'`
	run := func() {
		if err := p.Parse(&stmt, src); err != nil {
			t.Fatal(err)
		}
	}
	run()
	run()
	if n := testing.AllocsPerRun(100, run); n != 0 {
		t.Fatalf("%s: %g allocations, want 0", src, n)
	}
}
