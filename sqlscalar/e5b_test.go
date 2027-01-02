package sqlscalar

import (
	"errors"
	"testing"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

func TestByteaCastAndOctetLength(t *testing.T) {
	var st State
	st.Nodes = []Node{
		{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: `\xDE AD beef`}},
		{Kind: NodeCast, Cast: sqlast.ScalarCastText, Left: 0, SQLType: sqlast.SQLTypeBytea, Pos: 7},
		{Kind: NodeFunc, FuncName: "octet_length", FuncArgs: []int32{1}},
	}
	var arena []byte
	val, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: st.Nodes[0].Bound}, &arena, nil, nil, nil)
	if err != nil {
		t.Fatalf("evalCast(bytea): %v", err)
	}
	if val.Value.Kind != KindString || val.Value.SVal != `\xdeadbeef` {
		t.Fatalf("evalCast(bytea) = %+v, want \\xdeadbeef", val.Value)
	}
	st.Values = []ScalarValue{{Value: st.Nodes[0].Bound}, val, {}}
	olen, err := st.evalFunc(&st.Nodes[2], &arena, nil, nil, nil)
	if err != nil {
		t.Fatalf("evalFunc(octet_length bytea): %v", err)
	}
	if olen.Value.Kind != KindNumber || !olen.Value.IsInt || olen.Value.IVal != 4 {
		t.Fatalf("octet_length(bytea) = %+v, want 4", olen.Value)
	}

	// Empty bytea -> \x -> octet_length 0.
	arena = arena[:0]
	emptyVal, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: ""}}, &arena, nil, nil, nil)
	if err != nil || emptyVal.Value.SVal != `\x` {
		t.Fatalf("empty bytea = %+v, err=%v", emptyVal.Value, err)
	}
	st.Values[1] = emptyVal
	olenEmpty, err := st.evalFunc(&st.Nodes[2], &arena, nil, nil, nil)
	if err != nil || olenEmpty.Value.IVal != 0 {
		t.Fatalf("octet_length(empty bytea) = %+v, err=%v", olenEmpty.Value, err)
	}

	// Plain text starting with \x is NOT bytea: octet_length('\x4142') == 6.
	plainNodes := []Node{
		{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: `\x4142`}},
		{Kind: NodeFunc, FuncName: "octet_length", FuncArgs: []int32{0}},
	}
	var pst State
	pst.Nodes = plainNodes
	pst.Values = []ScalarValue{{Value: plainNodes[0].Bound}, {}}
	olenText, err := pst.evalFunc(&pst.Nodes[1], &arena, nil, nil, nil)
	if err != nil || olenText.Value.IVal != 6 {
		t.Fatalf("octet_length(plain text) = %+v, err=%v, want 6", olenText.Value, err)
	}

	// Invalid hex bytea fails with ErrScalarInvalidText.
	if _, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: `\x0`}}, &arena, nil, nil, nil); !errors.Is(err, ErrScalarInvalidText) {
		t.Fatalf("invalid bytea err = %v, want ErrScalarInvalidText", err)
	}
	// Non-string bytea cast fails with ErrScalarType.
	if _, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: 42}}, &arena, nil, nil, nil); !errors.Is(err, ErrScalarType) {
		t.Fatalf("int::bytea err = %v, want ErrScalarType", err)
	}
}

