package sqlscalar

import (
	"errors"
	"math"
	"testing"

	"github.com/thesyncim/vibedb-ext/qcell"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

func TestJSONBNullVsSQLNull(t *testing.T) {
	jsonNull := ScalarValue{
		Value: Scalar{Kind: KindNull, Raw: []byte("null")},
		Cell:  qcell.NullCell(),
		Exact: true,
	}
	jsonNullNoRaw := ScalarValue{
		Value: Scalar{Kind: KindNull},
		Cell:  qcell.NullCell(),
		Exact: true,
	}
	sqlNull := nullScalarValue()
	jsonEmptyArr := ScalarValue{
		Value: Scalar{Kind: KindContainer, Raw: []byte("[]")},
		Cell:  qcell.RawCell(qcell.KindContainer, []byte("[]")),
		Exact: true,
	}
	jsonOne := ScalarValue{
		Value: Scalar{Kind: KindNumber, IsInt: true, IVal: 1, Num: []byte("1"), Raw: []byte("1")},
		Cell:  qcell.IntCell(1),
		Exact: true,
	}

	// Comparisons: 'null'::jsonb = 'null'::jsonb -> true, '[]'::jsonb < 'null'::jsonb -> true,
	// SQL NULL::jsonb = 'null'::jsonb -> SQL NULL.
	cmpTests := []struct {
		name  string
		left  ScalarValue
		right ScalarValue
		op    Op
		sem   SemanticOrder
		want  Tri
	}{
		{"jsonb_null_eq_null", jsonNull, jsonNull, Eq, SemanticJSONB, TriTrue},
		{"jsonb_null_noraw_eq_null", jsonNullNoRaw, jsonNull, Eq, SemanticJSONB, TriTrue},
		{"jsonb_null_eq_null_default_sem", jsonNull, jsonNull, Eq, SemanticDefault, TriTrue},
		{"jsonb_empty_arr_lt_null", jsonEmptyArr, jsonNull, Lt, SemanticJSONB, TriTrue},
		{"jsonb_empty_arr_lt_null_noraw", jsonEmptyArr, jsonNullNoRaw, Lt, SemanticJSONB, TriTrue},
		{"jsonb_null_gt_empty_arr", jsonNull, jsonEmptyArr, Gt, SemanticJSONB, TriTrue},
		{"sql_null_eq_jsonb_null", sqlNull, jsonNull, Eq, SemanticJSONB, TriUnknown},
		{"jsonb_null_eq_sql_null", jsonNull, sqlNull, Eq, SemanticJSONB, TriUnknown},
		{"sql_null_eq_sql_null", sqlNull, sqlNull, Eq, SemanticJSONB, TriUnknown},
	}
	for _, tc := range cmpTests {
		t.Run(tc.name, func(t *testing.T) {
			st := State{
				Values: []ScalarValue{tc.left, tc.right},
				Predicates: []Predicate{
					{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(tc.op), Left: 0, Right: 1, Sem: tc.sem},
				},
			}
			if got := st.evalPredicate(0); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}

	// Binary concat: 'null'::jsonb || '1'::jsonb -> [null,1], SQL NULL || '1'::jsonb -> SQL NULL.
	t.Run("concat", func(t *testing.T) {
		var arena []byte
		var charge int64
		st := State{
			Nodes: []Node{
				{Kind: NodeLiteral},
				{Kind: NodeLiteral},
				{Kind: NodeBinary, Op: sqlast.ScalarConcat, Left: 0, Right: 1},
			},
			Values: []ScalarValue{jsonNull, jsonOne, {}},
		}
		got, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, &charge)
		if err != nil {
			t.Fatalf("concat jsonb null || 1 err = %v", err)
		}
		if got.isNull() || string(got.Value.Raw) != "[null,1]" {
			t.Fatalf("concat jsonb null || 1 = %+v (raw=%q), want [null,1]", got, string(got.Value.Raw))
		}

		// With IsJSON=false and non-Exact int right operand, Exact JSON null still triggers JSON concat.
		plainOne := ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: 1}}
		st.Values = []ScalarValue{jsonNull, plainOne, {}}
		got, err = st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, &charge)
		if err != nil || got.isNull() || string(got.Value.Raw) != "[null,1]" {
			t.Fatalf("concat jsonb null || plain 1 = (%+v, %v), want [null,1]", got, err)
		}

		// SQL NULL stays SQL NULL.
		st.Values = []ScalarValue{sqlNull, jsonOne, {}}
		got, err = st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, &charge)
		if err != nil || !got.isNull() {
			t.Fatalf("concat SQL NULL || 1 = (%+v, %v), want SQL NULL", got, err)
		}
	})

	// CAST('null'::jsonb AS text) preserves "null" instead of returning SQL NULL.
	t.Run("cast_preserves_json_null", func(t *testing.T) {
		var arena []byte
		st := State{
			Nodes: []Node{
				{Kind: NodeLiteral},
				{Kind: NodeCast, Cast: sqlast.ScalarCastText, Left: 0},
				{Kind: NodeCast, Cast: sqlast.ScalarCastJSON, IsJSONB: true, Left: 0},
			},
		}
		txt, err := st.evalCast(&st.Nodes[1], jsonNull, &arena, nil, nil, nil)
		if err != nil || txt.isNull() || txt.Value.SVal != "null" {
			t.Fatalf("cast jsonb null to text = (%+v, %v), want \"null\"", txt, err)
		}
		jb, err := st.evalCast(&st.Nodes[2], jsonNull, &arena, nil, nil, nil)
		if err != nil || jb.isNull() || !jb.Exact || string(jb.Value.Raw) != "null" {
			t.Fatalf("cast jsonb null to jsonb = (%+v, %v), want Exact null", jb, err)
		}
	})
}

