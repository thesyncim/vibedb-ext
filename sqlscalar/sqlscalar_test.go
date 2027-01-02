package sqlscalar

import (
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/thesyncim/vibedb-ext/qcell"
	"github.com/thesyncim/vibedb-ext/scalardec"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

type sliceDeps [][]Cell

func (d sliceDeps) Cell(dep, row int) Cell { return d[dep][row] }

func TestStringHelpers(t *testing.T) {
	var arena []byte
	var charge int64

	got, err := AppendLower(&arena, "Hello, CAFÉ!", nil, &charge)
	if err != nil || got != "hello, café!" {
		t.Fatalf("AppendLower = %q, %v", got, err)
	}
	got, err = AppendUpper(&arena, "hello, café!", nil, &charge)
	if err != nil || got != "HELLO, CAFÉ!" {
		t.Fatalf("AppendUpper = %q, %v", got, err)
	}
	got, err = AppendReplaceAll(&arena, "foo-bar-foo", "foo", "baz", nil, &charge, nil)
	if err != nil || got != "baz-bar-baz" {
		t.Fatalf("AppendReplaceAll = %q, %v", got, err)
	}
	got, err = AppendReverse(&arena, "héllo", nil, &charge)
	if err != nil || got != "olléh" {
		t.Fatalf("AppendReverse = %q, %v", got, err)
	}
	got, err = AppendPad(&arena, "42", 5, "0", true, nil, &charge)
	if err != nil || got != "00042" {
		t.Fatalf("AppendPad left = %q, %v", got, err)
	}
	got, err = AppendInitcap(&arena, "hELLo wORLD-foo", nil, &charge)
	if err != nil || got != "Hello World-Foo" {
		t.Fatalf("AppendInitcap = %q, %v", got, err)
	}
	got, err = AppendTranslate(&arena, "abcde", "ace", "13", nil, &charge)
	if err != nil || got != "1b3d" {
		t.Fatalf("AppendTranslate = %q, %v", got, err)
	}
	if s := SubstrSlice("abcdef", 2, true, 3); s != "bcd" {
		t.Fatalf("SubstrSlice = %q", s)
	}
	if s := LeftSlice("abcdef", 2); s != "ab" {
		t.Fatalf("LeftSlice = %q", s)
	}
	if s := RightSlice("abcdef", 2); s != "ef" {
		t.Fatalf("RightSlice = %q", s)
	}
	if s := SplitPartSlice("a,b,c", ",", 2); s != "b" {
		t.Fatalf("SplitPartSlice = %q", s)
	}

	// Budget limit enforcement.
	var bud qcell.IntermediateBudget
	bud.Begin(4)
	arena = arena[:0]
	charge = 0
	if _, err := AppendUpper(&arena, "hello world", &bud, &charge); !errors.Is(err, qcell.ErrIntermediateBudget) {
		t.Fatalf("expected ErrIntermediateBudget, got %v", err)
	}
}

func TestDecimalArithmeticAndErrors(t *testing.T) {
	var d Decimal
	var dst []byte

	out, start, err := d.Binary(scalardec.Add, []byte("9007199254740992"), []byte("1"), 3, dst[:0], nil)
	if err != nil {
		t.Fatalf("exact add err: %v", err)
	}
	if pos := AppendPositionalNumber(nil, out[start:]); string(pos) != "9007199254740993" {
		t.Fatalf("exact add positional = %q (raw %q)", string(pos), string(out[start:]))
	}

	out, start, err = d.Binary(scalardec.Multiply, []byte("1.25"), []byte("4.00"), 10, out[:0], nil)
	if err != nil {
		t.Fatalf("exact mul err: %v", err)
	}
	if pos := AppendPositionalNumber(nil, out[start:]); string(pos) != "5.0000" {
		t.Fatalf("exact mul positional = %q (raw %q)", string(pos), string(out[start:]))
	}

	out, start, err = d.Binary(scalardec.Divide, []byte("1"), []byte("0"), 7, out[:0], nil)
	if !errors.Is(err, ErrScalarDivisionByZero) {
		t.Fatalf("expected ErrScalarDivisionByZero, got %v", err)
	}
	var divErr *ScalarDivisionByZeroError
	if !errors.As(err, &divErr) || divErr.Position() != 7 {
		t.Fatalf("expected positioned division by zero at 7, got %v", err)
	}

	// Budget error mapping.
	var bud qcell.AggregateBudget
	bud.Begin(1)
	if _, _, err := d.Binary(scalardec.Add, []byte("12345"), []byte("67890"), 5, out[:0], &bud); !errors.Is(err, ErrAggregateBudget) {
		t.Fatalf("expected ErrAggregateBudget, got %v", err)
	}
}

func TestRegexpCacheAndReplace(t *testing.T) {
	cr, err := CachedCompiledPGRegexp(`[0-9]+`, "")
	if err != nil {
		t.Fatalf("CachedCompiledPGRegexp: %v", err)
	}
	n, err := cr.Count("a1 b22 c333", nil)
	if err != nil || n != 3 {
		t.Fatalf("Count = %d, %v", n, err)
	}
	var arena []byte
	var charge int64
	got, err := AppendRegexpReplace(&arena, cr, "a1 b22 c333", "X", true, nil, &charge, nil)
	if err != nil || got != "aX bX cX" {
		t.Fatalf("AppendRegexpReplace = %q, %v", got, err)
	}
}

func TestEvalFuncAndReplay(t *testing.T) {
	var st State
	st.Clock = Clock{Transaction: time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC).UnixMicro()}
	st.EvalArena = make([]byte, 0, 1024)

	call := func(name string, args ...ScalarValue) ScalarValue {
		t.Helper()
		st.Values = st.Values[:0]
		st.Nodes = st.Nodes[:0]
		argIdx := make([]int32, len(args))
		for i, a := range args {
			argIdx[i] = int32(i)
			st.Values = append(st.Values, a)
			st.Nodes = append(st.Nodes, Node{Kind: NodeLiteral, Bound: a.Value})
		}
		node := Node{Kind: NodeFunc, FuncName: name, FuncArgs: argIdx}
		var charge int64
		v, err := st.EvalFunc(&node, &st.EvalArena, nil, &charge, nil)
		if err != nil {
			t.Fatalf("%s failed: %v", name, err)
		}
		return v
	}

	str := func(s string) ScalarValue { return ScalarValue{Value: Scalar{Kind: KindString, SVal: s}} }
	num := func(i int64) ScalarValue {
		return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: i}}
	}

	if got := call("concat", str("a"), ScalarValue{Value: Scalar{Kind: KindNull}}, str("b")); got.Value.SVal != "ab" {
		t.Fatalf("concat = %+v", got)
	}
	if got := call("concat_ws", str(","), str("x"), ScalarValue{Value: Scalar{Kind: KindNull}}, str("y")); got.Value.SVal != "x,y" {
		t.Fatalf("concat_ws = %+v", got)
	}
	if got := call("md5", str("abc")); got.Value.SVal != "900150983cd24fb0d6963f7d28e17f72" {
		t.Fatalf("md5 = %q", got.Value.SVal)
	}
	if got := call("gcd", num(48), num(18)); got.Value.IVal != 6 {
		t.Fatalf("gcd = %+v", got)
	}
	if got := call("json_build_object", str("k"), num(42)); string(got.Value.Raw) != `{"k":42}` {
		t.Fatalf("json_build_object = %q", string(got.Value.Raw))
	}
	jsonRaw := []byte(`{"a":{"b":"ok"}}`)
	if got := call("json_extract_path_text", ScalarValue{Value: Scalar{Kind: KindContainer, Raw: jsonRaw}, Cell: qcell.RawCell(qcell.KindContainer, jsonRaw), Direct: true}, str("a"), str("b")); got.Value.SVal != "ok" {
		t.Fatalf("json_extract_path_text = %+v", got)
	}
	if got := call("pg_input_is_valid", str("42"), str("integer")); !got.Value.BVal {
		t.Fatalf("pg_input_is_valid true = %+v", got)
	}
	if got := call("pg_input_is_valid", str("nope"), str("integer")); got.Value.BVal {
		t.Fatalf("pg_input_is_valid false = %+v", got)
	}
	if got := call("now"); got.Value.SVal == "" {
		t.Fatalf("now returned empty")
	}

	// Replay refusal for non-replayable functions.
	st.Replay = true
	if err := st.ReplayError("gen_random_uuid"); !errors.Is(err, ErrNotReplayable) {
		t.Fatalf("expected ErrNotReplayable for gen_random_uuid, got %v", err)
	}
	if err := st.ReplayError("now"); err != nil {
		t.Fatalf("expected pinned now() to be replayable, got %v", err)
	}
	st.Clock.Transaction = 0
	if err := st.ReplayError("now"); !errors.Is(err, ErrNotReplayable) {
		t.Fatalf("expected unpinned now() to fail replay, got %v", err)
	}
}

