package sql

import (
	"testing"
	"time"
)

func TestTimeModifiersAndDatePart(t *testing.T) {
	tblStmt, err := ParseStatement(`CREATE TABLE t (a TIME(2), b TIMETZ(4), c TIME(0) WITH TIME ZONE, d TIME(3) WITHOUT TIME ZONE, e TIME)`)
	if err != nil {
		t.Fatalf("ParseStatement CREATE TABLE: %v", err)
	}
	want := []string{"TIME(2)", "TIMETZ(4)", "TIMETZ(0)", "TIME(3)", "TIME"}
	if tblStmt.CreateTable == nil || len(tblStmt.CreateTable.Columns) != len(want) {
		t.Fatalf("unexpected CreateTable: %+v", tblStmt.CreateTable)
	}
	for i, w := range want {
		if tblStmt.CreateTable.Columns[i].SQLType != w {
			t.Errorf("col[%d].SQLType = %q, want %q", i, tblStmt.CreateTable.Columns[i].SQLType, w)
		}
	}
	if _, err := ParseStatement(`CREATE TABLE bad (a TIME(7))`); err == nil {
		t.Fatalf("expected error for TIME(7)")
	}

	selStmt, err := ParseStatement(`SELECT date_part('epoch', TIME '2020-05-26 13:30:25.575401'), EXTRACT(TIMEZONE FROM TIME WITH TIME ZONE '2020-05-26 13:30:25.575401-04:30')`)
	if err != nil {
		t.Fatalf("ParseStatement SELECT: %v", err)
	}
	sel := selStmt.Select
	if got := ScalarType(sel.Columns[0].Scalar); got != SQLTypeFloat8 {
		t.Errorf("date_part type = %v, want float8", got)
	}
	if got := ScalarType(sel.Columns[1].Scalar.Whens[1].Result); got != SQLTypeTimeTZ {
		t.Errorf("extract arg1 type = %v, want timetz", got)
	}

	stmt, err := ParseStatement(`SELECT f1 + time '00:01' FROM t`)
	if err != nil {
		t.Fatalf("ParseStatement: %v", err)
	}
	err = BindStatementTypes(stmt, funcResolver(func(table string, segs []Segment) SQLType {
		return SQLTypeTime
	}), nil, time.Now())
	if se, ok := err.(interface{ SQLState() string }); !ok || se.SQLState() != "42725" {
		t.Fatalf("TIME + TIME err = %v, want 42725", err)
	}
}

type funcResolver func(table string, segs []Segment) SQLType

func (f funcResolver) ResolveColumnType(table string, segs []Segment) SQLType {
	return f(table, segs)
}
