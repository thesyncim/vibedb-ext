//go:build nocolbert

package ext

// ColBERTMaxSimFunc scores two flat row-major float32 token matrices of token
// width dim using late-interaction MaxSim.
type ColBERTMaxSimFunc func(query, doc []float32, dim int) float32

// SetColBERTMaxSimFunc is a no-op in builds with -tags nocolbert.
func SetColBERTMaxSimFunc(ColBERTMaxSimFunc) {}

func evalColBERTMaxSim(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	return dst, KindNull, false, errInvalidArg("colbert_maxsim is disabled in builds with -tags nocolbert")
}