func TestEvalNodesAndCase(t *testing.T) {
	// Program:
	//   0: dep(0)
	//   1: literal(10)
	//   2: binary(0 + 1, int8)
	//   3: CASE WHEN dep(0) > 5 THEN "big" ELSE "small" END
	st := State{
		Nodes: []Node{
			{Kind: NodeDependency, Dependency: 0},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 10}},
			{Kind: NodeBinary, Op: sqlast.ScalarAdd, Left: 0, Right: 1, SQLType: sqlast.SQLTypeInt8},
			{Kind: NodeCase, CaseIndex: 0, Skip: 7},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "big"}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "small"}},
			{Kind: NodeNull},
		},
		Predicates: []Predicate{
			{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Gt), Left: 0, Right: 1, Start: 0, End: 2},
		},
		Cases: []Case{
			{
				ArmStart:    0,
				ArmCount:    1,
				Fallback:    CaseRange{Start: 5, End: 6, Root: 5},
				FallbackDom: CaseDomainString,
				Domain:      CaseDomainString,
			},
		},
		CaseArms: []CaseArm{
			{
				Condition: 0,
				Result:    CaseRange{Start: 4, End: 5, Root: 4},
				ResultDom: CaseDomainString,
			},
		},
		EvalArena: make([]byte, 0, 256),
	}

	// Build a literal 5 at index 6 so predicate compares dep(0) > 5 without including node 3 (the CASE itself).
	st.Nodes = append(st.Nodes, Node{Kind: NodeDependency, Dependency: 0})
	st.Nodes[6] = Node{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 5}}
	st.Predicates[0].Left = 7
	st.Predicates[0].Right = 6
	st.Predicates[0].Start = 6
	st.Predicates[0].End = 8
	st.Nodes[3].Skip = 8

	deps := sliceDeps{{qcell.IntCell(20), qcell.IntCell(3)}}
	if err := st.EvalNodes(deps, 0, 0, 8, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatalf("row 0 EvalNodes: %v", err)
	}
	if st.Values[2].Value.IVal != 30 {
		t.Fatalf("row 0 add = %+v", st.Values[2])
	}
	if st.Values[3].Value.SVal != "big" {
		t.Fatalf("row 0 case = %+v", st.Values[3])
	}

	if err := st.EvalNodes(deps, 1, 0, 8, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatalf("row 1 EvalNodes: %v", err)
	}
	if st.Values[2].Value.IVal != 13 {
		t.Fatalf("row 1 add = %+v", st.Values[2])
	}
	if st.Values[3].Value.SVal != "small" {
		t.Fatalf("row 1 case = %+v", st.Values[3])
	}

	// Verify ResultCell conversion.
	var resArena []byte
	c := st.ResultCell(st.Values[2], &resArena)
	if c.Kind != qcell.KindNumber || !c.IsInt || c.Int != 13 {
		t.Fatalf("ResultCell = %+v", c)
	}

	// Oversized EvalArena dropped on ResetEvalArena.
	st.EvalArena = make([]byte, 100<<10)
	st.ResetEvalArena()
	if cap(st.EvalArena) > maxRetainedScalarEvalArenaBytes {
		t.Fatalf("ResetEvalArena retained cap %d", cap(st.EvalArena))
	}
}

