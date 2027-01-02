package sql

import (
	"strings"
	"testing"
)

func TestE1bScalarFuncNamesRegistered(t *testing.T) {
	tests := []struct {
		name string
		sql  string
		args int
	}{
		// pg_trgm 1.6
		{"strict_word_similarity", `SELECT strict_word_similarity('a', 'b') FROM t`, 2},
		{"show_limit", `SELECT show_limit() FROM t`, 0},
		{"set_limit", `SELECT set_limit(0.5) FROM t`, 1},
		// fuzzystrmatch 1.2
		{"difference", `SELECT difference('a', 'b') FROM t`, 2},
		{"metaphone", `SELECT metaphone('smith', 4) FROM t`, 2},
		{"daitch_mokotoff", `SELECT daitch_mokotoff('smith') FROM t`, 1},
		{"text_soundex", `SELECT text_soundex('smith') FROM t`, 1},
		// citext 1.8
		{"citext_lt", `SELECT citext_lt('a', 'b') FROM t`, 2},
		{"citext_le", `SELECT citext_le('a', 'b') FROM t`, 2},
		{"citext_gt", `SELECT citext_gt('a', 'b') FROM t`, 2},
		{"citext_ge", `SELECT citext_ge('a', 'b') FROM t`, 2},
		{"citext_smaller", `SELECT citext_smaller('a', 'b') FROM t`, 2},
		{"citext_larger", `SELECT citext_larger('a', 'b') FROM t`, 2},
		{"citext_hash_extended", `SELECT citext_hash_extended('a', 42) FROM t`, 2},
		// pg_fts (E3)
		{"numnode", `SELECT numnode(to_tsquery('a & b')) FROM t`, 1},
		{"querytree", `SELECT querytree(to_tsquery('a & b')) FROM t`, 1},
		// pgvector (E2)
		{"l2_normalize", `SELECT l2_normalize(v) FROM t`, 1},
		{"subvector", `SELECT subvector(v, 1, 2) FROM t`, 3},
		{"binary_quantize", `SELECT binary_quantize(v) FROM t`, 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := Parse(tc.sql)
			if err != nil {
				t.Fatalf("Parse(%q): %v", tc.sql, err)
			}
			sc := stmt.Columns[0].Scalar
			if sc == nil || sc.Kind != ScalarFunc {
				t.Fatalf("Parse(%q): got %v, want ScalarFunc", tc.sql, sc)
			}
			if sc.Value.Text != tc.name {
				t.Fatalf("func name = %q, want %q", sc.Value.Text, tc.name)
			}
			if len(sc.Whens) != tc.args {
				t.Fatalf("arg count = %d, want %d", len(sc.Whens), tc.args)
			}

			// Uppercase spelling canonicalizes to lowercase.
			upperSQL := strings.Replace(tc.sql, tc.name+"(", strings.ToUpper(tc.name)+"(", 1)
			upperStmt, err := Parse(upperSQL)
			if err != nil {
				t.Fatalf("Parse(%q): %v", upperSQL, err)
			}
			if got := upperStmt.Columns[0].Scalar.Value.Text; got != tc.name {
				t.Fatalf("upper func name = %q, want %q", got, tc.name)
			}

			// Bare identifier without '(' stays a path, not a ScalarFunc.
			bareSQL := "SELECT " + tc.name + " FROM t"
			bareStmt, err := Parse(bareSQL)
			if err != nil {
				t.Fatalf("Parse(%q): %v", bareSQL, err)
			}
			col := bareStmt.Columns[0]
			if col.Scalar != nil && col.Scalar.Kind == ScalarFunc {
				t.Fatalf("bare %q parsed as ScalarFunc, want path", tc.name)
			}
			if col.Scalar == nil && col.Path == nil {
				t.Fatalf("bare %q parsed with neither Scalar nor Path", tc.name)
			}
		})
	}
}

func TestParseIdentTableRefParamsRoundTrip(t *testing.T) {
	src := `SELECT length(a[1]), length(a[2][2]) FROM parse_ident(?) AS a`
	stmt, err := Parse(src)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src, err)
	}
	if stmt.Params != 1 {
		t.Fatalf("stmt.Params = %d, want 1", stmt.Params)
	}
	ref := stmt.From[0]
	if ref.Query == nil || ref.Query.ParamBase != 0 || ref.Query.Params != 1 {
		t.Fatalf("ref.Query params = (base=%d, count=%d), want (0, 1)", ref.Query.ParamBase, ref.Query.Params)
	}
	if err := checkPrint(t, stmt, src, false); err != nil {
		t.Fatalf("checkPrint: %v", err)
	}

	// Verify placeholder base/count when an outer placeholder precedes FROM parse_ident(?).
	src2 := `SELECT ?, length(a[1]) FROM parse_ident(?) AS a`
	stmt2, err := Parse(src2)
	if err != nil {
		t.Fatalf("Parse(%q): %v", src2, err)
	}
	if stmt2.Params != 2 {
		t.Fatalf("stmt2.Params = %d, want 2", stmt2.Params)
	}
	ref2 := stmt2.From[0]
	if ref2.Query == nil || ref2.Query.ParamBase != 1 || ref2.Query.Params != 1 {
		t.Fatalf("ref2.Query params = (base=%d, count=%d), want (1, 1)", ref2.Query.ParamBase, ref2.Query.Params)
	}
	if got := ref2.Query.Columns[0].Scalar.Whens[0].Result.Value.Ordinal; got != 0 {
		t.Fatalf("inner placeholder ordinal = %d, want 0", got)
	}
	if err := checkPrint(t, stmt2, src2, false); err != nil {
		t.Fatalf("checkPrint(src2): %v", err)
	}
}
