package ext

import (
	"math"
	"strconv"
)

// Dispatch hooks overridden in vector_simd_arm64.go (NEON) and
// vector_simd_amd64.go (AVX2+FMA) when GOEXPERIMENT=simd is active.
var (
	l2DistSqF32Impl     = l2DistSqF32Scalar
	cosineDistF32Impl   = cosineDistF32Scalar
	innerProductF32Impl = innerProductF32Scalar
	l1DistF32Impl       = l1DistF32Scalar
	normSqF32Impl       = normSqF32Scalar

	l2DistSq4F32Impl          = l2DistSq4F32Scalar
	cosineDist4PreNormF32Impl = cosineDist4PreNormF32Scalar
	innerProduct4F32Impl      = innerProduct4F32Scalar
	l1Dist4F32Impl            = l1Dist4F32Scalar
	cosineDistPreNormF32Impl  = cosineDistPreNormF32Scalar

	l2DistSqF64Impl     = l2DistSqF64Scalar
	cosineDistF64Impl   = cosineDistF64Scalar
	innerProductF64Impl = innerProductF64Scalar
	l1DistF64Impl       = l1DistF64Scalar
	normSqF64Impl       = normSqF64Scalar
)

// --- Public zero-alloc float32 / float64 vector kernels ----------------------

// L2DistanceF32 computes Euclidean distance sqrt(sum((a[i]-b[i])^2)).
func L2DistanceF32(a, b []float32) float64 {
	return math.Sqrt(l2DistSqF32Impl(a, b))
}

// SquaredL2DistanceF32 computes sum((a[i]-b[i])^2) without a square root.
func SquaredL2DistanceF32(a, b []float32) float64 { return l2DistSqF32Impl(a, b) }

// CosineDistanceF32 computes 1 - (a·b)/(||a||*||b||) in a single fused pass.
// Returns NaN if either vector has zero norm, matching pgvector.
func CosineDistanceF32(a, b []float32) float64 {
	return cosineDistF32Impl(a, b)
}

// CosineDistancePreNormF32 computes cosine distance when qNormSq = ||q||^2 has
// already been computed.
func CosineDistancePreNormF32(cand, q []float32, qNormSq float64) float64 {
	return cosineDistPreNormF32Impl(cand, q, qNormSq)
}

// InnerProductF32 computes the dot product sum(a[i]*b[i]).
func InnerProductF32(a, b []float32) float64 {
	return innerProductF32Impl(a, b)
}

// L1DistanceF32 computes Manhattan distance sum(|a[i]-b[i]|).
func L1DistanceF32(a, b []float32) float64 {
	return l1DistF32Impl(a, b)
}

// VectorNormF32 computes Euclidean L2 norm sqrt(sum(a[i]^2)).
func VectorNormF32(a []float32) float64 {
	return math.Sqrt(normSqF32Impl(a))
}

// VectorNormSqF32 computes squared Euclidean norm sum(a[i]^2).
func VectorNormSqF32(a []float32) float64 {
	return normSqF32Impl(a)
}

// L2DistanceF64 computes Euclidean distance for float64 vectors.
func L2DistanceF64(a, b []float64) float64 {
	return math.Sqrt(l2DistSqF64Impl(a, b))
}

// CosineDistanceF64 computes 1 - (a·b)/(||a||*||b||) for float64 vectors.
func CosineDistanceF64(a, b []float64) float64 {
	return cosineDistF64Impl(a, b)
}

// InnerProductF64 computes the dot product sum(a[i]*b[i]) for float64 vectors.
func InnerProductF64(a, b []float64) float64 {
	return innerProductF64Impl(a, b)
}

// L1DistanceF64 computes Manhattan distance sum(|a[i]-b[i]|) for float64 vectors.
func L1DistanceF64(a, b []float64) float64 {
	return l1DistF64Impl(a, b)
}