func TestHelpersAndCasts(t *testing.T) {
	if n, ok := RoundNumberToInt64([]byte("2.5")); !ok || n != 3 {
		t.Fatalf("round half-away-from-zero 2.5 = %d, %v", n, ok)
	}
	if n, ok := RoundNumberToInt64([]byte("-2.5")); !ok || n != -3 {
		t.Fatalf("round half-away-from-zero -2.5 = %d, %v", n, ok)
	}
	if parts, err := ParsePGIdent(`public."MyTable"`, true); err != nil || len(parts) != 2 || parts[0] != "public" || parts[1] != "MyTable" {
		t.Fatalf("ParsePGIdent = %v, %v", parts, err)
	}
	if ft := FormatPGType(23, -1); ft != "integer" {
		t.Fatalf("FormatPGType(23,-1) = %q", ft)
	}
	if b, err := CastScalarBoolean(0, ScalarValue{Value: Scalar{Kind: KindString, SVal: "yes"}}); err != nil || !b.Value.BVal {
		t.Fatalf("CastScalarBoolean(yes) = %+v, %v", b, err)
	}
	if _, ok := EvalInt64Binary(sqlast.ScalarAdd, math.MaxInt64, 1); ok {
		t.Fatalf("expected int64 overflow")
	}
	if v, ok := EvalInt64Binary(sqlast.ScalarMultiply, 6, 7); !ok || v != 42 {
		t.Fatalf("EvalInt64Binary mul = %d, %v", v, ok)
	}
	var dst []byte
	dst = AppendCanonicalJSONB(dst[:0], []byte(`{"b":1,"a":2}`))
	if string(dst) != `{"a":2,"b":1}` {
		t.Fatalf("AppendCanonicalJSONB = %q", string(dst))
	}
	if arr, ok := AppendJSONArrayAsPGArray(nil, []byte(`[1,"two",null]`)); !ok || string(arr) != `{1,two,NULL}` {
		t.Fatalf("AppendJSONArrayAsPGArray = %q, %v", string(arr), ok)
	}
}

func TestZeroAllocWarm(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation assertions disabled under -race")
	}

	// 1. Warm string ops
	arena := make([]byte, 0, 256)
	var charge int64
	if allocs := testing.AllocsPerRun(200, func() {
		arena = arena[:0]
		charge = 0
		_, _ = AppendLower(&arena, "HELLO WORLD", nil, &charge)
		_, _ = AppendUpper(&arena, "hello world", nil, &charge)
		_, _ = AppendReplaceAll(&arena, "foo-bar-foo", "foo", "baz", nil, &charge, nil)
		_, _ = AppendInitcap(&arena, "hello world", nil, &charge)
	}); allocs != 0 {
		t.Fatalf("warm string ops allocs = %v, want 0", allocs)
	}

	// 2. Warm exact decimal binary op
	var d Decimal
	dst := make([]byte, 0, 128)
	left := []byte("123456.789")
	right := []byte("987654.321")
	_, _, _ = d.Binary(scalardec.Add, left, right, 0, dst[:0], nil)
	if allocs := testing.AllocsPerRun(200, func() {
		_, _, _ = d.Binary(scalardec.Add, left, right, 0, dst[:0], nil)
	}); allocs != 0 {
		t.Fatalf("warm decimal add allocs = %v, want 0", allocs)
	}

	// 3. Warm compiled regexp cache hit + count
	cr, err := CachedCompiledPGRegexp(`foo`, "")
	if err != nil {
		t.Fatal(err)
	}
	if allocs := testing.AllocsPerRun(200, func() {
		got, _ := CachedCompiledPGRegexp(`foo`, "")
		_, _ = got.Count("foo bar foo", nil)
	}); allocs != 0 {
		t.Fatalf("warm regexp cache+count allocs = %v, want 0", allocs)
	}
	_ = cr

	// 4. Warm EvalNodes loop
	st := State{
		Nodes: []Node{
			{Kind: NodeDependency, Dependency: 0},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 7}},
			{Kind: NodeBinary, Op: sqlast.ScalarAdd, Left: 0, Right: 1, SQLType: sqlast.SQLTypeInt8},
		},
		Values:    make([]ScalarValue, 3),
		EvalArena: make([]byte, 0, 256),
	}
	var deps DependencySource = sliceDeps{{qcell.IntCell(35)}}
	if err := st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if allocs := testing.AllocsPerRun(200, func() {
		st.ResetEvalArena()
		_ = st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil)
	}); allocs != 0 {
		t.Fatalf("warm EvalNodes allocs = %v, want 0", allocs)
	}
}

type testScalarHost struct {
	tsMatchCalls  int
	tsMatchOK     bool
	overlapsCalls int
	overlapsOK    bool
	scoreRow      int
	subRow        int
	condRow       int
	reenter       func(ctx *EvalCtx) error
	afterReenter  int
}

