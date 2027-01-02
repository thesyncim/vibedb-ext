package plan_test

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"math"
	"slices"
	"testing"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/plan"
	jit "github.com/thesyncim/vibeexpr"
	"github.com/thesyncim/vibekit/crc32c"
)

// Adding a new optimization must preserve the engine's exact int64 semantics.
func FuzzAffine(f *testing.F) {
	f.Add(int64(0), int64(-1), int64(12), int64(0))
	f.Add(int64(math.MinInt64), int64(math.MaxInt64), int64(3), int64(-7))
	f.Fuzz(func(t *testing.T, x, y, k, m int64) {
		var b jit.Builder
		b.Reset(2)
		a, c := b.Col(0), b.Col(1)
		diff := b.Binary(jit.OpSub, a, c)
		scaled := b.Binary(jit.OpMul, b.ConstI64(k), diff)
		root := b.Binary(jit.OpAdd, scaled, b.Binary(jit.OpSub, b.ConstI64(m), b.Unary(jit.OpNeg, diff)))
		q, err := b.Program(jit.SinkProjectI64, -1, root)
		if err != nil {
			t.Fatal(err)
		}
		p, err := plan.Project(q)
		if err != nil {
			t.Fatal(err)
		}
		in := jit.EvalInput{RowCount: 3, OutI64: make([]int64, 3)}
		in.Cols[0] = []int64{x, y, k}
		in.Cols[1] = []int64{y, y, y}
		var res jit.EvalResult
		if err := jit.EvalInterpreted(&q, &in, &res); err != nil {
			t.Fatal(err)
		}
		got, _, _, err := p.EvalInto(nil, []ext.Arg{ext.Int64Arg(x), ext.Int64Arg(y)})
		if err != nil || ext.DecodeInt64(got) != in.OutI64[0] {
			t.Fatal(got, err, in.OutI64)
		}
		cols := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: in.Cols[0]}, {Kind: ext.KindInt64, Int64: in.Cols[1]}}
		var out ext.BatchOutput
		for _, broadcast := range []bool{false, true} {
			cols[1].Broadcast = broadcast
			if err := p.EvalBatch(3, cols, &out); err != nil || !slices.Equal(out.Int64, in.OutI64) {
				t.Fatal(out, err, in.OutI64)
			}
		}
	})
}

func FuzzParse(f *testing.F) {
	p, err := plan.Unary(func(x plan.Value[int64]) plan.Value[int64] { return x.Add(x) })
	if err != nil {
		f.Fatal(err)
	}
	raw, err := base64.RawStdEncoding.DecodeString(p.Source())
	if err != nil {
		f.Fatal(err)
	}
	f.Add(raw)
	f.Add([]byte("in.any:social"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 9000 {
			return
		}
		plan.Parse(string(data))
		if len(data) < 24 {
			return
		}
		// Recompute the checksum to exercise structural and operand checks.
		buf := slices.Clone(data)
		binary.LittleEndian.PutUint32(buf[len(buf)-4:], crc32c.Checksum(buf[:len(buf)-4]))
		p, err := plan.Parse(base64.RawStdEncoding.EncodeToString(buf))
		if err != nil {
			return
		}
		if p.Arity() < 1 || p.Arity() > jit.MaxCols {
			t.Fatal(p.Arity())
		}
		if _, err := p.SQL("test_plan", false); err != nil {
			t.Fatal(err)
		}
	})
}

func TestConditionalNativeAndPortable(t *testing.T) {
	p, err := plan.Binary(func(x, y plan.Value[float64]) plan.Value[float64] {
		return x.AtLeast(y).Choose(x.Mul(y), x.Add(y))
	})
	if err != nil {
		t.Fatal(err)
	}
	cache := jit.NewCodeCache(4 << 20)
	defer cache.Close()
	bound, err := p.Bind(cache)
	if err != nil {
		t.Fatal(err)
	}
	cols := []ext.BatchColumn{{Kind: ext.KindFloat64, Float64: make([]float64, 1025)}, {Kind: ext.KindFloat64, Float64: make([]float64, 1025)}}
	for i := range cols[0].Float64 {
		cols[0].Float64[i] = float64(i % 13)
		cols[1].Float64[i] = float64(i % 9)
	}
	var a, b ext.BatchOutput
	for _, n := range []int{0, 1, 7, 32, 63, 1025} {
		if err := bound.EvalBatch(n, cols, &a); err != nil {
			t.Fatal(err)
		}
		if err := p.EvalBatch(n, cols, &b); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(a.Float64, b.Float64) {
			t.Fatal("engine mismatch", n)
		}
	}
}

func ExampleBinary() {
	type Points int64
	score, err := plan.Binary(func(reads, likes plan.Value[Points]) plan.Value[Points] {
		total := reads.Add(likes.Mul(likes.Const(5)))
		return likes.Less(likes.Const(3)).Choose(reads, total)
	})
	if err != nil {
		panic(err)
	}
	cols := []ext.BatchColumn{{Kind: ext.KindInt64, Int64: []int64{12, 12, 12}}, {Kind: ext.KindInt64, Int64: []int64{0, 2, 4}}}
	var out ext.BatchOutput
	if err := score.EvalBatch(3, cols, &out); err != nil {
		panic(err)
	}
	fmt.Println(out.Int64)
	// Output: [12 12 32]
}
