//go:build noext

package extops

import "errors"

// TrgmOps is disabled in noext builds.
type TrgmOps struct{}

func (o *TrgmOps) SetThreshold(_ float32) {}
func (o *TrgmOps) Threshold() float32     { return DefaultTrgmSimilarityThreshold }
func (o *TrgmOps) Similarity(_, _ string) float32 {
	return 0
}
func (o *TrgmOps) Matches(_, _ string) bool { return false }
func (o *TrgmOps) Distance(_, _ []byte) float64 {
	return 1.0
}

// SparseVecOps is disabled in noext builds.
type SparseVecOps struct{}

func (o *SparseVecOps) EvalBinaryOp(_ VectorOp, _, _ []byte) (float64, bool, error) {
	return 0, false, errors.New("extops: sparsevec is disabled in noext builds")
}