func (h *testScalarHost) IsExtOrCustomFunc(string) bool { return false }
func (h *testScalarHost) EvalExtOrCustomFunc(*State, string, []int32, *[]byte) (ScalarValue, error) {
	return ScalarValue{}, ErrScalarType
}
func (h *testScalarHost) IsPGCryptoEnabled() bool { return false }
func (h *testScalarHost) EvalDateRangeBoundIfRange(string, bool, *[]byte) (ScalarValue, bool) {
	return ScalarValue{}, false
}
func (h *testScalarHost) EvalDateRangeOverlaps(string, string) (bool, bool) { return false, false }
func (h *testScalarHost) ExtScalarFuncValueType(string) (ValueType, bool)   { return TypeAny, false }
func (h *testScalarHost) IsBuiltinSQLStringFunc(string) bool                { return false }
func (h *testScalarHost) GraphValue(*State, string, []int32, *[]byte, *qcell.IntermediateBudget, *int64) (ScalarValue, error) {
	return ScalarValue{}, ErrScalarType
}
func (h *testScalarHost) EvalScore(ctx *EvalCtx, _ *Node) (ScalarValue, error) {
	h.scoreRow = ctx.Row
	return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64(ctx.Row + 1)}}, nil
}
func (h *testScalarHost) EvalSubquery(ctx *EvalCtx, _ *Node) (ScalarValue, error) {
	h.subRow = ctx.Row
	if h.reenter != nil {
		if err := h.reenter(ctx); err != nil {
			return ScalarValue{}, err
		}
		h.afterReenter = ctx.Row
	}
	return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64(ctx.Row + 10)}}, nil
}
func (h *testScalarHost) EvalConditional(ctx *EvalCtx, _ *Node) (ScalarValue, error) {
	h.condRow = ctx.Row
	return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: int64(ctx.Row + 100)}}, nil
}
func (h *testScalarHost) EvalArrayQuant(*State, *Predicate, Scalar) Tri { return TriUnknown }
func (h *testScalarHost) CompareSQLPathScalarsSemantic(SemanticOrder, int, Scalar, Op, Scalar) (Tri, error) {
	return TriUnknown, ErrScalarType
}
func (h *testScalarHost) EvalBinaryExt(_ *State, node *Node, left, right ScalarValue, _ *[]byte) (ScalarValue, bool, error) {
	switch node.Op {
	case sqlast.ScalarTSMatch:
		h.tsMatchCalls++
		if !h.tsMatchOK {
			return ScalarValue{}, false, nil
		}
		return ScalarValue{Value: Scalar{Kind: KindBool, BVal: left.Value.SVal == right.Value.SVal}}, true, nil
	case sqlast.ScalarOverlaps:
		h.overlapsCalls++
		if !h.overlapsOK {
			return ScalarValue{}, false, nil
		}
		return ScalarValue{Value: Scalar{Kind: KindString, SVal: left.Value.SVal + " & " + right.Value.SVal}}, true, nil
	}
	return ScalarValue{}, false, nil
}

func TestTSMatchForwardsToHost(t *testing.T) {
	var host testScalarHost
	host.tsMatchOK = true
	st := State{
		Nodes: []Node{
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "hello"}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "hello"}},
			{Kind: NodeBinary, Op: sqlast.ScalarTSMatch, Left: 0, Right: 1},
		},
		Host:      &host,
		EvalArena: make([]byte, 0, 64),
	}
	var deps DependencySource = sliceDeps{}
	if err := st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatalf("TSMatch with Host failed: %v", err)
	}
	if host.tsMatchCalls != 1 || st.Values[2].Value.Kind != KindBool || !st.Values[2].Value.BVal {
		t.Fatalf("TSMatch got calls=%d val=%+v", host.tsMatchCalls, st.Values[2].Value)
	}

	// Host returning ok=false falls back to ErrScalarType.
	host.tsMatchOK = false
	if err := st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil); !errors.Is(err, ErrScalarType) {
		t.Fatalf("expected ErrScalarType when EvalBinaryExt returns false, got %v", err)
	}

	// nil Host returns ErrScalarType.
	st.Host = nil
	if err := st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil); !errors.Is(err, ErrScalarType) {
		t.Fatalf("expected ErrScalarType with nil Host, got %v", err)
	}
}

func TestOverlapsForwardsToHost(t *testing.T) {
	var host testScalarHost
	host.overlapsOK = true
	st := State{
		Nodes: []Node{
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "'quick'"}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindString, SVal: "'fox'"}},
			{Kind: NodeBinary, Op: sqlast.ScalarOverlaps, Left: 0, Right: 1},
		},
		Host:      &host,
		EvalArena: make([]byte, 0, 64),
	}
	var deps DependencySource = sliceDeps{}
	if err := st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatalf("Overlaps with Host failed: %v", err)
	}
	if host.overlapsCalls != 1 || st.Values[2].Value.Kind != KindString || st.Values[2].Value.SVal != "'quick' & 'fox'" {
		t.Fatalf("Overlaps got calls=%d val=%+v", host.overlapsCalls, st.Values[2].Value)
	}

	// Host returning ok=false falls back to array/daterange overlap evaluation.
	host.overlapsOK = false
	if err := st.EvalNodes(deps, 0, 0, 3, &st.EvalArena, nil, nil, nil, nil); err == nil {
		t.Fatalf("expected overlap type error when EvalBinaryExt returns false")
	}
	if host.overlapsCalls != 2 {
		t.Fatalf("expected Host.EvalBinaryExt to be called twice, got %d", host.overlapsCalls)
	}
}

