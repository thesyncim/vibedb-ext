package ext

import (
	"math"
	"math/rand"
	"testing"
)

func makeBenchVecF32(seed int64, n, dim int) []float32 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float32, n*dim)
	for i := range n {
		row := out[i*dim : (i+1)*dim]
		var sumSq float64
		for j := range dim {
			x := float32(rng.NormFloat64())
			row[j] = x
			sumSq += float64(x * x)
		}
		inv := float32(1.0 / math.Sqrt(sumSq))
		for j := range dim {
			row[j] *= inv
		}
	}
	return out
}

func makeBenchVecF64(seed int64, n, dim int) []float64 {
	rng := rand.New(rand.NewSource(seed))
	out := make([]float64, n*dim)
	for i := range n {
		row := out[i*dim : (i+1)*dim]
		var sumSq float64
		for j := range dim {
			x := rng.NormFloat64()
			row[j] = x
			sumSq += x * x
		}
		inv := 1.0 / math.Sqrt(sumSq)
		for j := range dim {
			row[j] *= inv
		}
	}
	return out
}

func BenchmarkVectorPairF32(b *testing.B) {
	for _, dim := range []int{384, 1536} {
		a := makeBenchVecF32(1, 1, dim)
		c := makeBenchVecF32(2, 1, dim)
		tag := "384d"
		if dim == 1536 {
			tag = "1536d"
		}
		b.Run("L2_"+tag, func(b *testing.B) {
			var sink float64
			for range b.N {
				sink += L2DistanceF32(a, c)
			}
			_ = sink
		})
		b.Run("Cosine_"+tag, func(b *testing.B) {
			var sink float64
			for range b.N {
				sink += CosineDistanceF32(a, c)
			}
			_ = sink
		})
		b.Run("IP_"+tag, func(b *testing.B) {
			var sink float64
			for range b.N {
				sink += InnerProductF32(a, c)
			}
			_ = sink
		})
		b.Run("L1_"+tag, func(b *testing.B) {
			var sink float64
			for range b.N {
				sink += L1DistanceF32(a, c)
			}
			_ = sink
		})
		b.Run("Norm_"+tag, func(b *testing.B) {
			var sink float64
			for range b.N {
				sink += VectorNormF32(a)
			}
			_ = sink
		})
	}
}

func BenchmarkVectorBatchBroadcastF32(b *testing.B) {
	const rows = 1024
	for _, dim := range []int{384, 1536} {
		cands := makeBenchVecF32(10, rows, dim)
		query := makeBenchVecF32(20, 1, dim)
		tag := "384d"
		if dim == 1536 {
			tag = "1536d"
		}
		inputs := []BatchColumn{
			{Kind: KindVector32, Dims: dim, Float32: cands},
			{Kind: KindVector32, Dims: dim, Float32: query, Broadcast: true},
		}
		var out BatchOutput
		for _, tc := range []struct {
			name string
			op   vectorOp
		}{
			{"L2_" + tag, vecOpL2},
			{"Cosine_" + tag, vecOpCosine},
			{"IP_" + tag, vecOpInner},
			{"L1_" + tag, vecOpL1},
		} {
			fn := evalBatchVectorBinary(tc.op)
			b.Run(tc.name, func(b *testing.B) {
				b.ReportAllocs()
				// Warm output buffer
				if err := fn(rows, inputs, &out); err != nil {
					b.Fatal(err)
				}
				b.ResetTimer()
				for range b.N {
					if err := fn(rows, inputs, &out); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
