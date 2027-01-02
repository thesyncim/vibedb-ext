package examples

import (
	ext "github.com/thesyncim/vibedb-ext"
	"math"
	"math/bits"
)

// Cents and BasisPoints share the BIGINT physical representation.
type Cents int64
type BasisPoints int64

func Pricing() *ext.Extension {
	e := &ext.Extension{Name: "fraud-pricing", Version: "2.0.0"}
	e.AddKernel("risk_score_bps", ext.Int64PairKernel(func(amount Cents, velocity int64) BasisPoints {
		return BasisPoints(riskScoreBps(int64(amount), velocity))
	}), ext.VolatilityImmutable)
	e.AddKernel("tiered_fee_cents", ext.Int64Kernel(func(amount Cents) Cents { return Cents(tieredFeeCents(int64(amount))) }), ext.VolatilityImmutable)
	e.AddKernel("amount_anomaly_z", ext.Float64Kernel(func(amount float64) float64 {
		return ewmaAnomalyScore(amount, policyRefMeanDollars, policyRefStddevDollars)
	}), ext.VolatilityImmutable)
	e.ScalarFuncs = append(e.ScalarFuncs, scalar("ewma_anomaly_score", 3, ext.KindFloat64, func(dst []byte, a []ext.Arg) ([]byte, ext.Kind, bool, error) {
		x, ok := number(a[0])
		y, ok2 := number(a[1])
		z, ok3 := number(a[2])
		if !ok || !ok2 || !ok3 {
			return dst, ext.KindNull, false, errInput
		}
		return ext.AppendFloat64(dst, ewmaAnomalyScore(x, y, z)), ext.KindFloat64, false, nil
	}))
	return e
}

// WeightedRisk is caller-owned partial aggregate state. The online mean
// avoids overflow of the product of two 64-bit integers.
type WeightedRisk struct{ mean, weight float64 }

func (s *WeightedRisk) Add(risk BasisPoints, amount Cents) {
	if amount > 0 {
		s.Merge(WeightedRisk{float64(risk), float64(amount)})
	}
}
func (s *WeightedRisk) Merge(other WeightedRisk) {
	if other.weight == 0 {
		return
	}
	s.weight += other.weight
	s.mean += (other.mean - s.mean) * (other.weight / s.weight)
}
func (s WeightedRisk) Value() float64 { return s.mean }

func clampI64(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampF64(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func riskScoreBps(amountCents, velocity24h int64) int64 {
	if amountCents <= 0 {
		v := clampI64(velocity24h, 0, 500)
		return clampI64(v*policyVelocityOnlyBps, 0, 10000)
	}
	logTier := int64(bits.Len64(uint64(amountCents)))
	score := policyBaseBps + logTier*policyLogTierBps
	vel := clampI64(velocity24h, 0, 500)
	if vel > policyVelocityFree {
		excess := vel - policyVelocityFree
		score += excess * policyVelocityStepBps
		if vel >= policyVelocitySpikeAt {
			score += policyVelocitySpikeBonusBps
		}
	}
	if amountCents >= policyHighAmountCents && vel >= policyHighAmountVel {
		extra := (vel - policyHighAmountVel + 1) * policyHighAmountVelBps
		if amountCents >= policyVeryHighAmountCents {
			extra += policyVeryHighBonusBps
		}
		score += extra
	}
	return clampI64(score, 0, 10000)
}

func tieredFeeCents(amountCents int64) int64 {
	if amountCents <= 0 {
		return 0
	}
	const (
		tier1Limit int64 = 10_000
		tier2Limit int64 = 100_000
	)
	fee := policyFixedFeeCents
	t1 := amountCents
	if t1 > tier1Limit {
		t1 = tier1Limit
	}
	fee += (t1 * policyTier1Bps) / 10000
	if amountCents > tier1Limit {
		t2 := amountCents - tier1Limit
		if t2 > tier2Limit-tier1Limit {
			t2 = tier2Limit - tier1Limit
		}
		fee += (t2 * policyTier2Bps) / 10000
	}
	if amountCents > tier2Limit {
		t3 := amountCents - tier2Limit
		maxT3 := (policyMaxFeeCents*10000)/policyTier3Bps + 1
		if t3 > maxT3 {
			return policyMaxFeeCents
		}
		fee += (t3 * policyTier3Bps) / 10000
	}
	return clampI64(fee, 0, policyMaxFeeCents)
}

func ewmaAnomalyScore(value, mean, stddev float64) float64 {
	if math.IsNaN(value) || math.IsNaN(mean) || math.IsNaN(stddev) ||
		math.IsInf(value, 0) || math.IsInf(mean, 0) || math.IsInf(stddev, 0) || stddev <= 0 {
		return 0
	}
	return clampF64((value-mean)/stddev, -policyMaxZScore, policyMaxZScore)
}
