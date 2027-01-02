package sqloracle

import (
	"context"
	stdsql "database/sql"
	"database/sql/driver"
	"io"
	"math"
	"reflect"
	"strings"
	"sync"
	"testing"
)

func TestCheckColumnarPlan(t *testing.T) {
	const scan = `{"Relation Name":"items","Access Path":"columnar_scan"}`
	const probe = `[{"Plan":{"Node Type":"Aggregate","Plans":[` + scan + `]}}]`
	if err := checkColumnarPlan([]byte(probe)); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		strings.Replace(probe, "items", "orders", 1),
		strings.Replace(probe, "columnar_scan", "full-scan", 1),
		strings.Replace(probe, "Aggregate", "Append", 1),
		strings.Replace(probe, scan, scan+","+scan, 1),
		`[{"Plan":{"Node Type":"Aggregate","Access Path":"columnar_scan","Plans":[]}}]`,
		`{"plan":{"access_path":"columnar_scan"}}`,
		`[]`,
		`[{"Plan":`,
	} {
		if err := checkColumnarPlan([]byte(raw)); err == nil {
			t.Errorf("accepted invalid columnar plan %s", raw)
		}
	}
}

func TestGeneratorDeterminismAndSQL(t *testing.T) {
	const seed = 0x51a0_2026_0000_0042
	g1 := NewGenerator(seed)
	g2 := NewGenerator(seed)

	if g1.Seed() != seed {
		t.Fatalf("Seed() = %#x, want %#x", g1.Seed(), seed)
	}
	s1 := g1.GenerateSchema(2, 4)
	s2 := g2.GenerateSchema(2, 4)
	if !reflect.DeepEqual(s1, s2) {
		t.Fatal("GenerateSchema is not deterministic for identical seeds")
	}
	if len(s1.Tables) < 2 || len(s1.Tables) > 4 {
		t.Fatalf("len(Tables) = %d, want [2, 4]", len(s1.Tables))
	}
	for _, tbl := range s1.Tables {
		ddl := tbl.CreateTableSQL(true)
		if !strings.HasPrefix(ddl, "CREATE TABLE "+tbl.Name) {
			t.Fatalf("unexpected CREATE TABLE SQL: %q", ddl)
		}
		if len(tbl.InsertSQLs()) == 0 {
			t.Fatalf("table %s generated zero INSERT statements", tbl.Name)
		}
		cloned := tbl.CloneRenamed(tbl.Name + "_copy")
		if cloned.Name != tbl.Name+"_copy" {
			t.Fatalf("CloneRenamed name = %q, want %q", cloned.Name, tbl.Name+"_copy")
		}
		for _, idx := range tbl.Indexes {
			if !strings.HasPrefix(idx.CreateIndexSQL(), "CREATE ") {
				t.Fatalf("unexpected CREATE INDEX SQL: %q", idx.CreateIndexSQL())
			}
		}
	}

	p1 := g1.GeneratePredicate(s1.Tables[:1], false, 2)
	p2 := g2.GeneratePredicate(s2.Tables[:1], false, 2)
	if p1 != p2 || p1.SQL == "" {
		t.Fatalf("GeneratePredicate mismatch or empty: %+v vs %+v", p1, p2)
	}
	cp1 := g1.GenerateCaseSafePredicate(s1.Tables[:1], false, 2)
	cp2 := g2.GenerateCaseSafePredicate(s2.Tables[:1], false, 2)
	if cp1 != cp2 || cp1.SQL == "" {
		t.Fatalf("GenerateCaseSafePredicate mismatch or empty: %+v vs %+v", cp1, cp2)
	}
	leftCol, rightCol := g1.PickJoinColumns(s1.Tables[0], s1.Tables[1])
	if leftCol.Name == "" || rightCol.Name == "" {
		t.Fatalf("PickJoinColumns returned empty column: %+v, %+v", leftCol, rightCol)
	}
}

func TestEncodeCellStrictAndDriverDiff(t *testing.T) {
	if got := encodeCellStrict(nil); got != "N" {
		t.Fatalf("nil = %q", got)
	}
	if got := encodeCellStrict(true); got != "B:1" {
		t.Fatalf("true = %q", got)
	}
	if got := encodeCellStrict(false); got != "B:0" {
		t.Fatalf("false = %q", got)
	}
	if got := encodeCellStrict(int64(42)); got != "I:42" {
		t.Fatalf("int64 = %q", got)
	}
	negZero := math.Copysign(0, -1)
	if encodeCellStrict(negZero) != encodeCellStrict(float64(0)) {
		t.Fatal("-0.0 and +0.0 should encode identically")
	}
	if got := encodeCellStrict("hi"); got != "STR:2:hi" {
		t.Fatalf("string = %q", got)
	}
	if got := encodeCellStrict([]byte("ok")); got != "BYTES:2:ok" {
		t.Fatalf("bytes = %q", got)
	}

	diffCases := []struct {
		v    any
		typ  ColType
		want string
	}{
		{nil, ColString, "N"},
		{true, ColBoolean, "B:1"},
		{false, ColBoolean, "B:0"},
		{int64(7), ColInteger, "Q:7"},
		{float64(1.5), ColNumeric, "Q:3/2"},
		{[]byte("2.25"), ColNumeric, "Q:9/4"},
		{"10", ColInteger, "Q:10"},
		{[]byte("abc"), ColString, "S:3:abc"},
		{"xyz", ColString, "S:3:xyz"},
	}
	for _, tc := range diffCases {
		got, err := encodeDriverCellForDiff(tc.v, tc.typ)
		if err != nil || got != tc.want {
			t.Errorf("encodeDriverCellForDiff(%#v, %v) = (%q, %v), want %q", tc.v, tc.typ, got, err, tc.want)
		}
	}
	if _, err := encodeDriverCellForDiff("not-a-number", ColNumeric); err == nil {
		t.Fatal("expected error for invalid numeric string")
	}
}

