package tpch

import (
	"context"
	stdsql "database/sql"
	"database/sql/driver"
	"io"
	"math/big"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestGenerateDeterminismAndInvariants(t *testing.T) {
	cfg := DefaultTestConfig()
	if cfg.Orders <= 0 || cfg.Suppliers <= 0 || cfg.Customers <= 0 || cfg.Parts <= 0 {
		t.Fatalf("invalid DefaultTestConfig: %+v", cfg)
	}
	bench := DefaultBenchConfig()
	if bench.Orders < cfg.Orders {
		t.Fatalf("DefaultBenchConfig orders (%d) < DefaultTestConfig orders (%d)", bench.Orders, cfg.Orders)
	}

	ds1 := Generate(cfg)
	ds2 := Generate(cfg)
	if !reflect.DeepEqual(ds1, ds2) {
		t.Fatal("Generate is not deterministic for identical Config")
	}
	if len(ds1.Regions) != 5 || len(ds1.Nations) != 25 {
		t.Fatalf("static table counts: regions=%d nations=%d", len(ds1.Regions), len(ds1.Nations))
	}
	if len(ds1.Orders) != cfg.Orders || len(ds1.LineItems) == 0 {
		t.Fatalf("generated counts: orders=%d lineitems=%d", len(ds1.Orders), len(ds1.LineItems))
	}
	if len(ds1.Suppliers) != cfg.Suppliers || len(ds1.Customers) != cfg.Customers || len(ds1.Parts) != cfg.Parts {
		t.Fatalf("dimension counts mismatch: S=%d C=%d P=%d", len(ds1.Suppliers), len(ds1.Customers), len(ds1.Parts))
	}
}

func TestSchemaDDLAndAllReferenceQueries(t *testing.T) {
	tableDDL := TableDDL()
	if len(tableDDL) != 8 {
		t.Fatalf("len(TableDDL()) = %d, want 8", len(tableDDL))
	}
	for _, ddl := range tableDDL {
		if !strings.Contains(ddl, "CREATE TABLE ") {
			t.Fatalf("unexpected table DDL: %q", ddl)
		}
	}
	indexDDL := IndexDDL()
	if len(indexDDL) == 0 {
		t.Fatal("expected non-empty IndexDDL()")
	}
	for _, ddl := range indexDDL {
		if !strings.Contains(ddl, "CREATE INDEX ") {
			t.Fatalf("unexpected index DDL: %q", ddl)
		}
	}

	ds := Generate(DefaultTestConfig())
	queries := Queries()
	if len(queries) != 14 {
		t.Fatalf("len(Queries()) = %d, want 14", len(queries))
	}
	seen := make(map[string]bool, len(queries))
	for _, q := range queries {
		if q.ID == "" || seen[q.ID] {
			t.Fatalf("empty or duplicate query ID %q", q.ID)
		}
		seen[q.ID] = true
		if strings.TrimSpace(q.SQL) == "" || len(q.Columns) == 0 || q.Reference == nil {
			t.Fatalf("incomplete QuerySpec %s", q.ID)
		}
		rows1 := q.Reference(ds)
		rows2 := q.Reference(ds)
		if !reflect.DeepEqual(rows1, rows2) {
			t.Fatalf("query %s Reference is not deterministic", q.ID)
		}
		for i, row := range rows1 {
			if len(row) != len(q.Columns) {
				t.Fatalf("query %s row %d len=%d, want %d", q.ID, i, len(row), len(q.Columns))
			}
		}
	}
}

func TestCompareResults(t *testing.T) {
	q := QuerySpec{
		ID:      "QTEST",
		Columns: []ColKind{ColString, ColInt, ColNumeric, ColApproxNumeric},
	}
	expected := [][]any{
		{"A", int64(3), big.NewRat(5, 2), big.NewRat(1, 3)},
	}
	actualExact := [][]any{
		{"A", int64(3), "2.50", "0.3333333333"},
	}
	if err := CompareResults(q, expected, actualExact); err != nil {
		t.Fatalf("CompareResults exact/approx failed: %v", err)
	}
	actualMismatch := [][]any{
		{"B", int64(3), "2.50", "0.3333333333"},
	}
	if err := CompareResults(q, expected, actualMismatch); err == nil {
		t.Fatal("CompareResults should fail on string mismatch")
	}
	if err := CompareResults(q, expected, nil); err == nil {
		t.Fatal("CompareResults should fail on row count mismatch")
	}
}

func TestLoadAndExecuteQueryWithStubDB(t *testing.T) {
	var mu sync.Mutex
	var execs []string

	db := stdsql.OpenDB(&tpchStubConnector{
		execFn: func(q string) {
			mu.Lock()
			execs = append(execs, q)
			mu.Unlock()
		},
		queryFn: func(string) ([]string, [][]driver.Value) {
			return []string{"c1", "c2"}, [][]driver.Value{{"ok", int64(42)}}
		},
	})
	defer db.Close()

	ctx := context.Background()
	if err := CreateTables(ctx, db); err != nil {
		t.Fatalf("CreateTables: %v", err)
	}
	if err := CreateIndexes(ctx, db); err != nil {
		t.Fatalf("CreateIndexes: %v", err)
	}
	cfg := DefaultTestConfig()
	cfg.Suppliers = 2
	cfg.Customers = 3
	cfg.Parts = 2
	cfg.Orders = 4
	cfg.BatchSize = 2
	if err := Load(ctx, db, Generate(cfg)); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(execs) < len(TableDDL())+len(IndexDDL())+8 {
		t.Fatalf("unexpectedly few exec statements: %d", len(execs))
	}
	rows, err := ExecuteQuery(ctx, db, QuerySpec{ID: "Q1", SQL: "SELECT 1, 2", Columns: []ColKind{ColString, ColInt}})
	if err != nil {
		t.Fatalf("ExecuteQuery: %v", err)
	}
	if len(rows) != 1 || len(rows[0]) != 2 || rows[0][0] != "ok" || rows[0][1] != int64(42) {
		t.Fatalf("unexpected rows: %#v", rows)
	}
}

type tpchStubConnector struct {
	execFn  func(string)
	queryFn func(string) ([]string, [][]driver.Value)
}

func (c *tpchStubConnector) Connect(context.Context) (driver.Conn, error) {
	return &tpchStubConn{c: c}, nil
}
func (c *tpchStubConnector) Driver() driver.Driver { return nil }

type tpchStubConn struct{ c *tpchStubConnector }

func (s *tpchStubConn) Prepare(string) (driver.Stmt, error) { panic("unused") }
func (s *tpchStubConn) Close() error                        { return nil }
func (s *tpchStubConn) Begin() (driver.Tx, error)           { return tpchStubTx{}, nil }
func (s *tpchStubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return tpchStubTx{}, nil
}
func (s *tpchStubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if s.c.execFn != nil {
		s.c.execFn(query)
	}
	return driver.RowsAffected(1), nil
}
func (s *tpchStubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	cols, rows := s.c.queryFn(query)
	return &tpchStubRows{cols: cols, rows: rows}, nil
}

type tpchStubTx struct{}

func (tpchStubTx) Commit() error   { return nil }
func (tpchStubTx) Rollback() error { return nil }

type tpchStubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *tpchStubRows) Columns() []string { return r.cols }
func (r *tpchStubRows) Close() error      { return nil }
func (r *tpchStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}
