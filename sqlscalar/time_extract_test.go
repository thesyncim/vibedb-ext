package sqlscalar

import (
	"testing"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

func TestExtractAndDatePartTime(t *testing.T) {
	eval := func(fn, field, val string, typ sqlast.SQLType) (string, error) {
		st := &State{
			Nodes: []Node{
				{Kind: NodeLiteral, SQLType: sqlast.SQLTypeText},
				{Kind: NodeLiteral, SQLType: typ},
			},
			Values: []ScalarValue{
				{Value: Scalar{Kind: KindString, SVal: field}},
				{Value: Scalar{Kind: KindString, SVal: val}},
			},
		}
		var arena []byte
		res, err := st.evalDateTimeFunc(fn, []int32{0, 1}, 2, &arena)
		if err != nil {
			return "", err
		}
		return string(appendScalarDisplay(nil, res)), nil
	}

	okCases := []struct {
		fn, field, val string
		typ            sqlast.SQLType
		want           string
	}{
		{"extract", "microsecond", "13:30:25.575401", sqlast.SQLTypeTime, "25575401"},
		{"extract", "millisecond", "13:30:25.575401", sqlast.SQLTypeTime, "25575.401"},
		{"extract", "second", "13:30:25.575401", sqlast.SQLTypeTime, "25.575401"},
		{"extract", "minute", "13:30:25.575401", sqlast.SQLTypeTime, "30"},
		{"extract", "hour", "13:30:25.575401", sqlast.SQLTypeTime, "13"},
		{"extract", "epoch", "13:30:25.575401", sqlast.SQLTypeTime, "48625.575401"},
		{"date_part", "microsecond", "13:30:25.575401", sqlast.SQLTypeTime, "25575401"},
		{"date_part", "millisecond", "13:30:25.575401", sqlast.SQLTypeTime, "25575.401"},
		{"date_part", "second", "13:30:25.575401", sqlast.SQLTypeTime, "25.575401"},
		{"date_part", "epoch", "13:30:25.575401", sqlast.SQLTypeTime, "48625.575401"},
		{"extract", "timezone", "13:30:25.575401-04:30", sqlast.SQLTypeTimeTZ, "-16200"},
		{"extract", "timezone_hour", "13:30:25.575401-04:30", sqlast.SQLTypeTimeTZ, "-4"},
		{"extract", "timezone_minute", "13:30:25.575401-04:30", sqlast.SQLTypeTimeTZ, "-30"},
		{"extract", "epoch", "13:30:25.575401-04", sqlast.SQLTypeTimeTZ, "63025.575401"},
		{"date_part", "epoch", "13:30:25.575401-04", sqlast.SQLTypeTimeTZ, "63025.575401"},
		{"extract", "microsecond", "2020-05-26 13:30:25.575401-04", sqlast.SQLTypeTimeTZ, "25575401"},
	}
	for _, tc := range okCases {
		got, err := eval(tc.fn, tc.field, tc.val, tc.typ)
		if err != nil {
			t.Errorf("%s(%q, %q) err = %v", tc.fn, tc.field, tc.val, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s(%q, %q) = %q, want %q", tc.fn, tc.field, tc.val, got, tc.want)
		}
	}

	errCases := []struct {
		field, val string
		typ        sqlast.SQLType
		wantCode   string
	}{
		{"day", "13:30:25", sqlast.SQLTypeTime, "0A000"},
		{"timezone", "13:30:25", sqlast.SQLTypeTime, "0A000"},
		{"fortnight", "13:30:25", sqlast.SQLTypeTime, "22023"},
		{"day", "13:30:25-04", sqlast.SQLTypeTimeTZ, "0A000"},
		{"fortnight", "13:30:25-04", sqlast.SQLTypeTimeTZ, "22023"},
	}
	for _, tc := range errCases {
		_, err := eval("extract", tc.field, tc.val, tc.typ)
		if err == nil {
			t.Errorf("extract(%q, %q) succeeded, want %s", tc.field, tc.val, tc.wantCode)
			continue
		}
		se, ok := err.(interface{ SQLState() string })
		if !ok || se.SQLState() != tc.wantCode {
			t.Errorf("extract(%q, %q) err = %v, want SQLSTATE %s", tc.field, tc.val, err, tc.wantCode)
		}
	}
}

func TestTimeCastAndArithmetic(t *testing.T) {
	st := &State{
		Nodes: []Node{
			{Kind: NodeLiteral, SQLType: sqlast.SQLTypeText, Pos: 7},
			{Kind: NodeCast, Cast: sqlast.ScalarCastText, SQLType: sqlast.SQLTypeTime, Left: 0, Pos: 7},
		},
	}
	var arena []byte
	got, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: "23:59:59.9999999"}}, &arena, nil, nil, nil)
	if err != nil || got.Value.SVal != "24:00:00" {
		t.Fatalf("cast 23:59:59.9999999 = (%q, %v), want 24:00:00", got.Value.SVal, err)
	}
	if _, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: "24:00:00.01"}}, &arena, nil, nil, nil); err == nil {
		t.Fatalf("expected 22008 for 24:00:00.01")
	} else if se, ok := err.(interface{ SQLState() string }); !ok || se.SQLState() != "22008" {
		t.Fatalf("err = %v, want 22008", err)
	}

	// Empty Nodes slice must not panic on extract(timestamp).
	bare := &State{
		Values: []ScalarValue{
			{Value: Scalar{Kind: KindString, SVal: "MONTH"}},
			{Value: Scalar{Kind: KindString, SVal: "2026-12-26T19:19:28Z"}},
		},
	}
	res, err := bare.evalDateTimeFunc("extract", []int32{0, 1}, 2, &arena)
	if err != nil || !res.Value.IsInt || res.Value.IVal != 12 {
		t.Fatalf("bare extract(MONTH) = (%+v, %v), want 12", res.Value, err)
	}
}