// VectorNormF64 computes Euclidean L2 norm for float64 vectors.
func VectorNormF64(a []float64) float64 {
	return math.Sqrt(normSqF64Impl(a))
}

// --- Public zero-alloc 1-to-4 broadcast batch kernels ------------------------

// BatchL2DistanceBroadcastF32 computes L2 distance between query and each row
// in contiguous row-major cands (rows = len(dst), stride = dim), 4 candidates
// at a time.
func BatchL2DistanceBroadcastF32(dst []float64, cands, query []float32, dim int) {
	rows := len(dst)
	i := 0
	for ; i+4 <= rows; i += 4 {
		b0 := i * dim
		d0, d1, d2, d3 := l2DistSq4F32Impl(
			query[:dim],
			cands[b0:b0+dim],
			cands[b0+dim:b0+2*dim],
			cands[b0+2*dim:b0+3*dim],
			cands[b0+3*dim:b0+4*dim],
		)
		dst[i] = math.Sqrt(d0)
		dst[i+1] = math.Sqrt(d1)
		dst[i+2] = math.Sqrt(d2)
		dst[i+3] = math.Sqrt(d3)
	}
	for ; i < rows; i++ {
		base := i * dim
		dst[i] = math.Sqrt(l2DistSqF32Impl(cands[base:base+dim], query[:dim]))
	}
}

// BatchCosineDistanceBroadcastF32 computes cosine distance between query and each
// row in contiguous row-major cands, precomputing ||query||^2 once and
// scoring 4 candidates at a time.
func BatchCosineDistanceBroadcastF32(dst []float64, cands, query []float32, dim int) {
	rows := len(dst)
	if rows == 0 {
		return
	}
	q := query[:dim]
	qNormSq := normSqF32Impl(q)
	if qNormSq == 0 {
		nan := math.NaN()
		for i := range rows {
			dst[i] = nan
		}
		return
	}
	i := 0
	for ; i+4 <= rows; i += 4 {
		b0 := i * dim
		d0, d1, d2, d3 := cosineDist4PreNormF32Impl(
			q,
			cands[b0:b0+dim],
			cands[b0+dim:b0+2*dim],
			cands[b0+2*dim:b0+3*dim],
			cands[b0+3*dim:b0+4*dim],
			qNormSq,
		)
		dst[i] = d0
		dst[i+1] = d1
		dst[i+2] = d2
		dst[i+3] = d3
	}
	for ; i < rows; i++ {
		base := i * dim
		dst[i] = cosineDistPreNormF32Impl(cands[base:base+dim], q, qNormSq)
	}
}

// BatchInnerProductBroadcastF32 computes dot product between query and each row
// in contiguous row-major cands, 4 candidates at a time.
func BatchInnerProductBroadcastF32(dst []float64, cands, query []float32, dim int) {
	rows := len(dst)
	i := 0
	for ; i+4 <= rows; i += 4 {
		b0 := i * dim
		d0, d1, d2, d3 := innerProduct4F32Impl(
			query[:dim],
			cands[b0:b0+dim],
			cands[b0+dim:b0+2*dim],
			cands[b0+2*dim:b0+3*dim],
			cands[b0+3*dim:b0+4*dim],
		)
		dst[i] = d0
		dst[i+1] = d1
		dst[i+2] = d2
		dst[i+3] = d3
	}
	for ; i < rows; i++ {
		base := i * dim
		dst[i] = innerProductF32Impl(cands[base:base+dim], query[:dim])
	}
}

// BatchL1DistanceBroadcastF32 computes Manhattan distance between query and each
// row in contiguous row-major cands, 4 candidates at a time.
func BatchL1DistanceBroadcastF32(dst []float64, cands, query []float32, dim int) {
	rows := len(dst)
	i := 0
	for ; i+4 <= rows; i += 4 {
		b0 := i * dim
		d0, d1, d2, d3 := l1Dist4F32Impl(
			query[:dim],
			cands[b0:b0+dim],
			cands[b0+dim:b0+2*dim],
			cands[b0+2*dim:b0+3*dim],
			cands[b0+3*dim:b0+4*dim],
		)
		dst[i] = d0
		dst[i+1] = d1
		dst[i+2] = d2
		dst[i+3] = d3
	}
	for ; i < rows; i++ {
		base := i * dim
		dst[i] = l1DistF32Impl(cands[base:base+dim], query[:dim])
	}
}