func TestEvalCtxZeroAllocAndReentrancy(t *testing.T) {
	var host testScalarHost
	// Nodes:
	//   0: NodeScore
	//   1: NodeSubquery
	//   2: NodeConditional (Skip: 3)
	//   3: NodeCase (Skip: 6) -> arm 0 checks pred 0 (node 5 > node 4), returns node 4
	//   4: literal(42)
	//   5: literal(50)
	//   6: NodePredicate (Left: 0, Skip: 7)
	st := State{
		Nodes: []Node{
			{Kind: NodeScore},
			{Kind: NodeSubquery},
			{Kind: NodeConditional, Skip: 3},
			{Kind: NodeCase, CaseIndex: 0, Skip: 6},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 42}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 50}},
			{Kind: NodePredicate, Left: 0, Skip: 7},
		},
		Predicates: []Predicate{
			{Kind: sqlast.ExprCompare, Op: sqlast.CmpOp(Gt), Left: 5, Right: 4, Start: 4, End: 6},
		},
		Cases: []Case{
			{
				ArmStart: 0,
				ArmCount: 1,
				Fallback: CaseRange{Start: 4, End: 5, Root: 4},
				Domain:   CaseDomainNumber,
			},
		},
		CaseArms: []CaseArm{
			{
				Condition: 0,
				Result:    CaseRange{Start: 4, End: 5, Root: 4},
				ResultDom: CaseDomainNumber,
			},
		},
		Values:    make([]ScalarValue, 7),
		EvalArena: make([]byte, 0, 256),
		Host:      &host,
	}
	var deps DependencySource = sliceDeps{}

	// Verify re-entrant EvalNodes restores the outer EvalCtx.
	var inner State
	inner.Nodes = []Node{{Kind: NodeScore}}
	inner.Host = &testScalarHost{}
	host.reenter = func(ctx *EvalCtx) error {
		return inner.EvalNodes(deps, 9, 0, 1, ctx.Arena, ctx.Budget, ctx.Intermediate, ctx.Charge, ctx.Cancel)
	}
	if err := st.EvalNodes(deps, 3, 0, 7, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatalf("reentrant EvalNodes: %v", err)
	}
	if host.scoreRow != 3 || host.subRow != 3 || host.condRow != 3 || host.afterReenter != 3 {
		t.Fatalf("row mismatch: score=%d sub=%d cond=%d afterReenter=%d",
			host.scoreRow, host.subRow, host.condRow, host.afterReenter)
	}
	if st.Values[3].Value.IVal != 42 || !st.Values[6].Value.BVal {
		t.Fatalf("case=%+v pred=%+v", st.Values[3].Value, st.Values[6].Value)
	}

	// Self-reentrancy on the SAME State must also restore outer EvalCtx.
	nested := false
	host.reenter = func(ctx *EvalCtx) error {
		if nested {
			return nil
		}
		nested = true
		return st.EvalNodes(deps, 7, 0, 1, ctx.Arena, ctx.Budget, ctx.Intermediate, ctx.Charge, ctx.Cancel)
	}
	if err := st.EvalNodes(deps, 4, 0, 7, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatalf("self-reentrant EvalNodes: %v", err)
	}
	if host.afterReenter != 4 || host.condRow != 4 {
		t.Fatalf("outer EvalCtx not restored after self-reentrancy: afterReenter=%d condRow=%d",
			host.afterReenter, host.condRow)
	}

	host.reenter = nil
	if raceEnabled {
		t.Skip("allocation assertions disabled under -race")
	}
	if err := st.EvalNodes(deps, 1, 0, 7, &st.EvalArena, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if allocs := testing.AllocsPerRun(200, func() {
		st.ResetEvalArena()
		if err := st.EvalNodes(deps, 1, 0, 7, &st.EvalArena, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("EvalCtx node kinds allocs = %v, want 0", allocs)
	}
}

func TestConcurrentRegexpAndState(t *testing.T) {
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var d Decimal
			dst := make([]byte, 0, 64)
			for i := 0; i < 50; i++ {
				cr, err := CachedCompiledPGRegexp(`[a-z]+`, "i")
				if err != nil {
					t.Errorf("goroutine %d compile: %v", id, err)
					return
				}
				if n, err := cr.Count("One two THREE", nil); err != nil || n != 3 {
					t.Errorf("goroutine %d count = %d, %v", id, n, err)
					return
				}
				out, start, err := d.Binary(scalardec.Add, []byte("10.5"), []byte("20.25"), 0, dst[:0], nil)
				if err != nil || string(AppendPositionalNumber(nil, out[start:])) != "30.75" {
					t.Errorf("goroutine %d add = %q, %v", id, string(out[start:]), err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestFloatBinaryArithmetic(t *testing.T) {
	eval := func(op sqlast.ScalarOp, typ sqlast.SQLType, a, b string) (string, error) {
		st := &State{
			Nodes: []Node{
				{Kind: NodeLiteral, SQLType: typ},
				{Kind: NodeLiteral, SQLType: typ},
				{Kind: NodeBinary, Op: op, SQLType: typ, Left: 0, Right: 1, Pos: 5},
			},
			Values: []ScalarValue{
				{Value: Scalar{Kind: KindNumber, Num: []byte(a), Raw: []byte(a)}},
				{Value: Scalar{Kind: KindNumber, Num: []byte(b), Raw: []byte(b)}},
				{},
			},
		}
		var arena []byte
		res, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, nil)
		if err != nil {
			return "", err
		}
		return string(res.Value.Num), nil
	}

	if _, err := eval(sqlast.ScalarAdd, sqlast.SQLTypeFloat8, "1e308", "1e308"); !errors.Is(err, ErrFloat8Overflow) {
		t.Fatalf("float8 overflow add err = %v, want ErrFloat8Overflow", err)
	}
	if _, err := eval(sqlast.ScalarMultiply, sqlast.SQLTypeFloat4, "1e30", "1e30"); !errors.Is(err, ErrFloat8Overflow) {
		t.Fatalf("float4 overflow mul err = %v, want ErrFloat8Overflow", err)
	}
	got, err := eval(sqlast.ScalarAdd, sqlast.SQLTypeFloat8, "0.1", "0.2")
	if err != nil || got != "0.30000000000000004" {
		t.Fatalf("float8 0.1+0.2 = (%q, %v), want (\"0.30000000000000004\", nil)", got, err)
	}
	if _, err := eval(sqlast.ScalarDivide, sqlast.SQLTypeFloat8, "1.0", "0.0"); !errors.Is(err, ErrScalarDivisionByZero) {
		t.Fatalf("float8 div by zero err = %v, want ErrScalarDivisionByZero", err)
	}
	// Modulo stays on the Decimal path rather than failing as an invalid float op.
	got, err = eval(sqlast.ScalarModulo, sqlast.SQLTypeFloat8, "5.5", "2")
	if err != nil || string(AppendPositionalNumber(nil, []byte(got))) != "1.5" {
		t.Fatalf("float8 modulo = (%q, %v), want 1.5", got, err)
	}
}

func TestTimestampCastInvalidText(t *testing.T) {
	tests := []struct {
		kind   sqlast.TimestampTypeKind
		pos    int
		target string
	}{
		{sqlast.TimestampTypeNoTZ, 12, "TIMESTAMP"},
		{sqlast.TimestampTypeWithTZ, 15, "TIMESTAMPTZ"},
	}
	for _, tc := range tests {
		st := &State{
			Nodes: []Node{
				{Kind: NodeLiteral, SQLType: sqlast.SQLTypeText, Pos: tc.pos},
				{Kind: NodeCast, Cast: sqlast.ScalarCastText, IsTimestamp: true, TimestampKind: tc.kind, Left: 0, Pos: tc.pos},
			},
		}
		var arena []byte
		_, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: "not-a-timestamp"}}, &arena, nil, nil, nil)
		var inv *ScalarInvalidTextError
		if !errors.As(err, &inv) || inv.Target != tc.target || inv.Pos != tc.pos {
			t.Fatalf("invalid cast to %s err = %v, want ScalarInvalidTextError{Pos:%d, Target:%q}", tc.target, err, tc.pos, tc.target)
		}
		got, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: "infinity"}}, &arena, nil, nil, nil)
		if err != nil || got.Value.SVal != "infinity" {
			t.Fatalf("infinity cast to %s = (%q, %v), want (\"infinity\", nil)", tc.target, got.Value.SVal, err)
		}
	}
}