func TestRowComparisonAndDiscrepancy(t *testing.T) {
	r1 := encodeRow([]any{int64(1), "a"})
	r2 := encodeRow([]any{int64(2), "b"})
	if ok, detail := orderedEqual([]canonicalRow{r1, r2}, []canonicalRow{r1, r2}); !ok {
		t.Fatalf("orderedEqual failed: %s", detail)
	}
	if ok, _ := orderedEqual([]canonicalRow{r1, r2}, []canonicalRow{r2, r1}); ok {
		t.Fatal("orderedEqual should fail on swapped rows")
	}
	if ok, detail := multisetEqual([]canonicalRow{r1, r2}, []canonicalRow{r2, r1}); !ok {
		t.Fatalf("multisetEqual failed: %s", detail)
	}
	if ok, _ := multisetEqual([]canonicalRow{r1, r1}, []canonicalRow{r1, r2}); ok {
		t.Fatal("multisetEqual should fail on different multiplicities")
	}

	g := NewGenerator(99)
	schema := g.GenerateSchema(1, 1)
	d := &Discrepancy{
		Oracle:  "TLP",
		Seed:    99,
		DDL:     []string{schema.Tables[0].CreateTableSQL(true)},
		Inserts: schema.Tables[0].InsertSQLs()[:1],
		Queries: []string{"SELECT 1"},
		Detail:  "mismatch",
	}
	if !strings.Contains(d.Error(), "TLP") || !strings.Contains(d.Reproducer(), "SELECT 1") {
		t.Fatalf("unexpected discrepancy formatting: err=%q repro=%q", d.Error(), d.Reproducer())
	}
}

func TestExecSchemaAndOraclesWithStubDB(t *testing.T) {
	var mu sync.Mutex
	var execLog []string
	var queryLog []string

	db := stdsql.OpenDB(&stubConnector{
		execFn: func(query string) {
			mu.Lock()
			execLog = append(execLog, query)
			mu.Unlock()
		},
		queryFn: func(query string) ([]string, [][]driver.Value) {
			mu.Lock()
			queryLog = append(queryLog, query)
			mu.Unlock()
			if strings.Contains(query, "SUM(") {
				return []string{"cnt"}, [][]driver.Value{{int64(1)}}
			}
			return []string{"id"}, [][]driver.Value{{int64(1)}}
		},
	})
	defer db.Close()

	g := NewGenerator(7)
	schema := g.GenerateSchema(1, 1)
	if err := ExecSchema(db, schema); err != nil {
		t.Fatalf("ExecSchema failed: %v", err)
	}
	if len(execLog) == 0 {
		t.Fatal("expected ExecSchema to execute DDL and INSERT statements")
	}

	pred := Predicate{SQL: "id > 0", NullSQL: "id IS NULL", CaseSafe: true}
	if err := CheckNoREC(db, schema, schema.Tables[0], pred); err != nil {
		t.Fatalf("CheckNoREC failed: %v", err)
	}
	if len(queryLog) != 2 {
		t.Fatalf("CheckNoREC executed %d queries, want 2", len(queryLog))
	}

	// Verify ParseExactRat handles common SQL representations.
	for _, in := range []any{int64(5), float64(0.5), "12.50", []byte("-3/4")} {
		r, ok, err := parseExactRat(in)
		if err != nil || !ok || r == nil {
			t.Fatalf("parseExactRat(%#v) = (%v, %v, %v)", in, r, ok, err)
		}
	}
}

type stubConnector struct {
	execFn  func(string)
	queryFn func(string) ([]string, [][]driver.Value)
}

func (c *stubConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubConn{c: c}, nil
}
func (c *stubConnector) Driver() driver.Driver { return nil }

type stubConn struct{ c *stubConnector }

func (s *stubConn) Prepare(string) (driver.Stmt, error) { panic("unused") }
func (s *stubConn) Close() error                        { return nil }
func (s *stubConn) Begin() (driver.Tx, error)           { return stubTx{}, nil }
func (s *stubConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return stubTx{}, nil
}

type stubTx struct{}

func (stubTx) Commit() error   { return nil }
func (stubTx) Rollback() error { return nil }
func (s *stubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if s.c.execFn != nil {
		s.c.execFn(query)
	}
	return driver.RowsAffected(1), nil
}
func (s *stubConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	cols, rows := s.c.queryFn(query)
	return &stubRows{cols: cols, rows: rows}, nil
}

type stubRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *stubRows) Columns() []string { return r.cols }
func (r *stubRows) Close() error      { return nil }
func (r *stubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}
