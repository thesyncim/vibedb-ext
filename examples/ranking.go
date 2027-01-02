package examples

import (
	ext "github.com/thesyncim/vibedb-ext"
	"math"
)

const (
	defaultHalfLifeDays = 30.0
	weightSim           = 0.65
	weightRecency       = 0.25
	weightAuthority     = 0.10
	maxAuthority        = 10.0
)

func Ranking() *ext.Extension {
	e := &ext.Extension{Name: "smart-ranker", Version: "2.0.0"}
	e.AddKernel("cosine_sim", ext.VectorPairKernel(cosine), ext.VolatilityImmutable)
	e.AddKernel("dot_product", ext.VectorPairKernel(ext.InnerProductF32), ext.VolatilityImmutable)
	e.AddKernel("l2_sq", ext.VectorPairKernel(ext.SquaredL2DistanceF32), ext.VolatilityImmutable)
	e.AddKernel("recency_decay", ext.Float64Kernel(func(age float64) float64 { return recencyDecay(age, defaultHalfLifeDays) }), ext.VolatilityImmutable)
	e.AddKernel("normalize_sim", ext.Float64Kernel(func(x float64) float64 { return float64(normalizeSim(float32(x))) }), ext.VolatilityImmutable)
	e.ScalarFuncs = append(e.ScalarFuncs, scalar("hybrid_rank", 5, ext.KindFloat64, func(dst []byte, a []ext.Arg) ([]byte, ext.Kind, bool, error) {
		age, ok := number(a[2])
		authority, ok2 := number(a[3])
		halfLife, ok3 := number(a[4])
		if !ok || !ok2 || !ok3 {
			return dst, ext.KindNull, false, errInput
		}
		sim, err := ext.EvalVectorPairF32(a[0], a[1], cosine)
		if err != nil {
			return dst, ext.KindNull, false, err
		}
		return ext.AppendFloat64(dst, hybridScore(sim, age, authority, halfLife)), ext.KindFloat64, false, nil
	}))
	return e
}

func cosine(a, b []float32) float64 {
	v := 1 - ext.CosineDistanceF32(a, b)
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func recencyDecay(ageDays, halfLife float64) float64 {
	if math.IsNaN(ageDays) {
		return 0
	}
	if ageDays <= 0 {
		return 1
	}
	if math.IsInf(ageDays, 1) || math.IsNaN(halfLife) || halfLife <= 0 {
		return 0
	}
	if math.IsInf(halfLife, 1) {
		return 1
	}
	return math.Exp(-math.Ln2 * (ageDays / halfLife))
}

func normalizeSim(v float32) float32 {
	f := float64(v)
	if math.IsNaN(f) {
		return 0
	}
	if f > 1 {
		f = 1
	} else if f < -1 {
		f = -1
	}
	return float32(0.5 * (f + 1.0))
}

func hybridScore(sim, ageDays, authority, halfLife float64) float64 {
	if math.IsNaN(sim) {
		sim = 0
	} else if sim > 1 {
		sim = 1
	} else if sim < -1 {
		sim = -1
	}
	if math.IsNaN(authority) || authority <= 0 {
		authority = 0
	} else if math.IsInf(authority, 1) || authority > maxAuthority {
		authority = maxAuthority
	}
	return weightSim*sim + weightRecency*recencyDecay(ageDays, halfLife) + weightAuthority*(authority/(1.0+authority))
}