func TestArrayOverlapsSkipsNulls(t *testing.T) {
	tests := []struct {
		left, right string
		want        bool
	}{
		{`[null]`, `[null]`, false},
		{`[null,1]`, `[2,null]`, false},
		{`[null,1]`, `[1,null]`, true},
		{`["null"]`, `["null"]`, true},
		{`[null,"a"]`, `["a"]`, true},
	}
	var st State
	for _, tc := range tests {
		l := ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(tc.left)}}
		r := ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(tc.right)}}
		got, err := st.evalScalarOverlaps(l, r)
		if err != nil {
			t.Fatalf("%s && %s err = %v", tc.left, tc.right, err)
		}
		if got.Value.Kind != KindBool || got.Value.BVal != tc.want {
			t.Fatalf("%s && %s = %+v, want %v", tc.left, tc.right, got.Value, tc.want)
		}
	}
}

func TestCaseContainsComputedIntegers(t *testing.T) {
	var arena []byte
	ctx := &EvalCtx{Arena: &arena}
	st := State{
		Nodes: []Node{
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 1}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 2}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 3}},
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindNumber, IsInt: true, IVal: 4}},
			{Kind: NodeBinary, Op: sqlast.ScalarAdd, Left: 0, Right: 1}, // 1 + 2 = 3 (Num empty)
			{Kind: NodeBinary, Op: sqlast.ScalarAdd, Left: 2, Right: 3}, // 3 + 4 = 7 (Num empty)
			{Kind: NodeBinary, Op: sqlast.ScalarAdd, Left: 3, Right: 3}, // 4 + 4 = 8 (Num empty)
			{Kind: NodeLiteral, Bound: Scalar{Kind: KindContainer, Raw: []byte(`[3,7,9]`)}},
		},
		Predicates: []Predicate{
			{Kind: sqlast.ExprContains, Start: 0, End: 8, Left: 7, Kids: []int32{4}},
			{Kind: sqlast.ExprContains, Start: 0, End: 8, Left: 7, Kids: []int32{4, 5}},
			{Kind: sqlast.ExprContains, Start: 0, End: 8, Left: 7, Kids: []int32{4, 6}},
		},
	}
	for i, want := range []Tri{TriTrue, TriTrue, TriFalse} {
		arena = arena[:0]
		got, err := st.evalCasePredicate(ctx, int32(i))
		if err != nil {
			t.Fatalf("pred[%d] err = %v", i, err)
		}
		if got != want {
			t.Fatalf("pred[%d] = %v, want %v (needle=%q)", i, got, want, string(arena))
		}
	}
}

func TestCompareJSONBObjectKeyLengthOrder(t *testing.T) {
	tests := []struct {
		a, b string
		want int
	}{
		{`{"aa":1}`, `{"b":1}`, 1},
		{`{"b":1}`, `{"aa":1}`, -1},
		{`{"aa":1}`, `{"ab":1}`, -1},
		{`{"ab":1}`, `{"aa":1}`, 1},
		{`{"a":1,"bb":2}`, `{"b":1,"aa":2}`, -1},
		{`{"a":1,"aa":2}`, `{"a":1,"b":2}`, 1},
		{`{"aa":1,"b":2}`, `{"b":2,"aa":1}`, 0},
	}
	for _, tc := range tests {
		got, ok := compareJSONBObject([]byte(tc.a), []byte(tc.b))
		if !ok || got != tc.want {
			t.Fatalf("compareJSONBObject(%s, %s) = (%d, %v), want (%d, true)", tc.a, tc.b, got, ok, tc.want)
		}
	}
}

