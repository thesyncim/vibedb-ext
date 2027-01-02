//go:build !noext

package extops

import (
	"fmt"
	"math"

	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibetin/trgm"
	"github.com/thesyncim/vibevec/sparsevec"
)

// TrgmOps evaluates PostgreSQL pg_trgm similarity, `%` match, and `<->`
// distance operators at 0 B/op, 0 allocs/op using a reusable WordScratch.
type TrgmOps struct {
	scratch      trgm.WordScratch
	threshold    float32
	thresholdSet bool
}

// SetThreshold configures the similarity threshold used by Matches (`%`).
func (o *TrgmOps) SetThreshold(threshold float32) {
	o.threshold = threshold
	o.thresholdSet = true
}

// Threshold returns the active similarity threshold (default 0.3).
func (o *TrgmOps) Threshold() float32 {
	if o.thresholdSet {
		return o.threshold
	}
	return DefaultTrgmSimilarityThreshold
}

// Similarity returns pg_trgm similarity(a, b) in [0, 1] at 0 allocs/op.
func (o *TrgmOps) Similarity(a, b string) float32 {
	return trgm.TextSimilarity(a, b, trgm.ExtractOptions{}, &o.scratch)
}

// Matches evaluates pg_trgm's `%` operator (similarity(a, b) >= threshold) at 0 allocs/op.
func (o *TrgmOps) Matches(a, b string) bool {
	return o.Similarity(a, b) >= o.Threshold()
}

// Distance evaluates pg_trgm's `<->` operator (1.0 - similarity(a, b)) at 0 allocs/op.
func (o *TrgmOps) Distance(a, b []byte) float64 {
	sim := trgm.TextSimilarity(byteview.String(a), byteview.String(b), trgm.ExtractOptions{}, &o.scratch)
	return 1.0 - float64(sim)
}

// SparseVecOps evaluates pgvector sparsevec infix operators (<#>, <=>, <->)
// at 0 B/op, 0 allocs/op using reusable SparseVec parse buffers.
type SparseVecOps struct {
	a sparsevec.SparseVec
	b sparsevec.SparseVec
}

// EvalBinaryOp parses aBytes and bBytes into reusable scratch buffers and
// evaluates op. Returns (dist, false, nil) when the result is NaN or Inf
// (mapping to SQL NULL), (dist, true, nil) for finite values, or an error on
// invalid input, dimension mismatch (wrapping sparsevec.ErrDimMismatch), or
// unknown operator.
func (o *SparseVecOps) EvalBinaryOp(op VectorOp, aBytes, bBytes []byte) (val float64, valid bool, err error) {
	if err := sparsevec.ParseBytesInto(&o.a, aBytes); err != nil {
		return 0, false, err
	}
	if err := sparsevec.ParseBytesInto(&o.b, bBytes); err != nil {
		return 0, false, err
	}
	var dist float32
	switch op {
	case VectorOpInnerProduct:
		dist, err = sparsevec.NegativeInnerProductChecked(o.a, o.b)
	case VectorOpCosineDist:
		dist, err = sparsevec.CosineDistanceChecked(o.a, o.b)
	case VectorOpL2Dist:
		dist, err = sparsevec.L2DistanceChecked(o.a, o.b)
	default:
		return 0, false, fmt.Errorf("extops: invalid sparsevec binary op %d", op)
	}
	if err != nil {
		return 0, false, err
	}
	f := float64(dist)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false, nil
	}
	return f, true, nil
}
