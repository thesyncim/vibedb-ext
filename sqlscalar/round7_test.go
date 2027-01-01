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

	// evalCasePredicate / NodePredicate / evalCase / NodeBoolean paths.
	t.Run("case_eval_predicates", func(t *testing.T) {
		// Node layout:
		//   0: jsonb 'null' (via NodeDependency with JSONStep + NullCell)
		//   1: jsonb 'null' (via NodeCast 'null' AS jsonb)
		//   2: jsonb 'null' with empty Raw (via NodeDependency with JSONStep + Cell{Kind:KindNull})
		//   3: SQL NULL (NodeNull)
		//   4: jsonb '[]'
		//   5: jsonb '1'
		//   6: jsonb '[1, null]'
		//   7: text '%'
		//   8: text 'a'
		//   9: jsonb '{"a":1}'
		//  10: text 'hit'
		//  11: text 'miss'
		//  12: jsonb 'null' raw empty cell check (same as 0, kept for explicit CAST text)
		deps := sliceDeps{
			{qcell.NullCell()},
			{{Kind: qcell.KindNull}},
		}
		var arena []byte
		makeState := func(preds []Predicate) State {
			return State{
				Nodes: []Node{
					{Kind: NodeDependency, Dependency: 0, JSONStep: true},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "null"}},
					{Kind: NodeDependency, Dependency: 1, JSONStep: true},
					{Kind: NodeNull},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindContainer, Raw: []byte("[]")}, IsJSON: true},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindContainer, Raw: []byte("1")}, IsJSON: true},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindContainer, Raw: []byte("[1, null]")}, IsJSON: true},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "%"}},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "a"}},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1}`)}, IsJSON: true},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "hit"}},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "miss"}},
					{Kind: NodeCast, Cast: sqlast.ScalarCastJSON, IsJSONB: true, Left: 1},
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "1"}},
				},
				Predicates: preds,
			}
		}

		// Use index 12 (cast 'null' AS jsonb) and 0 (dependency exact null) and 2 (empty raw exact null).
		const (
			idxJSONNullDep      = 0
			idxJSONNullEmptyRaw = 2
			idxSQLNull          = 3
			idxEmptyArr         = 4
			idxOne              = 5
			idxArrWithNull      = 6
			idxPct              = 7
			idxKeyA             = 8
			idxObjA             = 9
			idxHit              = 10
			idxMiss             = 11
			idxJSONNullCast     = 12
			idxOneStr           = 13
		)

		predCases := []struct {
			name    string
			pred    Predicate
			want    Tri
			wantErr bool
		}{
			// Comparisons
			{"eq_json_null_cast", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Eq), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxJSONNullCast}, TriTrue, false},
			{"eq_json_null_dep", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Eq), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullDep, Right: idxJSONNullCast}, TriTrue, false},
			{"eq_json_null_empty_raw", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Eq), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullEmptyRaw, Right: idxJSONNullCast}, TriTrue, false},
			{"empty_arr_lt_json_null", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Lt), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxEmptyArr, Right: idxJSONNullCast}, TriTrue, false},
			{"json_null_lt_empty_arr", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Lt), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxEmptyArr}, TriFalse, false},
			{"empty_arr_lt_json_null_empty_raw", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Lt), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxEmptyArr, Right: idxJSONNullEmptyRaw}, TriTrue, false},
			{"sql_null_eq_json_null", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Eq), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxSQLNull, Right: idxJSONNullCast}, TriUnknown, false},
			{"json_null_eq_sql_null", Predicate{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Eq), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxSQLNull}, TriUnknown, false},
			// IS NULL / IS NOT NULL
			{"json_null_is_null", Predicate{Kind: sqlast.ExprScalarIsNull, Start: 0, End: 13, Left: idxJSONNullCast}, TriFalse, false},
			{"json_null_is_not_null", Predicate{Kind: sqlast.ExprScalarIsNull, Negated: true, Start: 0, End: 13, Left: idxJSONNullCast}, TriTrue, false},
			{"sql_null_is_null", Predicate{Kind: sqlast.ExprScalarIsNull, Start: 0, End: 13, Left: idxSQLNull}, TriTrue, false},
			// IN / NOT IN
			{"json_null_in_has_json_null", Predicate{Kind: sqlast.ExprIn, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxOne, idxJSONNullDep}}, TriTrue, false},
			{"json_null_in_no_match", Predicate{Kind: sqlast.ExprIn, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxOne, idxEmptyArr}}, TriFalse, false},
			{"json_null_in_with_sql_null", Predicate{Kind: sqlast.ExprIn, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxOne, idxSQLNull}}, TriUnknown, false},
			{"sql_null_in_has_json_null", Predicate{Kind: sqlast.ExprIn, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxSQLNull, Kids: []int32{idxOne, idxJSONNullCast}}, TriUnknown, false},
			{"json_null_not_in_no_match", Predicate{Kind: sqlast.ExprIn, Negated: true, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxOne, idxEmptyArr}}, TriTrue, false},
			{"json_null_not_in_has_json_null", Predicate{Kind: sqlast.ExprIn, Negated: true, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxOne, idxJSONNullDep}}, TriFalse, false},
			// BETWEEN
			{"json_null_between_empty_arr_and_one", Predicate{Kind: sqlast.ExprBetween, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxEmptyArr, idxOne}}, TriTrue, false},
			{"empty_arr_between_json_null_and_one", Predicate{Kind: sqlast.ExprBetween, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxEmptyArr, Kids: []int32{idxJSONNullCast, idxOne}}, TriFalse, false},
			{"json_null_between_sql_null_and_one", Predicate{Kind: sqlast.ExprBetween, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Kids: []int32{idxSQLNull, idxOne}}, TriUnknown, false},
			{"sql_null_between_empty_arr_and_one", Predicate{Kind: sqlast.ExprBetween, Sem: SemanticJSONB, Start: 0, End: 13, Left: idxSQLNull, Kids: []int32{idxEmptyArr, idxOne}}, TriUnknown, false},
			// LIKE / REGEX
			{"json_null_like_pct", Predicate{Kind: sqlast.ExprLike, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxPct}, TriFalse, false},
			{"sql_null_like_pct", Predicate{Kind: sqlast.ExprLike, Start: 0, End: 13, Left: idxSQLNull, Right: idxPct}, TriUnknown, false},
			{"text_like_json_null_err", Predicate{Kind: sqlast.ExprLike, Start: 0, End: 13, Left: idxKeyA, Right: idxJSONNullCast}, TriFalse, true},
			// CONTAINS (@>)
			{"arr_contains_json_null", Predicate{Kind: sqlast.ExprContains, Start: 0, End: 13, Left: idxArrWithNull, Right: idxJSONNullCast}, TriTrue, false},
			{"json_null_contains_json_null", Predicate{Kind: sqlast.ExprContains, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxJSONNullDep}, TriTrue, false},
			{"json_null_contains_one", Predicate{Kind: sqlast.ExprContains, Start: 0, End: 14, Left: idxJSONNullCast, Right: idxOneStr}, TriFalse, false},
			{"sql_null_contains_json_null", Predicate{Kind: sqlast.ExprContains, Start: 0, End: 13, Left: idxSQLNull, Right: idxJSONNullCast}, TriUnknown, false},
			{"arr_contains_sql_null", Predicate{Kind: sqlast.ExprContains, Start: 0, End: 13, Left: idxArrWithNull, Right: idxSQLNull}, TriUnknown, false},
			// JSONExists (?)
			{"json_null_exists_key", Predicate{Kind: sqlast.ExprJSONExists, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxKeyA}, TriFalse, false},
			{"sql_null_exists_key", Predicate{Kind: sqlast.ExprJSONExists, Start: 0, End: 13, Left: idxSQLNull, Right: idxKeyA}, TriUnknown, false},
			{"obj_exists_json_null_key_err", Predicate{Kind: sqlast.ExprJSONExists, Start: 0, End: 13, Left: idxObjA, Right: idxJSONNullCast}, TriFalse, true},
			// ExprScalarTruth
			{"json_null_truth_err", Predicate{Kind: sqlast.ExprScalarTruth, Start: 0, End: 13, Left: idxJSONNullCast}, TriFalse, true},
			{"sql_null_truth_unknown", Predicate{Kind: sqlast.ExprScalarTruth, Start: 0, End: 13, Left: idxSQLNull}, TriUnknown, false},
		}

		for _, tc := range predCases {
			t.Run(tc.name, func(t *testing.T) {
				arena = arena[:0]
				var charge int64
				st := makeState([]Predicate{tc.pred})
				ctx := &EvalCtx{Deps: deps, Row: 0, Arena: &arena, Charge: &charge}
				got, err := st.evalCasePredicate(ctx, 0)
				if tc.wantErr {
					if !errors.Is(err, ErrScalarType) {
						t.Fatalf("got err=%v, want ErrScalarType", err)
					}
					return
				}
				if err != nil {
					t.Fatalf("unexpected err=%v", err)
				}
				if got != tc.want {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
			})
		}

		// Simple CASE: CASE 'null'::jsonb WHEN 'null'::jsonb THEN 'hit' ELSE 'miss' END -> 'hit'
		t.Run("simple_case_json_null", func(t *testing.T) {
			arena = arena[:0]
			st := makeState(nil)
			st.Cases = []Case{{
				Simple:      true,
				Sem:         SemanticJSONB,
				Domain:      CaseDomainString,
				SimpleDom:   CaseDomainJSON,
				SelectorDom: CaseDomainJSON,
				Selector:    CaseRange{Start: 0, End: 13, Root: idxJSONNullCast},
				ArmStart:    0,
				ArmCount:    1,
				Fallback:    CaseRange{Start: idxMiss, End: idxMiss + 1, Root: idxMiss},
				FallbackDom: CaseDomainString,
			}}
			st.CaseArms = []CaseArm{{
				Match:     CaseRange{Start: 0, End: 13, Root: idxJSONNullDep},
				MatchDom:  CaseDomainJSON,
				Result:    CaseRange{Start: idxHit, End: idxHit + 1, Root: idxHit},
				ResultDom: CaseDomainString,
			}}
			var charge int64
			ctx := &EvalCtx{Deps: deps, Row: 0, Arena: &arena, Charge: &charge}
			got, err := st.evalCase(ctx, &Node{CaseIndex: 0})
			if err != nil || got.Value.SVal != "hit" {
				t.Fatalf("simple CASE 'null'::jsonb = (%+v, %v), want 'hit'", got, err)
			}

			// SQL NULL selector does not match JSON 'null'.
			st.Cases[0].Selector = CaseRange{Start: idxSQLNull, End: idxSQLNull + 1, Root: idxSQLNull}
			got, err = st.evalCase(ctx, &Node{CaseIndex: 0})
			if err != nil || got.Value.SVal != "miss" {
				t.Fatalf("simple CASE NULL::jsonb = (%+v, %v), want 'miss'", got, err)
			}
		})

		// Searched CASE returning 'null'::jsonb with CaseDomainJSON and dynamic ResultDom.
		t.Run("searched_case_returns_json_null", func(t *testing.T) {
			arena = arena[:0]
			st := makeState([]Predicate{
				{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Eq), Sem: SemanticJSONB, Start: 0, End: 13, Left: idxJSONNullCast, Right: idxJSONNullDep},
			})
			st.Cases = []Case{{
				Domain:      CaseDomainJSON,
				ArmStart:    0,
				ArmCount:    1,
				Fallback:    CaseRange{Start: idxEmptyArr, End: idxEmptyArr + 1, Root: idxEmptyArr},
				FallbackDom: CaseDomainJSON,
			}}
			st.CaseArms = []CaseArm{{
				Condition: 0,
				Result:    CaseRange{Start: 0, End: 13, Root: idxJSONNullCast},
				ResultDom: CaseDomainAny,
			}}
			var charge int64
			ctx := &EvalCtx{Deps: deps, Row: 0, Arena: &arena, Charge: &charge}
			got, err := st.evalCase(ctx, &Node{CaseIndex: 0})
			if err != nil {
				t.Fatalf("searched CASE err = %v", err)
			}
			if got.isNull() || string(got.Value.Raw) != "null" {
				t.Fatalf("searched CASE = %+v, want Exact json null", got)
			}
		})

		// NodeBoolean rejects 'null'::jsonb as non-boolean while accepting SQL NULL.
		t.Run("node_boolean_rejects_json_null", func(t *testing.T) {
			arena = arena[:0]
			st := State{
				Nodes: []Node{
					{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "null"}},
					{Kind: NodeCast, Cast: sqlast.ScalarCastJSON, IsJSONB: true, Left: 0},
					{Kind: NodeBoolean, Left: 1},
				},
			}
			var charge int64
			if err := st.evalNodes(deps, 0, 0, len(st.Nodes), &arena, nil, nil, &charge, nil); !errors.Is(err, ErrScalarType) {
				t.Fatalf("NodeBoolean('null'::jsonb) err = %v, want ErrScalarType", err)
			}

			arena = arena[:0]
			stNull := State{
				Nodes: []Node{
					{Kind: NodeNull},
					{Kind: NodeBoolean, Left: 0},
				},
			}
			if err := stNull.evalNodes(deps, 0, 0, len(stNull.Nodes), &arena, nil, nil, nil, nil); err != nil {
				t.Fatalf("NodeBoolean(NULL) err = %v, want nil", err)
			}
			if !stNull.Values[1].isNull() {
				t.Fatalf("NodeBoolean(NULL) = %+v, want SQL NULL", stNull.Values[1])
			}
		})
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