func TestParsePGJSONPathInto(t *testing.T) {
	tests := []struct {
		in   string
		want []string
	}{
		{`{}`, nil},
		{`{   }`, nil},
		{`{a,b}`, []string{"a", "b"}},
		{`{ a , b }`, []string{"a", "b"}},
		{`{"a,b","c"}`, []string{"a,b", "c"}},
		{`{"a\"b\\c","  x  ",""}`, []string{`a"b\c`, "  x  ", ""}},
		{`{a\,b,c\\d,e\  }`, []string{"a,b", `c\d`, "e "}},
		{`{"a"}`, []string{"a"}},
	}
	var arena []byte
	var dst []string
	for _, tc := range tests {
		arena = arena[:0]
		got, err := parsePGJSONPathInto(tc.in, dst[:0], &arena, nil, nil)
		if err != nil {
			t.Fatalf("parsePGJSONPathInto(%q) err = %v", tc.in, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("parsePGJSONPathInto(%q) = %#v, want %#v", tc.in, got, tc.want)
		}
		for i := range tc.want {
			if got[i] != tc.want[i] {
				t.Fatalf("parsePGJSONPathInto(%q)[%d] = %q, want %q", tc.in, i, got[i], tc.want[i])
			}
		}
	}
	for _, bad := range []string{
		`{a,}`, `{,a}`, `{a,,b}`, `{"unterminated}`, `{"a"x}`, `{a"b}`, `{a\}`, `{"a", }`,
	} {
		arena = arena[:0]
		if got, err := parsePGJSONPathInto(bad, dst[:0], &arena, nil, nil); err == nil {
			t.Fatalf("parsePGJSONPathInto(%q) = %#v, want error", bad, got)
		}
	}
}

func TestEvalScalarContains(t *testing.T) {
	if got := scalarOperationName(sqlast.ScalarContains); got != "contains" {
		t.Fatalf("scalarOperationName(ScalarContains) = %q, want %q", got, "contains")
	}

	tests := []struct {
		name        string
		left, right ScalarValue
		wantNull    bool
		want        bool
		wantErr     bool
	}{
		{
			name:  "jsonb_object_subset",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1,"b":2}`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1}`)}},
			want:  true,
		},
		{
			name:  "jsonb_object_superset_false",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1}`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1,"b":2}`)}},
			want:  false,
		},
		{
			name:  "jsonb_object_nested",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":{"x":1,"y":2},"b":3}`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":{"y":2}}`)}},
			want:  true,
		},
		{
			name:  "jsonb_object_empty",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1}`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{}`)}},
			want:  true,
		},
		{
			name:  "jsonb_object_number_normalization",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1}`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`{"a":1.0}`)}},
			want:  true,
		},
		{
			name:  "array_subset_unordered",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["a","b","c"]`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["c","a"]`)}},
			want:  true,
		},
		{
			name:  "array_duplicate_needle",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[1,2]`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[1,1]`)}},
			want:  true,
		},
		{
			name:  "array_missing_element",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["a","b"]`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["c"]`)}},
			want:  false,
		},
		{
			name:  "array_empty",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[1,2]`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[]`)}},
			want:  true,
		},
		{
			name:  "array_null_elem_present",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[null,1]`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[null]`)}},
			want:  true,
		},
		{
			name:  "array_null_string_vs_json_null",
			left:  ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["null"]`)}},
			right: ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`[null]`)}},
			want:  false,
		},
		{
			name:  "json_string_container_untyped",
			left:  ScalarValue{Value: Scalar{Kind: KindString, SVal: `{"a":1,"b":2}`}},
			right: ScalarValue{Value: Scalar{Kind: KindString, SVal: `{"a":1}`}},
			want:  true,
		},
		{
			name:     "left_null",
			left:     nullScalarValue(),
			right:    ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["a"]`)}},
			wantNull: true,
		},
		{
			name:     "right_null",
			left:     ScalarValue{Value: Scalar{Kind: KindContainer, Raw: []byte(`["a"]`)}},
			right:    nullScalarValue(),
			wantNull: true,
		},
		{
			name:     "both_null",
			left:     nullScalarValue(),
			right:    nullScalarValue(),
			wantNull: true,
		},
		{
			name:    "plain_non_json_string_rejected",
			left:    ScalarValue{Value: Scalar{Kind: KindString, SVal: "hello"}},
			right:   ScalarValue{Value: Scalar{Kind: KindString, SVal: "he"}},
			wantErr: true,
		},
	}

	var arena []byte
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			arena = arena[:0]
			st := State{
				Nodes: []Node{
					{Kind: NodeLiteral},
					{Kind: NodeLiteral},
					{Kind: NodeBinary, Op: sqlast.ScalarContains, Left: 0, Right: 1},
				},
				Values: []ScalarValue{tc.left, tc.right, {}},
			}
			got, err := st.evalBinaryNode(&st.Nodes[2], &arena, nil, nil, nil)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("evalBinaryNode error: %v", err)
			}
			if tc.wantNull {
				if got.Value.Kind != KindNull {
					t.Fatalf("got %+v, want NULL", got.Value)
				}
				return
			}
			if got.Value.Kind != KindBool || got.Value.BVal != tc.want {
				t.Fatalf("got %+v, want bool %v", got.Value, tc.want)
			}
		})
	}

	// End-to-end check simulating SELECT '{"a":1,"b":2}'::jsonb @> '{"a":1}'::jsonb
	// and SELECT ARRAY['a','b']::text[] @> ARRAY[$1]::text[].
	t.Run("cast_jsonb_and_array_build", func(t *testing.T) {
		arena = arena[:0]
		var charge int64
		var st State
		st.Nodes = []Node{
			{Kind: NodeLiteral},
			{Kind: NodeCast, Cast: sqlast.ScalarCastJSON, IsJSONB: true},
		}
		lhs, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: `{"a":1,"b":2}`}}, &arena, nil, nil, &charge)
		if err != nil {
			t.Fatalf("cast lhs jsonb: %v", err)
		}
		rhs, err := st.evalCast(&st.Nodes[1], ScalarValue{Value: Scalar{Kind: KindString, SVal: `{"a":1}`}}, &arena, nil, nil, &charge)
		if err != nil {
			t.Fatalf("cast rhs jsonb: %v", err)
		}
		got, err := st.evalScalarContains(lhs, rhs, &arena)
		if err != nil || got.Value.Kind != KindBool || !got.Value.BVal {
			t.Fatalf("jsonb @> = (%+v, %v), want true", got.Value, err)
		}

		// ARRAY['a','b']::text[] @> ARRAY[$1]::text[]
		st.Values = []ScalarValue{
			{Value: Scalar{Kind: KindString, SVal: "a"}},
			{Value: Scalar{Kind: KindString, SVal: "b"}},
			{Value: Scalar{Kind: KindString, SVal: "c"}},
		}
		arrLeft, err := st.scalarJSONBuildArray([]int32{0, 1}, &arena, nil, &charge)
		if err != nil {
			t.Fatalf("build left array: %v", err)
		}
		arrHit, err := st.scalarJSONBuildArray([]int32{0}, &arena, nil, &charge)
		if err != nil {
			t.Fatalf("build hit array: %v", err)
		}
		arrMiss, err := st.scalarJSONBuildArray([]int32{2}, &arena, nil, &charge)
		if err != nil {
			t.Fatalf("build miss array: %v", err)
		}
		if got, err := st.evalScalarContains(arrLeft, arrHit, &arena); err != nil || got.Value.Kind != KindBool || !got.Value.BVal {
			t.Fatalf("ARRAY['a','b'] @> ARRAY['a'] = (%+v, %v), want true", got.Value, err)
		}
		if got, err := st.evalScalarContains(arrLeft, arrMiss, &arena); err != nil || got.Value.Kind != KindBool || got.Value.BVal {
			t.Fatalf("ARRAY['a','b'] @> ARRAY['c'] = (%+v, %v), want false", got.Value, err)
		}
	})
}