// --- Zero-alloc vector transform, compare, format & bit distance helpers -----

// FormatVectorTextF32 appends pgvector text representation "[v0,v1,...]" to dst.
func FormatVectorTextF32(dst []byte, v []float32) []byte {
	dst = append(dst, '[')
	for i, x := range v {
		if i > 0 {
			dst = append(dst, ',')
		}
		if x == 0 {
			x = 0 // normalize -0 to 0 to match pgvector
		}
		dst = strconv.AppendFloat(dst, float64(x), 'g', -1, 32)
	}
	return append(dst, ']')
}

// L2NormalizeF32 appends v / ||v|| to dst. For a zero vector, appends a zero
// vector of the same length, matching pgvector.
func L2NormalizeF32(dst, v []float32) []float32 {
	norm := VectorNormF32(v)
	if norm == 0 || math.IsNaN(norm) {
		for range v {
			dst = append(dst, 0)
		}
		return dst
	}
	inv := float32(1.0 / norm)
	for _, x := range v {
		dst = append(dst, x*inv)
	}
	return dst
}

// BinaryQuantizeF32 appends pgvector binary_quantize ASCII bit string to dst:
// '1' for x > 0, '0' for x <= 0.
func BinaryQuantizeF32(dst []byte, v []float32) []byte {
	for _, x := range v {
		if x > 0 {
			dst = append(dst, '1')
		} else {
			dst = append(dst, '0')
		}
	}
	return dst
}

// CompareVectorF32 compares two float32 vectors lexicographically by numeric
// element value, then length, matching pgvector's vector_cmp.
func CompareVectorF32(a, b []float32) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := range n {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

// HammingDistanceBits computes Hamming distance between two ASCII '0'/'1' bit
// strings, matching pgvector's <~> operator.
func HammingDistanceBits(a, b []byte) (float64, error) {
	if len(a) != len(b) {
		return 0, errInvalidArg("different bit lengths")
	}
	var dist int64
	for i := range a {
		ba, bb := a[i], b[i]
		if (ba != '0' && ba != '1') || (bb != '0' && bb != '1') {
			return 0, errInvalidText("invalid bit string")
		}
		if ba != bb {
			dist++
		}
	}
	return float64(dist), nil
}

// JaccardDistanceBits computes Jaccard distance between two ASCII '0'/'1' bit
// strings, matching pgvector's <%> operator (returns 1 when both are all-zero).
func JaccardDistanceBits(a, b []byte) (float64, error) {
	if len(a) != len(b) {
		return 0, errInvalidArg("different bit lengths")
	}
	var inter, union int64
	for i := range a {
		ba, bb := a[i], b[i]
		if (ba != '0' && ba != '1') || (bb != '0' && bb != '1') {
			return 0, errInvalidText("invalid bit string")
		}
		a1 := ba == '1'
		b1 := bb == '1'
		if a1 && b1 {
			inter++
		}
		if a1 || b1 {
			union++
		}
	}
	if union == 0 {
		return 1.0, nil
	}
	return 1.0 - float64(inter)/float64(union), nil
}

// --- Portable 4x-unrolled scalar reference kernels ---------------------------

func finalizeCosine(dot, normASq, normBSq float64) float64 {
	if normASq == 0 || normBSq == 0 {
		return math.NaN()
	}
	denom := math.Sqrt(normASq) * math.Sqrt(normBSq)
	if denom == 0 {
		return math.NaN()
	}
	sim := dot / denom
	if sim > 1.0 {
		sim = 1.0
	} else if sim < -1.0 {
		sim = -1.0
	}
	return 1.0 - sim
}

func l2DistSqF32Scalar(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		d0 := float64(a[i]) - float64(b[i])
		d1 := float64(a[i+1]) - float64(b[i+1])
		d2 := float64(a[i+2]) - float64(b[i+2])
		d3 := float64(a[i+3]) - float64(b[i+3])
		s0 += d0 * d0
		s1 += d1 * d1
		s2 += d2 * d2
		s3 += d3 * d3
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		d := float64(a[i]) - float64(b[i])
		sum += d * d
	}
	return sum
}

