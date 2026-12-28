//go:build !nocolbert

package ext

import (
	"fmt"
	"math"
	"sync/atomic"
)

// ColBERTMaxSimFunc scores two flat row-major float32 token matrices of token
// width dim using late-interaction MaxSim (sum over query tokens of the max
// dot product against any document token).
type ColBERTMaxSimFunc func(query, doc []float32, dim int) float32

var colbertMaxSimHook atomic.Pointer[ColBERTMaxSimFunc]

// SetColBERTMaxSimFunc registers a host-provided (for example, SIMD-accelerated)
// MaxSim kernel used by colbert_maxsim. Passing nil restores the pure-Go
// scalar fallback.
func SetColBERTMaxSimFunc(fn ColBERTMaxSimFunc) {
	if fn == nil {
		colbertMaxSimHook.Store(nil)
		return
	}
	colbertMaxSimHook.Store(&fn)
}

func defaultColBERTMaxSimF32(query, doc []float32, dim int) float32 {
	if dim <= 0 || len(query) == 0 || len(doc) == 0 {
		return 0
	}
	qTokens := len(query) / dim
	dTokens := len(doc) / dim
	if qTokens == 0 || dTokens == 0 {
		return 0
	}
	var sum float32
	for qi := range qTokens {
		q := query[qi*dim : (qi+1)*dim]
		best := float32(-math.MaxFloat32)
		for di := range dTokens {
			d := doc[di*dim : (di+1)*dim]
			var dot float32
			for k := range dim {
				dot += q[k] * d[k]
			}
			if dot > best {
				best = dot
			}
		}
		sum += best
	}
	return sum
}

// parseTokenMatrixF32 parses a JSON 2D array of float32 token vectors
// (`[[0.1,0.2],[0.3,0.4]]`) into dst with zero heap allocations once dst has
// capacity. Returns the flat token slice and the uniform per-token dimension.
func parseTokenMatrixF32(dst []float32, b []byte) ([]float32, int, error) {
	out := dst[:0]
	i := skipWS(b, 0)
	if i >= len(b) || b[i] != '[' {
		return out, 0, errInvalidText("colbert_maxsim expects a JSON array of token vectors")
	}
	i = skipWS(b, i+1)
	if i < len(b) && b[i] == ']' {
		i = skipWS(b, i+1)
		if i != len(b) {
			return out, 0, errInvalidText("trailing characters after token matrix")
		}
		return out, 0, nil
	}

	dim := -1
	for {
		if i >= len(b) || b[i] != '[' {
			return out, 0, errInvalidText("expected '[' for token vector in colbert_maxsim")
		}
		i = skipWS(b, i+1)
		tokStart := len(out)
		if i < len(b) && b[i] == ']' {
			i++
		} else {
			for {
				numStart := i
				for i < len(b) && b[i] != ',' && b[i] != ']' && !isWS(b[i]) {
					i++
				}
				if i == numStart {
					return out, 0, errInvalidText("empty number in token vector")
				}
				v, err := parseFloat64Bytes(b[numStart:i])
				if err != nil {
					return out, 0, err
				}
				out = append(out, float32(v))
				i = skipWS(b, i)
				if i >= len(b) {
					return out, 0, errInvalidText("unterminated token vector")
				}
				if b[i] == ',' {
					i = skipWS(b, i+1)
					continue
				}
				if b[i] == ']' {
					i++
					break
				}
				return out, 0, errInvalidText("unexpected character in token vector")
			}
		}
		tokDim := len(out) - tokStart
		if tokDim == 0 {
			return out, 0, errInvalidText("token vector cannot be empty")
		}
		if dim < 0 {
			dim = tokDim
		} else if tokDim != dim {
			return out, 0, errInvalidText(fmt.Sprintf("inconsistent token vector dimensions: %d vs %d", dim, tokDim))
		}
		i = skipWS(b, i)
		if i >= len(b) {
			return out, 0, errInvalidText("unterminated token matrix")
		}
		if b[i] == ',' {
			i = skipWS(b, i+1)
			continue
		}
		if b[i] == ']' {
			i = skipWS(b, i+1)
			if i != len(b) {
				return out, 0, errInvalidText("trailing characters after token matrix")
			}
			return out, dim, nil
		}
		return out, 0, errInvalidText("unexpected character in token matrix")
	}
}

// evalColBERTMaxSim evaluates colbert_maxsim(query_tokens, doc_tokens [, dim])
// using the registered ColBERTMaxSimFunc hook (or the built-in pure-Go scalar
// fallback) with pooled scratch buffers (0 allocs/op warm).
func evalColBERTMaxSim(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) < 2 || len(args) > 3 {
		return dst, KindNull, false, errInvalidArg("colbert_maxsim expects 2 or 3 arguments")
	}
	a, b := args[0], args[1]
	if (a.Kind != KindText && a.Kind != KindBytes) || (b.Kind != KindText && b.Kind != KindBytes) {
		return dst, KindNull, false, errInvalidArg("colbert_maxsim expects JSON/text token matrix arguments")
	}

	sc := vectorScratchPool.Get()
	var qa, db []float32
	var dim int
	var err error
	if len(args) == 3 {
		d64, ok := argAsFloat64(args[2])
		if !ok || d64 <= 0 || d64 != math.Trunc(d64) {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, errInvalidArg("colbert_maxsim dimension must be a positive integer")
		}
		dim = int(d64)
		qa, err = ParseVectorTextF32(sc.f32a[:0], a.Bytes)
		if err != nil {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, err
		}
		sc.f32a = qa
		db, err = ParseVectorTextF32(sc.f32b[:0], b.Bytes)
		if err != nil {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, err
		}
		sc.f32b = db
		if len(qa)%dim != 0 || len(db)%dim != 0 {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, errInvalidArg("colbert_maxsim flat vector length must be a multiple of dim")
		}
	} else {
		var dimA, dimB int
		qa, dimA, err = parseTokenMatrixF32(sc.f32a[:0], a.Bytes)
		if err != nil {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, err
		}
		sc.f32a = qa
		db, dimB, err = parseTokenMatrixF32(sc.f32b[:0], b.Bytes)
		if err != nil {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, err
		}
		sc.f32b = db
		if dimA == 0 || dimB == 0 {
			vectorScratchPool.Put(sc)
			return AppendFloat64(dst, 0), KindFloat64, false, nil
		}
		if dimA != dimB {
			vectorScratchPool.Put(sc)
			return dst, KindNull, false, errDimMismatch(dimA, dimB)
		}
		dim = dimA
	}

	var score float64
	if len(qa) > 0 && len(db) > 0 && dim > 0 {
		if fn := colbertMaxSimHook.Load(); fn != nil && *fn != nil {
			score = float64((*fn)(qa, db, dim))
		} else {
			score = float64(defaultColBERTMaxSimF32(qa, db, dim))
		}
	}
	vectorScratchPool.Put(sc)
	return AppendFloat64(dst, score), KindFloat64, false, nil
}