func TestJSONBBuildObjectCanonicalKeyOrder(t *testing.T) {
	var st State
	var arena []byte
	var charge int64
	call := func(name string, args ...ScalarValue) string {
		t.Helper()
		arena = arena[:0]
		st.Values = args
		idx := make([]int32, len(args))
		for i := range args {
			idx[i] = int32(i)
		}
		got, err := st.evalJSONNonStrictFunc(name, idx, len(idx), &arena, nil, &charge)
		if err != nil {
			t.Fatalf("%s error: %v", name, err)
		}
		return string(got.Value.Raw)
	}
	s := func(v string) ScalarValue { return ScalarValue{Value: Scalar{Kind: KindString, SVal: v}} }
	n := func(v int64) ScalarValue { return ScalarValue{Value: Scalar{Kind: KindNumber, IsInt: true, IVal: v}} }

	if got := call("jsonb_build_object", s("kind"), s("buy"), s("cnt"), n(1)); got != `{"cnt":1,"kind":"buy"}` {
		t.Fatalf("jsonb_build_object kind/cnt = %s, want {\"cnt\":1,\"kind\":\"buy\"}", got)
	}
	if got := call("jsonb_build_object", s("a"), n(1), s("b"), n(2), s("a"), n(3)); got != `{"a":3,"b":2}` {
		t.Fatalf("jsonb_build_object dup keys = %s, want {\"a\":3,\"b\":2}", got)
	}
	if got := call("jsonb_build_object", s("zz"), n(1), s("a"), n(2), s("bb"), n(3), s("c"), n(4)); got != `{"a":2,"c":4,"bb":3,"zz":1}` {
		t.Fatalf("jsonb_build_object len+lex = %s, want {\"a\":2,\"c\":4,\"bb\":3,\"zz\":1}", got)
	}
	if got := call("json_build_object", s("kind"), s("buy"), s("cnt"), n(1)); got != `{"kind":"buy","cnt":1}` {
		t.Fatalf("json_build_object must preserve insertion order, got %s", got)
	}
	if got := string(AppendCanonicalJSONB(nil, []byte(`{"zz":1,"a":2,"bb":3,"c":4,"a":9}`))); got != `{"a":9,"c":4,"bb":3,"zz":1}` {
		t.Fatalf("AppendCanonicalJSONB len+lex = %s, want {\"a\":9,\"c\":4,\"bb\":3,\"zz\":1}", got)
	}

	// Warm zero-alloc check for jsonb_build_object with <= 16 pairs.
	st.Values = []ScalarValue{s("kind"), s("buy"), s("cnt"), n(1)}
	argIdx := []int32{0, 1, 2, 3}
	if _, err := st.evalJSONNonStrictFunc("jsonb_build_object", argIdx, 4, &arena, nil, &charge); err != nil {
		t.Fatal(err)
	}
	allocs := testing.AllocsPerRun(200, func() {
		arena = arena[:0]
		if _, err := st.evalJSONNonStrictFunc("jsonb_build_object", argIdx, 4, &arena, nil, &charge); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("warm jsonb_build_object allocs = %.2f, want 0", allocs)
	}
}