func cosineDistF32Scalar(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var dot0, dot1, na0, na1, nb0, nb1 float64
	i := 0
	for ; i+2 <= n; i += 2 {
		a0, b0 := float64(a[i]), float64(b[i])
		a1, b1 := float64(a[i+1]), float64(b[i+1])
		dot0 += a0 * b0
		dot1 += a1 * b1
		na0 += a0 * a0
		na1 += a1 * a1
		nb0 += b0 * b0
		nb1 += b1 * b1
	}
	dot := dot0 + dot1
	na := na0 + na1
	nb := nb0 + nb1
	for ; i < n; i++ {
		av, bv := float64(a[i]), float64(b[i])
		dot += av * bv
		na += av * av
		nb += bv * bv
	}
	return finalizeCosine(dot, na, nb)
}

func cosineDistPreNormF32Scalar(cand, q []float32, qNormSq float64) float64 {
	if qNormSq == 0 {
		return math.NaN()
	}
	n := len(cand)
	if len(q) < n {
		n = len(q)
	}
	var dot0, dot1, nc0, nc1 float64
	i := 0
	for ; i+2 <= n; i += 2 {
		c0, q0 := float64(cand[i]), float64(q[i])
		c1, q1 := float64(cand[i+1]), float64(q[i+1])
		dot0 += c0 * q0
		dot1 += c1 * q1
		nc0 += c0 * c0
		nc1 += c1 * c1
	}
	dot := dot0 + dot1
	nc := nc0 + nc1
	for ; i < n; i++ {
		cv, qv := float64(cand[i]), float64(q[i])
		dot += cv * qv
		nc += cv * cv
	}
	return finalizeCosine(dot, nc, qNormSq)
}

func innerProductF32Scalar(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += float64(a[i]) * float64(b[i])
		s1 += float64(a[i+1]) * float64(b[i+1])
		s2 += float64(a[i+2]) * float64(b[i+2])
		s3 += float64(a[i+3]) * float64(b[i+3])
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += float64(a[i]) * float64(b[i])
	}
	return sum
}

func l1DistF32Scalar(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += math.Abs(float64(a[i]) - float64(b[i]))
		s1 += math.Abs(float64(a[i+1]) - float64(b[i+1]))
		s2 += math.Abs(float64(a[i+2]) - float64(b[i+2]))
		s3 += math.Abs(float64(a[i+3]) - float64(b[i+3]))
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += math.Abs(float64(a[i]) - float64(b[i]))
	}
	return sum
}

func normSqF32Scalar(a []float32) float64 {
	n := len(a)
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		v0, v1, v2, v3 := float64(a[i]), float64(a[i+1]), float64(a[i+2]), float64(a[i+3])
		s0 += v0 * v0
		s1 += v1 * v1
		s2 += v2 * v2
		s3 += v3 * v3
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		v := float64(a[i])
		sum += v * v
	}
	return sum
}

func l2DistSq4F32Scalar(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	var s0, s1, s2, s3 float64
	for i := range n {
		qv := float64(q[i])
		d0 := float64(c0[i]) - qv
		d1 := float64(c1[i]) - qv
		d2 := float64(c2[i]) - qv
		d3 := float64(c3[i]) - qv
		s0 += d0 * d0
		s1 += d1 * d1
		s2 += d2 * d2
		s3 += d3 * d3
	}
	return s0, s1, s2, s3
}

