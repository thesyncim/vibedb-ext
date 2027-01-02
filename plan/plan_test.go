package plan_test

import (
	"errors"
	"math"
	"slices"
	"testing"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/plan"
	jit "github.com/thesyncim/vibeexpr"
	vg "github.com/thesyncim/vibegraph"
)

func build(t testing.TB, n int, fill func(func(int, int))) *vg.Reader {
	t.Helper()
	b := vg.NewBuilder(1)
	for range n {
		if _, err := b.AddNode(vg.NodeMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	fill(func(from, to int) {
		if err := b.AddEdge(uint32(from), vg.CSREdge{Target: uint32(to), Span: vg.InvalidSpanID}); err != nil {
			t.Fatal(err)
		}
	})
	buf, err := b.SealBytes()
	if err != nil {
		t.Fatal(err)
	}
	r, err := vg.OpenBytes(buf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

func tiny(t testing.TB) *vg.Reader {
	return build(t, 6, func(add func(int, int)) {
		for _, id := range []int{4, 2, 2, 3, 0} {
			add(id, 0)
		}
		for _, id := range []int{1, 4, 2, 2, 2} {
			add(id, 1)
		}
		add(3, 2)
	})
}

type Cents int64

func scale(t testing.TB) *plan.Program {
	t.Helper()
	p, err := plan.Unary(func(x plan.Value[Cents]) plan.Value[Cents] { return x.Mul(x.Const(3)).Add(x.Const(7)) })
	if err != nil {
		t.Fatal(err)
	}
	c := jit.NewCodeCache(4 << 20)
	t.Cleanup(func() {
		if err := c.Close(); err != nil {
			t.Error(err)
		}
	})
	p, err = p.Bind(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPlan(t *testing.T) {
	p := scale(t)
	q, err := plan.Parse(p.Source())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SQL("bad'name", false); err == nil {
		t.Fatal("identifier accepted")
	}
	for _, s := range []string{"", "in.any:", "in.any:a;drop", "in.count:x.y", "not an expression", p.Source() + "A", p.Source()[1:]} {
		if _, err := plan.Parse(s); err == nil {
			t.Fatalf("accepted %q", s)
		}
	}
	for _, fn := range []*plan.Program{p, q} {
		var out ext.BatchOutput
		in := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: []int64{-2, 100, 7, math.MaxInt64}, Nulls: []bool{false, true, false, false}}}
		if err := fn.EvalBatch(4, in, &out); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(out.Int64, []int64{1, 307, 28, math.MinInt64 + 4}) || !slices.Equal(out.Nulls, in[0].Nulls) {
			t.Fatal(out)
		}
		if err := fn.EvalBatch(5, in, &out); !errors.Is(err, plan.ErrInput) {
			t.Fatal(err)
		}
		dst, k, null, err := fn.EvalInto([]byte{9}, []ext.Arg{ext.Int64Arg(11)})
		if err != nil || k != ext.KindInt64 || null || dst[0] != 9 || ext.DecodeInt64(dst[1:]) != 40 {
			t.Fatal(dst, k, null, err)
		}
		if _, _, null, err := fn.EvalInto(nil, []ext.Arg{ext.NullArg()}); !null || err != nil {
			t.Fatal(null, err)
		}
	}
}

func TestPlanBoundaries(t *testing.T) {
	var b jit.Builder
	b.Reset(1)
	id := b.Binary(jit.OpAdd, b.Col(0), b.ParamI64(0))
	p, err := b.Program(jit.SinkProjectI64, -1, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Project(p); err == nil {
		t.Fatal("accepted parameter")
	}
	var saved plan.Value[int64]
	_, _ = plan.Unary(func(x plan.Value[int64]) plan.Value[int64] { saved = x; return x })
	if _, err := plan.Unary(func(x plan.Value[int64]) plan.Value[int64] { return x.Add(saved) }); err == nil {
		t.Fatal("accepted foreign handle")
	}
}

func TestFloatBroadcast(t *testing.T) {
	p, err := plan.Binary(func(x, y plan.Value[float64]) plan.Value[float64] { return x.Mul(y).Max(x.Const(0.5)) })
	if err != nil {
		t.Fatal(err)
	}
	var out ext.BatchOutput
	cols := []ext.BatchColumn{{Kind: ext.KindFloat64, Float64: make([]float64, 65)}, {Kind: ext.KindFloat64, Float64: []float64{2}, Broadcast: true}}
	for i := range cols[0].Float64 {
		cols[0].Float64[i] = float64(i)
	}
	if err := p.EvalBatch(65, cols, &out); err != nil {
		t.Fatal(err)
	}
	if out.Float64[0] != 0.5 || out.Float64[64] != 128 {
		t.Fatal(out)
	}
	cols[1].Nulls = []bool{true}
	if err := p.EvalBatch(65, cols, &out); err != nil || slices.Contains(out.Nulls, false) {
		t.Fatal(out, err)
	}
}

func TestFollowers(t *testing.T) {
	r := tiny(t)
	var out ext.BatchOutput
	for _, anyMatch := range []bool{false, true} {
		makePlan := plan.CommonFollowers
		if anyMatch {
			makePlan = plan.ShareFollower
		}
		p, err := makePlan("social")
		if err != nil {
			t.Fatal(err)
		}
		p, err = p.BindGraph(r)
		if err != nil {
			t.Fatal(err)
		}
		e := &ext.Extension{Name: "social", Version: "1.0"}
		if err := p.AddTo(e, "common_followers"); err != nil {
			t.Fatal(err)
		}
		reg := ext.NewRegistry()
		reg.MustRegister(e)
		m := ext.NewManagerFromRegistry(reg)
		if err := m.CreateExtension("social", ext.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		in := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: []int64{0}, Broadcast: true}, {Kind: ext.KindInt64, Int64: []int64{1, 2, 5, -1}, Nulls: []bool{false, false, false, true}}}
		if err := m.EvalBatch("common_followers", 4, in, &out); err != nil {
			t.Fatal(err)
		}
		if !out.Nulls[3] || anyMatch && !slices.Equal(out.Bool[:3], []bool{true, true, false}) || !anyMatch && !slices.Equal(out.Int64[:3], []int64{2, 1, 0}) {
			t.Fatal(out)
		}
		in[1].Nulls = nil
		if err := p.EvalBatch(4, in, &out); !errors.Is(err, plan.ErrInput) {
			t.Fatal(err)
		}
	}
}

func BenchmarkScale(b *testing.B) {
	p := scale(b)
	in := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: make([]int64, 1024)}}
	for i := range in[0].Int64 {
		in[0].Int64[i] = int64(i)
	}
	args := []ext.Arg{ext.Int64Arg(7)}
	var scratch [8]byte
	var out ext.BatchOutput
	out.ResetInt64(1024)
	b.Run("direct", func(b *testing.B) {
		for b.Loop() {
			for i, x := range in[0].Int64 {
				out.Int64[i] = x*3 + 7
			}
		}
	})
	b.Run("batch", func(b *testing.B) {
		for b.Loop() {
			if err := p.EvalBatch(1024, in, &out); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("scalar", func(b *testing.B) {
		for b.Loop() {
			args[0].Int64++
			if _, _, _, err := p.EvalInto(scratch[:0], args); err != nil {
				b.Fatal(err)
			}
		}
	})
}
func BenchmarkCommonFollowers(b *testing.B) {
	r := tiny(b)
	p, _ := plan.CommonFollowers("follows")
	p, err := p.BindGraph(r)
	if err != nil {
		b.Fatal(err)
	}
	in := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: make([]int64, 1024)}, {Kind: ext.KindInt64, Int64: make([]int64, 1024)}}
	for i := range in[1].Int64 {
		in[1].Int64[i] = 1
	}
	var out ext.BatchOutput
	out.ResetInt64(1024)
	for b.Loop() {
		if err := p.EvalBatch(1024, in, &out); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAgainstSets(t *testing.T) {
	const n = 47
	var followers [n]map[int]bool
	r := build(t, n, func(add func(int, int)) {
		for v := range n {
			followers[v] = map[int]bool{}
			for i := range v * 3 {
				src := (i*i + 17*v + 3*i) % n
				followers[v][src] = true
				add(src, v)
			}
		}
	})
	count, _ := plan.CommonFollowers("follows")
	f, err := count.BindGraph(r)
	if err != nil {
		t.Fatal(err)
	}
	share, _ := plan.ShareFollower("follows")
	filter, err := share.BindGraph(r)
	if err != nil {
		t.Fatal(err)
	}
	var out ext.BatchOutput
	in := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: make([]int64, n)}, {Kind: ext.KindInt64, Int64: make([]int64, n)}}
	for a := range n {
		for b := range n {
			in[0].Int64[b], in[1].Int64[b] = int64(a), int64(b)
		}
		if err := f.EvalBatch(n, in, &out); err != nil {
			t.Fatal(err)
		}
		selected, err := filter.SelectInto(nil, n, in)
		if err != nil {
			t.Fatal(err)
		}
		for b := range n {
			var want int64
			for src := range followers[a] {
				if followers[b][src] {
					want++
				}
			}
			if slices.Contains(selected, b) != (want > 0) {
				t.Fatal("wrong selection", a, b)
			}
			if got := out.Int64[b]; got != want {
				t.Fatalf("pair %d,%d: got %d want %d", a, b, got, want)
			}
		}
	}
}

func TestWarmZeroAlloc(t *testing.T) {
	p := scale(t)
	cols := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: make([]int64, 1024)}}
	args := []ext.Arg{ext.Int64Arg(11)}
	var scratch [8]byte
	var out ext.BatchOutput
	out.ResetInt64(1024)
	image := tiny(t)
	q, err := plan.ShareFollower("creators")
	if err != nil {
		t.Fatal(err)
	}
	match, err := q.BindGraph(image)
	if err != nil {
		t.Fatal(err)
	}
	pairs := []ext.BatchColumn{cols[0], {Kind: ext.KindInt64, Int64: []int64{1}, Broadcast: true}}
	dst := make([]int, 0, 1024)
	if got := testing.AllocsPerRun(100, func() {
		if err := p.EvalBatch(1024, cols, &out); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := p.EvalInto(scratch[:0], args); err != nil {
			t.Fatal(err)
		}
		selected, err := match.SelectInto(dst, 1024, pairs)
		if err != nil || len(selected) != 1024 {
			t.Fatal(len(selected), err)
		}
	}); got != 0 {
		t.Fatalf("warm allocations: %v", got)
	}
	if err := image.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := match.SelectInto(dst, 1024, pairs); !errors.Is(err, plan.ErrGraphClosed) {
		t.Fatal(err)
	}
}
