package sql

import "testing"

func TestPostgreSQLColumnTypesModifiersAndCasts(t *testing.T) {
	ddl := `CREATE TABLE events (
		id UUID PRIMARY KEY,
		seq BIGSERIAL NOT NULL,
		title VARCHAR(255) NOT NULL,
		amount NUMERIC(12, 2),
		ratio DOUBLE PRECISION,
		created_at TIMESTAMP WITH TIME ZONE NOT NULL,
		day DATE,
		payload JSONB,
		tags TEXT[],
		raw BYTEA
	)`
	var p Parser
	var stmt Statement
	if err := p.ParseStatement(&stmt, ddl); err != nil {
		t.Fatalf("ParseStatement DDL: %v", err)
	}
	if stmt.Kind != KindCreateTable || len(stmt.CreateTable.Columns) != 10 {
		t.Fatalf("unexpected CreateTable: %+v", stmt.CreateTable)
	}
	if stmt.CreateTable.Columns[8].Type&TypeArray == 0 {
		t.Fatalf("tags TEXT[] type = %v, want TypeArray", stmt.CreateTable.Columns[8].Type)
	}

	q := `SELECT '42'::INTEGER, '3.14'::FLOAT8, 123::VARCHAR, '{"a":1}'::JSONB, '2026-01-01'::DATE`
	if err := p.ParseStatement(&stmt, q); err != nil {
		t.Fatalf("ParseStatement CASTs: %v", err)
	}
	if stmt.Kind != KindSelect || len(stmt.Select.Columns) != 5 {
		t.Fatalf("unexpected SELECT: %+v", stmt.Select)
	}
}

func TestFloatColumnTypesPreservePrecision(t *testing.T) {
	ddl := `CREATE TABLE t (
		a real,
		b float4,
		c float8,
		d double precision,
		e float,
		f float(1),
		g float(24),
		h float(25),
		i float(53)
	)`
	var p Parser
	var stmt Statement
	if err := p.ParseStatement(&stmt, ddl); err != nil {
		t.Fatalf("ParseStatement DDL: %v", err)
	}
	want := []string{
		"REAL",             // a real
		"REAL",             // b float4
		"DOUBLE PRECISION", // c float8
		"DOUBLE PRECISION", // d double precision
		"DOUBLE PRECISION", // e float
		"REAL",             // f float(1)
		"REAL",             // g float(24)
		"DOUBLE PRECISION", // h float(25)
		"DOUBLE PRECISION", // i float(53)
	}
	if len(stmt.CreateTable.Columns) != len(want) {
		t.Fatalf("got %d columns, want %d", len(stmt.CreateTable.Columns), len(want))
	}
	for i, w := range want {
		got := stmt.CreateTable.Columns[i].SQLType
		if got != w {
			t.Errorf("col %d (%s): SQLType = %q, want %q", i, stmt.CreateTable.Columns[i].Path.Segments[0].Key, got, w)
		}
	}
	for _, bad := range []string{
		`CREATE TABLE bad (x float(0))`,
		`CREATE TABLE bad (x float(54))`,
		`CREATE TABLE bad (x float(10, 2))`,
	} {
		if err := p.ParseStatement(&stmt, bad); err == nil {
			t.Errorf("expected error for %q, got nil", bad)
		}
	}
}
