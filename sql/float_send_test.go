package sql

import "testing"

func TestFloatSendAndDatabaseEncodingParsingAndTypes(t *testing.T) {
	cases := []struct {
		query    string
		wantName string
		wantArgs int
		wantType SQLType
	}{
		{`SELECT float4send(f1) FROM FLOAT4_TBL`, "float4send", 1, SQLTypeBytea},
		{`SELECT pg_catalog.float4send('1.5'::float4)`, "float4send", 1, SQLTypeBytea},
		{`SELECT float8send(f1) FROM FLOAT8_TBL`, "float8send", 1, SQLTypeBytea},
		{`SELECT pg_catalog.float8send('1.5'::double precision)`, "float8send", 1, SQLTypeBytea},
		{`SELECT getdatabaseencoding()`, "getdatabaseencoding", 0, SQLTypeText},
		{`SELECT pg_catalog.getdatabaseencoding()`, "getdatabaseencoding", 0, SQLTypeText},
	}
	for _, tc := range cases {
		stmt, err := Parse(tc.query)
		if err != nil {
			t.Fatalf("Parse(%q) failed: %v", tc.query, err)
		}
		if len(stmt.Columns) != 1 || stmt.Columns[0].Scalar == nil {
			t.Fatalf("Parse(%q): unexpected columns %+v", tc.query, stmt.Columns)
		}
		expr := stmt.Columns[0].Scalar
		if expr.Kind != ScalarFunc || expr.Value.Text != tc.wantName || len(expr.Whens) != tc.wantArgs {
			t.Fatalf("Parse(%q): got kind=%v name=%q args=%d, want func %q with %d args",
				tc.query, expr.Kind, expr.Value.Text, len(expr.Whens), tc.wantName, tc.wantArgs)
		}
		if got := ScalarType(expr); got != tc.wantType {
			t.Fatalf("ScalarType(%q) = %s, want %s", tc.query, got, tc.wantType)
		}
	}
	for _, bad := range []string{
		`SELECT float4send()`,
		`SELECT float4send(1, 2)`,
		`SELECT float8send()`,
		`SELECT float8send(1, 2)`,
		`SELECT getdatabaseencoding(1)`,
	} {
		if _, err := Parse(bad); err == nil {
			t.Fatalf("Parse(%q) expected arity error, got nil", bad)
		}
	}
}