func cosineDist4PreNormF32Scalar(q, c0, c1, c2, c3 []float32, qNormSq float64) (float64, float64, float64, float64) {
	n := len(q)
	var dot0, dot1, dot2, dot3 float64
	var n0, n1, n2, n3 float64
	for i := range n {
		qv := float64(q[i])
		v0, v1, v2, v3 := float64(c0[i]), float64(c1[i]), float64(c2[i]), float64(c3[i])
		dot0 += v0 * qv
		dot1 += v1 * qv
		dot2 += v2 * qv
		dot3 += v3 * qv
		n0 += v0 * v0
		n1 += v1 * v1
		n2 += v2 * v2
		n3 += v3 * v3
	}
	return finalizeCosine(dot0, n0, qNormSq),
		finalizeCosine(dot1, n1, qNormSq),
		finalizeCosine(dot2, n2, qNormSq),
		finalizeCosine(dot3, n3, qNormSq)
}

func innerProduct4F32Scalar(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	var s0, s1, s2, s3 float64
	for i := range n {
		qv := float64(q[i])
		s0 += float64(c0[i]) * qv
		s1 += float64(c1[i]) * qv
		s2 += float64(c2[i]) * qv
		s3 += float64(c3[i]) * qv
	}
	return s0, s1, s2, s3
}

func l1Dist4F32Scalar(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	var s0, s1, s2, s3 float64
	for i := range n {
		qv := float64(q[i])
		s0 += math.Abs(float64(c0[i]) - qv)
		s1 += math.Abs(float64(c1[i]) - qv)
		s2 += math.Abs(float64(c2[i]) - qv)
		s3 += math.Abs(float64(c3[i]) - qv)
	}
	return s0, s1, s2, s3
}

func l2DistSqF64Scalar(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		d0 := a[i] - b[i]
		d1 := a[i+1] - b[i+1]
		d2 := a[i+2] - b[i+2]
		d3 := a[i+3] - b[i+3]
		s0 += d0 * d0
		s1 += d1 * d1
		s2 += d2 * d2
		s3 += d3 * d3
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		d := a[i] - b[i]
		sum += d * d
	}
	return sum
}

func cosineDistF64Scalar(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var dot0, dot1, na0, na1, nb0, nb1 float64
	i := 0
	for ; i+2 <= n; i += 2 {
		a0, b0 := a[i], b[i]
		a1, b1 := a[i+1], b[i+1]
		dot0 += a0 * b0
		dot1 += a1 * b1
		na0 += a0 * a0
		na1 += a1 * a1
		nb0 += b0 * b0
		nb1 += b1 * b1
	}
	dot := dot0 + dot1
	na := na0 + na1
	nb := nb0 + nb1
	for ; i < n; i++ {
		av, bv := a[i], b[i]
		dot += av * bv
		na += av * av
		nb += bv * bv
	}
	return finalizeCosine(dot, na, nb)
}

func innerProductF64Scalar(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += a[i] * b[i]
		s1 += a[i+1] * b[i+1]
		s2 += a[i+2] * b[i+2]
		s3 += a[i+3] * b[i+3]
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func l1DistF64Scalar(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		s0 += math.Abs(a[i] - b[i])
		s1 += math.Abs(a[i+1] - b[i+1])
		s2 += math.Abs(a[i+2] - b[i+2])
		s3 += math.Abs(a[i+3] - b[i+3])
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += math.Abs(a[i] - b[i])
	}
	return sum
}

func normSqF64Scalar(a []float64) float64 {
	n := len(a)
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+4 <= n; i += 4 {
		v0, v1, v2, v3 := a[i], a[i+1], a[i+2], a[i+3]
		s0 += v0 * v0
		s1 += v1 * v1
		s2 += v2 * v2
		s3 += v3 * v3
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		v := a[i]
		sum += v * v
	}
	return sum
}
