package sql

import "testing"

func TestCitextColumnType(t *testing.T) {
	ddl := `CREATE TABLE users_ci (
		id BIGINT PRIMARY KEY,
		email citext NOT NULL UNIQUE,
		backup_email CITEXT,
		public_email public.citext,
		aliases citext[] NOT NULL,
		opt_aliases CITEXT[]
	)`
	stmt, err := ParseStatement(ddl)
	if err != nil {
		t.Fatalf("ParseStatement DDL: %v", err)
	}
	if stmt.Kind != KindCreateTable {
		t.Fatalf("Kind = %v, want KindCreateTable", stmt.Kind)
	}
	cols := stmt.CreateTable.Columns
	if len(cols) != 6 {
		t.Fatalf("len(Columns) = %d, want 6", len(cols))
	}
	want := []struct {
		name     string
		sqlType  string
		typ      JSONType
		required bool
	}{
		{"email", "CITEXT", TypeString, true},
		{"backup_email", "CITEXT", TypeString | TypeNull, false},
		{"public_email", "CITEXT", TypeString | TypeNull, false},
		{"aliases", "CITEXT[]", TypeArray, true},
		{"opt_aliases", "CITEXT[]", TypeArray | TypeNull, false},
	}
	for i, w := range want {
		c := cols[i+1]
		if c.SQLType != w.sqlType || c.Type != w.typ || c.Required != w.required {
			t.Errorf("col %s = {SQLType:%q Type:%v Required:%v}, want {SQLType:%q Type:%v Required:%v}",
				w.name, c.SQLType, c.Type, c.Required, w.sqlType, w.typ, w.required)
		}
	}
	checkCreateTable(t, stmt.CreateTable)

	alter, err := ParseStatement(`ALTER TABLE users_ci ALTER COLUMN backup_email TYPE citext`)
	if err != nil {
		t.Fatalf("ParseStatement ALTER TABLE: %v", err)
	}
	if alter.Kind != KindAlterTable || len(alter.AlterTable.Actions) != 1 {
		t.Fatalf("unexpected ALTER AST: %+v", alter.AlterTable)
	}
	act := alter.AlterTable.Actions[0]
	if act.Column.SQLType != "CITEXT" || act.Column.Type != TypeString {
		t.Fatalf("ALTER TYPE = {SQLType:%q Type:%v}, want {SQLType:\"CITEXT\" Type:%v}", act.Column.SQLType, act.Column.Type, TypeString)
	}
}