func TestDateRangeInfixOpsAndIncFuncs(t *testing.T) {
	boolCases := []struct {
		name string
		op   sqlast.ScalarOp
		l, r string
		want bool
	}{
		{"contains range true", sqlast.ScalarContains, "[2024-01-01,2024-02-01)", "[2024-01-05,2024-01-10)", true},
		{"contains range false", sqlast.ScalarContains, "[2024-01-01,2024-01-08)", "[2024-01-05,2024-01-10)", false},
		{"contains date true", sqlast.ScalarContains, "[2024-01-01,2024-02-01)", "2024-01-15", true},
		{"contains date false", sqlast.ScalarContains, "[2024-01-01,2024-02-01)", "2024-02-01", false},
		{"contained_by range true", sqlast.ScalarContainedBy, "[2024-01-05,2024-01-10)", "[2024-01-01,2024-02-01)", true},
		{"contained_by date true", sqlast.ScalarContainedBy, "2024-01-15", "[2024-01-01,2024-02-01)", true},
		{"overlaps true", sqlast.ScalarOverlaps, "[2024-01-01,2024-01-15)", "[2024-01-10,2024-01-20)", true},
		{"overlaps false", sqlast.ScalarOverlaps, "[2024-01-01,2024-01-10)", "[2024-01-10,2024-01-20)", false},
		{"strictly left true", sqlast.ScalarShiftLeft, "[2024-01-01,2024-01-10)", "[2024-01-10,2024-01-20)", true},
		{"strictly left false", sqlast.ScalarShiftLeft, "[2024-01-01,2024-01-11)", "[2024-01-10,2024-01-20)", false},
		{"strictly right true", sqlast.ScalarShiftRight, "[2024-02-01,2024-02-10)", "[2024-01-01,2024-01-10)", true},
		{"not extend right true", sqlast.ScalarRangeNotExtendRight, "[2024-01-01,2024-01-10)", "[2024-01-05,2024-02-01)", true},
		{"not extend right false", sqlast.ScalarRangeNotExtendRight, "[2024-01-01,2024-02-05)", "[2024-01-05,2024-02-01)", false},
		{"not extend left true", sqlast.ScalarRangeNotExtendLeft, "[2024-01-05,2024-02-05)", "[2024-01-01,2024-01-10)", true},
		{"not extend left false", sqlast.ScalarRangeNotExtendLeft, "[2024-01-01,2024-02-05)", "[2024-01-05,2024-01-10)", false},
		{"adjacent true", sqlast.ScalarRangeAdjacent, "[2024-01-01,2024-01-10)", "[2024-01-10,2024-01-20)", true},
		{"adjacent false", sqlast.ScalarRangeAdjacent, "[2024-01-01,2024-01-09)", "[2024-01-10,2024-01-20)", false},
	}
	for _, tc := range boolCases {
		t.Run(tc.name, func(t *testing.T) {
			var st State
			st.Nodes = []Node{
				{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.l}},
				{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.r}},
				{Kind: NodeBinary, Op: tc.op, Left: 0, Right: 1},
			}
			st.Values = []ScalarValue{{Value: st.Nodes[0].Bound}, {Value: st.Nodes[1].Bound}, {}}
			var arena []byte
			got, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, nil)
			if err != nil {
				t.Fatalf("evalBinaryNode: %v", err)
			}
			if got.Value.Kind != KindBool || got.Value.BVal != tc.want {
				t.Fatalf("got %+v, want bool %v", got.Value, tc.want)
			}
		})
	}

	// Range arithmetic: +, *, -.
	arithCases := []struct {
		name string
		op   sqlast.ScalarOp
		l, r string
		want string
	}{
		{"union adjacent", sqlast.ScalarAdd, "[2024-01-01,2024-01-10)", "[2024-01-10,2024-01-20)", "[2024-01-01,2024-01-20)"},
		{"union overlapping", sqlast.ScalarAdd, "[2024-01-01,2024-01-15)", "[2024-01-10,2024-01-20)", "[2024-01-01,2024-01-20)"},
		{"intersect overlap", sqlast.ScalarMultiply, "[2024-01-01,2024-01-15)", "[2024-01-10,2024-01-20)", "[2024-01-10,2024-01-15)"},
		{"intersect disjoint", sqlast.ScalarMultiply, "[2024-01-01,2024-01-05)", "[2024-01-10,2024-01-20)", "empty"},
		{"diff suffix", sqlast.ScalarSubtract, "[2024-01-01,2024-01-20)", "[2024-01-10,2024-01-20)", "[2024-01-01,2024-01-10)"},
		{"diff full", sqlast.ScalarSubtract, "[2024-01-05,2024-01-10)", "[2024-01-01,2024-01-20)", "empty"},
	}
	for _, tc := range arithCases {
		t.Run(tc.name, func(t *testing.T) {
			var st State
			st.Nodes = []Node{
				{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.l}},
				{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.r}},
				{Kind: NodeBinary, Op: tc.op, Left: 0, Right: 1},
			}
			st.Values = []ScalarValue{{Value: st.Nodes[0].Bound}, {Value: st.Nodes[1].Bound}, {}}
			var arena []byte
			got, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, nil)
			if err != nil {
				t.Fatalf("evalBinaryNode: %v", err)
			}
			if got.Value.Kind != KindString || got.Value.SVal != tc.want {
				t.Fatalf("got %+v, want %q", got.Value, tc.want)
			}
		})
	}

	// Non-contiguous union/diff errors propagate cleanly.
	for _, tc := range []struct {
		op   sqlast.ScalarOp
		l, r string
	}{
		{sqlast.ScalarAdd, "[2024-01-01,2024-01-05)", "[2024-01-10,2024-01-20)"},
		{sqlast.ScalarSubtract, "[2024-01-01,2024-01-20)", "[2024-01-05,2024-01-10)"},
	} {
		var st State
		st.Nodes = []Node{
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.l}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.r}},
			{Kind: NodeBinary, Op: tc.op, Left: 0, Right: 1},
		}
		st.Values = []ScalarValue{{Value: st.Nodes[0].Bound}, {Value: st.Nodes[1].Bound}, {}}
		var arena []byte
		if _, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, nil); err == nil {
			t.Fatalf("expected non-contiguous error for %v %s %s", tc.op, tc.l, tc.r)
		}
	}

	// Integer << and >> continue to work identically.
	{
		var st State
		st.Nodes = []Node{
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 3}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 2}},
			{Kind: NodeBinary, Op: sqlast.ScalarShiftLeft, Left: 0, Right: 1},
		}
		st.Values = []ScalarValue{{Value: st.Nodes[0].Bound}, {Value: st.Nodes[1].Bound}, {}}
		var arena []byte
		got, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, nil)
		if err != nil || got.Value.IVal != 12 {
			t.Fatalf("3 << 2 = %+v, err=%v, want 12", got.Value, err)
		}
	}

	// lower_inc / upper_inc functions.
	incCases := []struct {
		fn   string
		in   string
		want bool
	}{
		{"lower_inc", "[2024-01-01,2024-12-31]", true},
		{"upper_inc", "[2024-01-01,2024-12-31]", false},
		{"lower_inc", "(,2024-12-31)", false},
		{"lower_inc", "empty", false},
		{"upper_inc", "empty", false},
	}
	for _, tc := range incCases {
		var st State
		st.Nodes = []Node{
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: tc.in}},
			{Kind: NodeFunc, FuncName: tc.fn, FuncArgs: []int32{0}},
		}
		st.Values = []ScalarValue{{Value: st.Nodes[0].Bound}, {}}
		var arena []byte
		got, err := st.evalFunc(&st.Nodes[1], &arena, nil, nil, nil)
		if err != nil {
			t.Fatalf("%s(%q): %v", tc.fn, tc.in, err)
		}
		if got.Value.Kind != KindBool || got.Value.BVal != tc.want {
			t.Fatalf("%s(%q) = %+v, want %v", tc.fn, tc.in, got.Value, tc.want)
		}
		if vt := BuiltinScalarFuncValueType(tc.fn); vt != TypeBool {
			t.Fatalf("BuiltinScalarFuncValueType(%q) = %v, want TypeBool", tc.fn, vt)
		}
	}

	// JSONB/array <@ falls back to reverse containment.
	{
		var st State
		lhs := ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1}`)}, Exact: true}
		rhs := ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1,"b":2}`)}, Exact: true}
		var arena []byte
		got, err := st.evalScalarContainedBy(lhs, rhs, &arena)
		if err != nil || got.Value.Kind != KindBool || !got.Value.BVal {
			t.Fatalf(`{"a":1} <@ {"a":1,"b":2} = %+v, err=%v, want true`, got.Value, err)
		}
	}
}