func TestRegexpReplacePGSyntax(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		flags   string
		src     string
		repl    string
		global  bool
		want    string
	}{
		{"whole_match", `[0-9]+`, "", "a12b34", `[\&]`, true, "a[12]b[34]"},
		{"capture_groups", `([a-z]+)([0-9]+)`, "", "foo42 bar7", `\2:\1`, true, "42:foo 7:bar"},
		{"group_followed_by_digit", `(b)`, "", "abc", `\10`, true, "ab0c"},
		{"escaped_backslash", `(b)`, "", "abc", `\\1`, true, `a\1c`},
		{"literal_dollar", `(b)`, "", "abc", `$1$$$0`, true, `a$1$$$0c`},
		{"other_escaped_rune", `(b)`, "", "abc", `\x\n`, true, "axnc"},
		{"trailing_backslash", `b`, "", "abc", `x\`, false, `ax\c`},
		{"unmatched_group", `(a)|(b)`, "", "b", `[\1:\2]`, true, "[:b]"},
		{"mixed_whole_and_dollar", `[0-9]+`, "", "x9y", `\&-$0`, false, "x9-$0y"},
		{"utf8_escaped_rune", `b`, "", "abc", `\é`, false, "aéc"},
		{"non_global_first_only", `[0-9]+`, "", "a1 b2", `(\&)`, false, "a(1) b2"},
		{"left_anchor_global", `^[a-z]+`, "m", "foo\nbar", `[\&]`, true, "[foo]\n[bar]"},
		{"begin_text_only", `^[a-z]+`, "", "foo\nbar", `[\&]`, true, "[foo]\nbar"},
	}

	var arena []byte
	var charge int64
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			arena = arena[:0]
			charge = 0
			cr, err := CachedCompiledPGRegexp(tc.pattern, tc.flags)
			if err != nil {
				t.Fatalf("compile %q %q: %v", tc.pattern, tc.flags, err)
			}
			got, err := AppendRegexpReplace(&arena, cr, tc.src, tc.repl, tc.global, nil, &charge, nil)
			if err != nil {
				t.Fatalf("AppendRegexpReplace err = %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExtractSecondMicroseconds(t *testing.T) {
	eval := func(fn, field, ts string) string {
		t.Helper()
		st := &State{
			Nodes: []Node{
				{Kind: NodeLiteral, SQLType: sqlast.SQLTypeText},
				{Kind: NodeLiteral, SQLType: sqlast.SQLTypeTimestampTZ},
			},
			Values: []ScalarValue{
				{Value: Scalar{Kind: KindString, SVal: field}},
				{Value: Scalar{Kind: KindString, SVal: ts}},
			},
		}
		var arena []byte
		res, err := st.evalDateTimeFunc(fn, []int32{0, 1}, 2, &arena)
		if err != nil {
			t.Fatalf("%s(%q, %q) err = %v", fn, field, ts, err)
		}
		return string(appendScalarDisplay(nil, res))
	}
	if got := eval("extract", "second", "2026-05-26T13:30:25.575401Z"); got != "25.575401" {
		t.Fatalf("extract second = %q, want 25.575401", got)
	}
	if got := eval("date_part", "second", "2026-05-26T13:30:25.500000Z"); got != "25.5" {
		t.Fatalf("date_part second = %q, want 25.5", got)
	}
	if got := eval("extract", "second", "2026-05-26T13:30:25Z"); got != "25" {
		t.Fatalf("extract whole second = %q, want 25", got)
	}
}

func TestMathRoundingExactNumericAndFloatEven(t *testing.T) {
	eval := func(fn string, args []ScalarValue, types []sqlast.SQLType) string {
		t.Helper()
		var st State
		idx := make([]int32, len(args))
		for i, a := range args {
			idx[i] = int32(i)
			st.Nodes = append(st.Nodes, Node{Kind: NodeLiteral, SQLType: types[i]})
			st.Values = append(st.Values, a)
		}
		var arena []byte
		res, err := st.evalMathRounding(fn, idx, len(args), &arena)
		if err != nil {
			t.Fatalf("%s err = %v", fn, err)
		}
		return string(appendScalarDisplay(nil, res))
	}
	num := func(s string) ScalarValue {
		return ScalarValue{Value: classifyComputedNumber([]byte(s))}
	}
	i64 := func(v int64) ScalarValue {
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: v}}
	}

	// Exact numeric 2-arg round / trunc.
	numCases := []struct {
		fn, n string
		sc    int64
		want  string
	}{
		{"round", "1.005", 2, "1.01"},
		{"round", "-1.005", 2, "-1.01"},
		{"round", "0.005", 2, "0.01"},
		{"round", "-0.004", 2, "0"},
		{"round", "2.5", 0, "3"},
		{"round", "-2.5", 0, "-3"},
		{"round", "1234", -2, "1200"},
		{"round", "1250", -2, "1300"},
		{"round", "-1250", -2, "-1300"},
		{"round", "50", -2, "100"},
		{"round", "49", -2, "0"},
		{"round", "12345678901234567890.125", 2, "12345678901234567890.13"},
		{"round", "1.2", 5, "1.2"},
		{"round", "123", -10, "0"},
		{"round", "0", 2, "0"},
		{"round", "123", math.MinInt64, "0"},
		{"trunc", "1.999", 2, "1.99"},
		{"trunc", "-1.999", 2, "-1.99"},
		{"trunc", "1299", -2, "1200"},
		{"trunc", "-1299", -2, "-1200"},
		{"trunc", "12345678901234567890.999", 2, "12345678901234567890.99"},
		{"trunc", "123", -10, "0"},
	}
	for _, tc := range numCases {
		got := eval(tc.fn, []ScalarValue{num(tc.n), i64(tc.sc)}, []sqlast.SQLType{sqlast.SQLTypeNumeric, sqlast.SQLTypeInt4})
		if got != tc.want {
			t.Errorf("%s(%s, %d) = %q, want %q", tc.fn, tc.n, tc.sc, got, tc.want)
		}
	}

	// 1-arg round(float8) uses banker's rounding (RoundToEven).
	for _, tc := range []struct {
		n, want string
	}{
		{"2.5", "2"},
		{"3.5", "4"},
		{"-2.5", "-2"},
		{"-3.5", "-4"},
		{"0.5", "0"},
		{"1.5", "2"},
	} {
		if got := eval("round", []ScalarValue{num(tc.n)}, []sqlast.SQLType{sqlast.SQLTypeFloat8}); got != tc.want {
			t.Errorf("round(%s::float8) = %q, want %q", tc.n, got, tc.want)
		}
	}
	// 1-arg round(numeric) keeps half-away-from-zero.
	if got := eval("round", []ScalarValue{num("2.5")}, []sqlast.SQLType{sqlast.SQLTypeNumeric}); got != "3" {
		t.Errorf("round(2.5::numeric) = %q, want 3", got)
	}
}

func TestChrValidation(t *testing.T) {
	eval := func(v float64) (string, error) {
		st := &State{
			Nodes:  []Node{{Kind: NodeLiteral, SQLType: sqlast.SQLTypeInt4}},
			Values: []ScalarValue{{Value: Scalar{Kind: KindNumber, Num: []byte("0")}}},
		}
		if math.IsNaN(v) || math.IsInf(v, 0) {
			st.Values[0] = pgFloatResult(new([]byte), v)
		} else if math.Trunc(v) == v {
			st.Values[0] = ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64(v)}}
		}
		var arena []byte
		res, err := st.evalStringFunc(&Node{}, "chr", []int32{0}, 1, &arena, nil, nil, nil)
		if err != nil {
			return "", err
		}
		return res.Value.SVal, nil
	}

	if got, err := eval(65); err != nil || got != "A" {
		t.Fatalf("chr(65) = (%q, %v), want (\"A\", nil)", got, err)
	}
	if got, err := eval(0x10FFFF); err != nil || got != string(rune(0x10FFFF)) {
		t.Fatalf("chr(0x10FFFF) = (%q, %v)", got, err)
	}

	errCases := []struct {
		v        float64
		wantCode string
	}{
		{0, "22021"},
		{-1, "22003"},
		{0x110000, "22003"},
		{0xD800, "22021"},
		{0xDFFF, "22021"},
		{math.NaN(), "22003"},
		{math.Inf(1), "22003"},
		{math.Inf(-1), "22003"},
	}
	for _, tc := range errCases {
		_, err := eval(tc.v)
		if err == nil {
			t.Errorf("chr(%v) succeeded, want SQLSTATE %s", tc.v, tc.wantCode)
			continue
		}
		se, ok := err.(interface{ SQLState() string })
		if !ok || se.SQLState() != tc.wantCode {
			t.Errorf("chr(%v) err = %v, want SQLSTATE %s", tc.v, err, tc.wantCode)
		}
	}
}

func TestJSONExtractPathAndSetValidation(t *testing.T) {
	str := func(s string) ScalarValue { return ScalarValue{Value: Scalar{Kind: KindString, SVal: s}} }
	jb := func(s string) ScalarValue {
		b := []byte(s)
		return ScalarValue{Value: Scalar{Kind: KindContainer, Raw: b}, Cell: qcell.RawCell(qcell.KindContainer, b), Direct: true}
	}
	call := func(name string, args ...ScalarValue) (ScalarValue, error) {
		var st State
		idx := make([]int32, len(args))
		for i, a := range args {
			idx[i] = int32(i)
			st.Nodes = append(st.Nodes, Node{Kind: NodeLiteral})
			st.Values = append(st.Values, a)
		}
		var arena []byte
		var charge int64
		return st.evalJSONFunc(name, idx, len(args), &arena, nil, &charge, nil)
	}

	// Negative array indices.
	got, err := call("jsonb_extract_path", jb(`{"a":[10,20,30]}`), str("a"), str("-1"))
	if err != nil || string(got.Value.Raw) != "30" {
		t.Fatalf("jsonb_extract_path -1 = (%+v, %v), want 30", got, err)
	}
	got, err = call("jsonb_extract_path_text", jb(`["x","y","z"]`), str("-3"))
	if err != nil || got.Value.SVal != "x" {
		t.Fatalf("jsonb_extract_path_text -3 = (%+v, %v), want x", got, err)
	}
	got, err = call("jsonb_extract_path", jb(`["x","y"]`), str("-3"))
	if err != nil || !got.isNull() {
		t.Fatalf("jsonb_extract_path -3 oob = (%+v, %v), want NULL", got, err)
	}

	// Invalid JSON input returns ErrScalarInvalidText.
	for _, fn := range []string{"json_extract_path", "jsonb_extract_path", "json_extract_path_text", "jsonb_extract_path_text"} {
		if _, err := call(fn, jb(`{bad`), str("a")); !errors.Is(err, ErrScalarInvalidText) {
			t.Errorf("%s invalid json err = %v, want ErrScalarInvalidText", fn, err)
		}
	}

	// jsonb_set arg 4 must be bool.
	if _, err := call("jsonb_set", jb(`{"a":1}`), str("{b}"), str("2"), str("true")); !errors.Is(err, ErrScalarType) {
		t.Fatalf("jsonb_set non-bool arg4 err = %v, want ErrScalarType", err)
	}
	if _, err := call("jsonb_set", jb(`{"a":1}`), str("{b}"), str("2"), ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: 1}}); !errors.Is(err, ErrScalarType) {
		t.Fatalf("jsonb_set int arg4 err = %v, want ErrScalarType", err)
	}
	// jsonb_set arg 3 must be valid JSON.
	if _, err := call("jsonb_set", jb(`{"a":1}`), str("{b}"), str("{bad")); !errors.Is(err, ErrScalarInvalidText) {
		t.Fatalf("jsonb_set invalid arg3 err = %v, want ErrScalarInvalidText", err)
	}
	if _, err := call("jsonb_set", jb(`{"a":1}`), str("{b}"), str("")); !errors.Is(err, ErrScalarInvalidText) {
		t.Fatalf("jsonb_set empty arg3 err = %v, want ErrScalarInvalidText", err)
	}
	// Valid jsonb_set succeeds.
	got, err = call("jsonb_set", jb(`{"a":1}`), str("{b}"), str(`"ok"`), ScalarValue{Value: Scalar{Kind: KindBool, BVal: true}})
	if err != nil || string(got.Value.Raw) != `{"a":1,"b":"ok"}` {
		t.Fatalf("jsonb_set valid = (%q, %v), want {\"a\":1,\"b\":\"ok\"}", string(got.Value.Raw), err)
	}
}

func TestCastScalarArrayUnquotedEscapes(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{`{a\,b}`, `["a,b"]`},
		{`{a\,b,c}`, `["a,b","c"]`},
		{`{a\\b}`, `["a\\b"]`},
		{`{a\"b}`, `["a\"b"]`},
		{`{a\ ,b}`, `["a ","b"]`},
		{`{NULL,null,\null}`, `[null,null,"null"]`},
		{`{a  , b}`, `["a","b"]`},
	}
	var arena []byte
	var charge int64
	for _, tc := range tests {
		arena = arena[:0]
		charge = 0
		got, err := castScalarArray(0, ScalarValue{Value: Scalar{Kind: KindString, SVal: tc.in}}, &arena, nil, &charge)
		if err != nil {
			t.Fatalf("castScalarArray(%q) err = %v", tc.in, err)
		}
		if string(got.Value.Raw) != tc.want {
			t.Fatalf("castScalarArray(%q) = %q, want %q", tc.in, string(got.Value.Raw), tc.want)
		}
	}
	// Trailing backslash in unquoted element is rejected.
	if _, err := castScalarArray(0, ScalarValue{Value: Scalar{Kind: KindString, SVal: `{a\}`}}, &arena, nil, &charge); !errors.Is(err, ErrScalarInvalidText) {
		t.Fatalf("castScalarArray trailing backslash err = %v, want ErrScalarInvalidText", err)
	}
}
