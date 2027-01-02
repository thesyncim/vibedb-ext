//go:build go1.27 && !go1.28 && goexperiment.simd && amd64

package ext

import (
	"math"
	"simd/archsimd"
)

func init() {
	if !archsimd.X86.AVX2() || !archsimd.X86.FMA() {
		return
	}
	l2DistSqF32Impl = l2DistSqF32AVX2
	cosineDistF32Impl = cosineDistF32AVX2
	cosineDistPreNormF32Impl = cosineDistPreNormF32AVX2
	innerProductF32Impl = innerProductF32AVX2
	l1DistF32Impl = l1DistF32AVX2
	normSqF32Impl = normSqF32AVX2

	l2DistSq4F32Impl = l2DistSq4F32AVX2
	cosineDist4PreNormF32Impl = cosineDist4PreNormF32AVX2
	innerProduct4F32Impl = innerProduct4F32AVX2
	l1Dist4F32Impl = l1Dist4F32AVX2

	l2DistSqF64Impl = l2DistSqF64AVX2
	cosineDistF64Impl = cosineDistF64AVX2
	innerProductF64Impl = innerProductF64AVX2
	l1DistF64Impl = l1DistF64AVX2
	normSqF64Impl = normSqF64AVX2
}

func sumF32x8ToF64(v archsimd.Float32x8) float64 {
	var tmp [8]float32
	v.StoreArray(&tmp)
	return ((float64(tmp[0]) + float64(tmp[1])) + (float64(tmp[2]) + float64(tmp[3]))) +
		((float64(tmp[4]) + float64(tmp[5])) + (float64(tmp[6]) + float64(tmp[7])))
}

func sumF64x4(v archsimd.Float64x4) float64 {
	var tmp [4]float64
	v.StoreArray(&tmp)
	return (tmp[0] + tmp[1]) + (tmp[2] + tmp[3])
}

func finiteF64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func l2DistSqF32AVX2(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 8 {
		return l2DistSqF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat32x8(0)
	acc1 := archsimd.BroadcastFloat32x8(0)
	acc2 := archsimd.BroadcastFloat32x8(0)
	acc3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+32 <= n; i += 32 {
		pa := (*[32]float32)(a[i : i+32])
		pb := (*[32]float32)(b[i : i+32])
		d0 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[0:8])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[0:8])))
		d1 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[8:16])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[8:16])))
		d2 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[16:24])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[16:24])))
		d3 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[24:32])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[24:32])))
		acc0 = d0.MulAdd(d0, acc0)
		acc1 = d1.MulAdd(d1, acc1)
		acc2 = d2.MulAdd(d2, acc2)
		acc3 = d3.MulAdd(d3, acc3)
	}
	for ; i+8 <= n; i += 8 {
		d := archsimd.LoadFloat32x8Array((*[8]float32)(a[i : i+8])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(b[i : i+8])))
		acc0 = d.MulAdd(d, acc0)
	}
	sum := sumF32x8ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		d := float64(a[i]) - float64(b[i])
		sum += d * d
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(sum) {
		return l2DistSqF32Scalar(a, b)
	}
	return sum
}

func cosineDistF32AVX2(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 8 {
		return cosineDistF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	dot0 := archsimd.BroadcastFloat32x8(0)
	dot1 := archsimd.BroadcastFloat32x8(0)
	na0 := archsimd.BroadcastFloat32x8(0)
	na1 := archsimd.BroadcastFloat32x8(0)
	nb0 := archsimd.BroadcastFloat32x8(0)
	nb1 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float32)(a[i : i+16])
		pb := (*[16]float32)(b[i : i+16])
		va0 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[0:8]))
		vb0 := archsimd.LoadFloat32x8Array((*[8]float32)(pb[0:8]))
		va1 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[8:16]))
		vb1 := archsimd.LoadFloat32x8Array((*[8]float32)(pb[8:16]))
		dot0 = va0.MulAdd(vb0, dot0)
		dot1 = va1.MulAdd(vb1, dot1)
		na0 = va0.MulAdd(va0, na0)
		na1 = va1.MulAdd(va1, na1)
		nb0 = vb0.MulAdd(vb0, nb0)
		nb1 = vb1.MulAdd(vb1, nb1)
	}
	for ; i+8 <= n; i += 8 {
		va := archsimd.LoadFloat32x8Array((*[8]float32)(a[i : i+8]))
		vb := archsimd.LoadFloat32x8Array((*[8]float32)(b[i : i+8]))
		dot0 = va.MulAdd(vb, dot0)
		na0 = va.MulAdd(va, na0)
		nb0 = vb.MulAdd(vb, nb0)
	}
	dot := sumF32x8ToF64(dot0.Add(dot1))
	na := sumF32x8ToF64(na0.Add(na1))
	nb := sumF32x8ToF64(nb0.Add(nb1))
	for ; i < n; i++ {
		av, bv := float64(a[i]), float64(b[i])
		dot += av * bv
		na += av * av
		nb += bv * bv
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(dot) || !finiteF64(na) || !finiteF64(nb) {
		return cosineDistF32Scalar(a, b)
	}
	return finalizeCosine(dot, na, nb)
}

func cosineDistPreNormF32AVX2(cand, q []float32, qNormSq float64) float64 {
	if qNormSq == 0 {
		return math.NaN()
	}
	n := len(cand)
	if len(q) < n {
		n = len(q)
	}
	if n < 8 {
		return cosineDistPreNormF32Scalar(cand, q, qNormSq)
	}
	cand, q = cand[:n], q[:n]
	dot0 := archsimd.BroadcastFloat32x8(0)
	dot1 := archsimd.BroadcastFloat32x8(0)
	dot2 := archsimd.BroadcastFloat32x8(0)
	dot3 := archsimd.BroadcastFloat32x8(0)
	nc0 := archsimd.BroadcastFloat32x8(0)
	nc1 := archsimd.BroadcastFloat32x8(0)
	nc2 := archsimd.BroadcastFloat32x8(0)
	nc3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+32 <= n; i += 32 {
		pc := (*[32]float32)(cand[i : i+32])
		pq := (*[32]float32)(q[i : i+32])
		vc0 := archsimd.LoadFloat32x8Array((*[8]float32)(pc[0:8]))
		vq0 := archsimd.LoadFloat32x8Array((*[8]float32)(pq[0:8]))
		vc1 := archsimd.LoadFloat32x8Array((*[8]float32)(pc[8:16]))
		vq1 := archsimd.LoadFloat32x8Array((*[8]float32)(pq[8:16]))
		dot0 = vc0.MulAdd(vq0, dot0)
		dot1 = vc1.MulAdd(vq1, dot1)
		nc0 = vc0.MulAdd(vc0, nc0)
		nc1 = vc1.MulAdd(vc1, nc1)

		vc2 := archsimd.LoadFloat32x8Array((*[8]float32)(pc[16:24]))
		vq2 := archsimd.LoadFloat32x8Array((*[8]float32)(pq[16:24]))
		vc3 := archsimd.LoadFloat32x8Array((*[8]float32)(pc[24:32]))
		vq3 := archsimd.LoadFloat32x8Array((*[8]float32)(pq[24:32]))
		dot2 = vc2.MulAdd(vq2, dot2)
		dot3 = vc3.MulAdd(vq3, dot3)
		nc2 = vc2.MulAdd(vc2, nc2)
		nc3 = vc3.MulAdd(vc3, nc3)
	}
	for ; i+8 <= n; i += 8 {
		vc := archsimd.LoadFloat32x8Array((*[8]float32)(cand[i : i+8]))
		vq := archsimd.LoadFloat32x8Array((*[8]float32)(q[i : i+8]))
		dot0 = vc.MulAdd(vq, dot0)
		nc0 = vc.MulAdd(vc, nc0)
	}
	dot := sumF32x8ToF64(dot0.Add(dot1).Add(dot2.Add(dot3)))
	nc := sumF32x8ToF64(nc0.Add(nc1).Add(nc2.Add(nc3)))
	for ; i < n; i++ {
		cv, qv := float64(cand[i]), float64(q[i])
		dot += cv * qv
		nc += cv * cv
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(dot) || !finiteF64(nc) {
		return cosineDistPreNormF32Scalar(cand, q, qNormSq)
	}
	return finalizeCosine(dot, nc, qNormSq)
}

func innerProductF32AVX2(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 8 {
		return innerProductF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat32x8(0)
	acc1 := archsimd.BroadcastFloat32x8(0)
	acc2 := archsimd.BroadcastFloat32x8(0)
	acc3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+32 <= n; i += 32 {
		pa := (*[32]float32)(a[i : i+32])
		pb := (*[32]float32)(b[i : i+32])
		acc0 = archsimd.LoadFloat32x8Array((*[8]float32)(pa[0:8])).MulAdd(archsimd.LoadFloat32x8Array((*[8]float32)(pb[0:8])), acc0)
		acc1 = archsimd.LoadFloat32x8Array((*[8]float32)(pa[8:16])).MulAdd(archsimd.LoadFloat32x8Array((*[8]float32)(pb[8:16])), acc1)
		acc2 = archsimd.LoadFloat32x8Array((*[8]float32)(pa[16:24])).MulAdd(archsimd.LoadFloat32x8Array((*[8]float32)(pb[16:24])), acc2)
		acc3 = archsimd.LoadFloat32x8Array((*[8]float32)(pa[24:32])).MulAdd(archsimd.LoadFloat32x8Array((*[8]float32)(pb[24:32])), acc3)
	}
	for ; i+8 <= n; i += 8 {
		acc0 = archsimd.LoadFloat32x8Array((*[8]float32)(a[i:i+8])).MulAdd(archsimd.LoadFloat32x8Array((*[8]float32)(b[i:i+8])), acc0)
	}
	sum := sumF32x8ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += float64(a[i]) * float64(b[i])
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(sum) {
		return innerProductF32Scalar(a, b)
	}
	return sum
}

func l1DistF32AVX2(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 8 {
		return l1DistF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat32x8(0)
	acc1 := archsimd.BroadcastFloat32x8(0)
	acc2 := archsimd.BroadcastFloat32x8(0)
	acc3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+32 <= n; i += 32 {
		pa := (*[32]float32)(a[i : i+32])
		pb := (*[32]float32)(b[i : i+32])
		acc0 = acc0.Add(archsimd.LoadFloat32x8Array((*[8]float32)(pa[0:8])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[0:8]))).Abs())
		acc1 = acc1.Add(archsimd.LoadFloat32x8Array((*[8]float32)(pa[8:16])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[8:16]))).Abs())
		acc2 = acc2.Add(archsimd.LoadFloat32x8Array((*[8]float32)(pa[16:24])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[16:24]))).Abs())
		acc3 = acc3.Add(archsimd.LoadFloat32x8Array((*[8]float32)(pa[24:32])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(pb[24:32]))).Abs())
	}
	for ; i+8 <= n; i += 8 {
		acc0 = acc0.Add(archsimd.LoadFloat32x8Array((*[8]float32)(a[i : i+8])).Sub(archsimd.LoadFloat32x8Array((*[8]float32)(b[i : i+8]))).Abs())
	}
	sum := sumF32x8ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += math.Abs(float64(a[i]) - float64(b[i]))
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(sum) {
		return l1DistF32Scalar(a, b)
	}
	return sum
}

func normSqF32AVX2(a []float32) float64 {
	n := len(a)
	if n < 8 {
		return normSqF32Scalar(a)
	}
	a = a[:n]
	acc0 := archsimd.BroadcastFloat32x8(0)
	acc1 := archsimd.BroadcastFloat32x8(0)
	acc2 := archsimd.BroadcastFloat32x8(0)
	acc3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+32 <= n; i += 32 {
		pa := (*[32]float32)(a[i : i+32])
		v0 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[0:8]))
		v1 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[8:16]))
		v2 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[16:24]))
		v3 := archsimd.LoadFloat32x8Array((*[8]float32)(pa[24:32]))
		acc0 = v0.MulAdd(v0, acc0)
		acc1 = v1.MulAdd(v1, acc1)
		acc2 = v2.MulAdd(v2, acc2)
		acc3 = v3.MulAdd(v3, acc3)
	}
	for ; i+8 <= n; i += 8 {
		v := archsimd.LoadFloat32x8Array((*[8]float32)(a[i : i+8]))
		acc0 = v.MulAdd(v, acc0)
	}
	sum := sumF32x8ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		v := float64(a[i])
		sum += v * v
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(sum) {
		return normSqF32Scalar(a)
	}
	return sum
}

// --- 1-to-4 query-vs-candidates AVX2+FMA batch kernels -----------------------

func l2DistSq4F32AVX2(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	if n < 8 {
		return l2DistSq4F32Scalar(q, c0, c1, c2, c3)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	a0 := archsimd.BroadcastFloat32x8(0)
	a1 := archsimd.BroadcastFloat32x8(0)
	a2 := archsimd.BroadcastFloat32x8(0)
	a3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		vq := archsimd.LoadFloat32x8Array((*[8]float32)(q[i : i+8]))
		d0 := archsimd.LoadFloat32x8Array((*[8]float32)(c0[i : i+8])).Sub(vq)
		d1 := archsimd.LoadFloat32x8Array((*[8]float32)(c1[i : i+8])).Sub(vq)
		d2 := archsimd.LoadFloat32x8Array((*[8]float32)(c2[i : i+8])).Sub(vq)
		d3 := archsimd.LoadFloat32x8Array((*[8]float32)(c3[i : i+8])).Sub(vq)
		a0 = d0.MulAdd(d0, a0)
		a1 = d1.MulAdd(d1, a1)
		a2 = d2.MulAdd(d2, a2)
		a3 = d3.MulAdd(d3, a3)
	}
	s0, s1, s2, s3 := sumF32x8ToF64(a0), sumF32x8ToF64(a1), sumF32x8ToF64(a2), sumF32x8ToF64(a3)
	for ; i < n; i++ {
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
	archsimd.ClearAVXUpperBits()
	if !finiteF64(s0) || !finiteF64(s1) || !finiteF64(s2) || !finiteF64(s3) {
		return l2DistSq4F32Scalar(q, c0, c1, c2, c3)
	}
	return s0, s1, s2, s3
}

func cosineDist4PreNormF32AVX2(q, c0, c1, c2, c3 []float32, qNormSq float64) (float64, float64, float64, float64) {
	n := len(q)
	if n < 8 {
		return cosineDist4PreNormF32Scalar(q, c0, c1, c2, c3, qNormSq)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	dot0 := archsimd.BroadcastFloat32x8(0)
	dot1 := archsimd.BroadcastFloat32x8(0)
	dot2 := archsimd.BroadcastFloat32x8(0)
	dot3 := archsimd.BroadcastFloat32x8(0)
	n0 := archsimd.BroadcastFloat32x8(0)
	n1 := archsimd.BroadcastFloat32x8(0)
	n2 := archsimd.BroadcastFloat32x8(0)
	n3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		vq := archsimd.LoadFloat32x8Array((*[8]float32)(q[i : i+8]))
		v0 := archsimd.LoadFloat32x8Array((*[8]float32)(c0[i : i+8]))
		v1 := archsimd.LoadFloat32x8Array((*[8]float32)(c1[i : i+8]))
		v2 := archsimd.LoadFloat32x8Array((*[8]float32)(c2[i : i+8]))
		v3 := archsimd.LoadFloat32x8Array((*[8]float32)(c3[i : i+8]))
		dot0 = v0.MulAdd(vq, dot0)
		dot1 = v1.MulAdd(vq, dot1)
		dot2 = v2.MulAdd(vq, dot2)
		dot3 = v3.MulAdd(vq, dot3)
		n0 = v0.MulAdd(v0, n0)
		n1 = v1.MulAdd(v1, n1)
		n2 = v2.MulAdd(v2, n2)
		n3 = v3.MulAdd(v3, n3)
	}
	d0, d1, d2, d3 := sumF32x8ToF64(dot0), sumF32x8ToF64(dot1), sumF32x8ToF64(dot2), sumF32x8ToF64(dot3)
	ns0, ns1, ns2, ns3 := sumF32x8ToF64(n0), sumF32x8ToF64(n1), sumF32x8ToF64(n2), sumF32x8ToF64(n3)
	for ; i < n; i++ {
		qv := float64(q[i])
		v0, v1, v2, v3 := float64(c0[i]), float64(c1[i]), float64(c2[i]), float64(c3[i])
		d0 += v0 * qv
		d1 += v1 * qv
		d2 += v2 * qv
		d3 += v3 * qv
		ns0 += v0 * v0
		ns1 += v1 * v1
		ns2 += v2 * v2
		ns3 += v3 * v3
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(d0) || !finiteF64(d1) || !finiteF64(d2) || !finiteF64(d3) ||
		!finiteF64(ns0) || !finiteF64(ns1) || !finiteF64(ns2) || !finiteF64(ns3) {
		return cosineDist4PreNormF32Scalar(q, c0, c1, c2, c3, qNormSq)
	}
	return finalizeCosine(d0, ns0, qNormSq),
		finalizeCosine(d1, ns1, qNormSq),
		finalizeCosine(d2, ns2, qNormSq),
		finalizeCosine(d3, ns3, qNormSq)
}

func innerProduct4F32AVX2(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	if n < 8 {
		return innerProduct4F32Scalar(q, c0, c1, c2, c3)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	a0 := archsimd.BroadcastFloat32x8(0)
	a1 := archsimd.BroadcastFloat32x8(0)
	a2 := archsimd.BroadcastFloat32x8(0)
	a3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		vq := archsimd.LoadFloat32x8Array((*[8]float32)(q[i : i+8]))
		a0 = archsimd.LoadFloat32x8Array((*[8]float32)(c0[i:i+8])).MulAdd(vq, a0)
		a1 = archsimd.LoadFloat32x8Array((*[8]float32)(c1[i:i+8])).MulAdd(vq, a1)
		a2 = archsimd.LoadFloat32x8Array((*[8]float32)(c2[i:i+8])).MulAdd(vq, a2)
		a3 = archsimd.LoadFloat32x8Array((*[8]float32)(c3[i:i+8])).MulAdd(vq, a3)
	}
	s0, s1, s2, s3 := sumF32x8ToF64(a0), sumF32x8ToF64(a1), sumF32x8ToF64(a2), sumF32x8ToF64(a3)
	for ; i < n; i++ {
		qv := float64(q[i])
		s0 += float64(c0[i]) * qv
		s1 += float64(c1[i]) * qv
		s2 += float64(c2[i]) * qv
		s3 += float64(c3[i]) * qv
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(s0) || !finiteF64(s1) || !finiteF64(s2) || !finiteF64(s3) {
		return innerProduct4F32Scalar(q, c0, c1, c2, c3)
	}
	return s0, s1, s2, s3
}

func l1Dist4F32AVX2(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	if n < 8 {
		return l1Dist4F32Scalar(q, c0, c1, c2, c3)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	a0 := archsimd.BroadcastFloat32x8(0)
	a1 := archsimd.BroadcastFloat32x8(0)
	a2 := archsimd.BroadcastFloat32x8(0)
	a3 := archsimd.BroadcastFloat32x8(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		vq := archsimd.LoadFloat32x8Array((*[8]float32)(q[i : i+8]))
		a0 = a0.Add(archsimd.LoadFloat32x8Array((*[8]float32)(c0[i : i+8])).Sub(vq).Abs())
		a1 = a1.Add(archsimd.LoadFloat32x8Array((*[8]float32)(c1[i : i+8])).Sub(vq).Abs())
		a2 = a2.Add(archsimd.LoadFloat32x8Array((*[8]float32)(c2[i : i+8])).Sub(vq).Abs())
		a3 = a3.Add(archsimd.LoadFloat32x8Array((*[8]float32)(c3[i : i+8])).Sub(vq).Abs())
	}
	s0, s1, s2, s3 := sumF32x8ToF64(a0), sumF32x8ToF64(a1), sumF32x8ToF64(a2), sumF32x8ToF64(a3)
	for ; i < n; i++ {
		qv := float64(q[i])
		s0 += math.Abs(float64(c0[i]) - qv)
		s1 += math.Abs(float64(c1[i]) - qv)
		s2 += math.Abs(float64(c2[i]) - qv)
		s3 += math.Abs(float64(c3[i]) - qv)
	}
	archsimd.ClearAVXUpperBits()
	if !finiteF64(s0) || !finiteF64(s1) || !finiteF64(s2) || !finiteF64(s3) {
		return l1Dist4F32Scalar(q, c0, c1, c2, c3)
	}
	return s0, s1, s2, s3
}

// --- Float64 AVX2+FMA kernels ------------------------------------------------

func l2DistSqF64AVX2(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return l2DistSqF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat64x4(0)
	acc1 := archsimd.BroadcastFloat64x4(0)
	acc2 := archsimd.BroadcastFloat64x4(0)
	acc3 := archsimd.BroadcastFloat64x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float64)(a[i : i+16])
		pb := (*[16]float64)(b[i : i+16])
		d0 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[0:4])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[0:4])))
		d1 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[4:8])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[4:8])))
		d2 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[8:12])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[8:12])))
		d3 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[12:16])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[12:16])))
		acc0 = d0.MulAdd(d0, acc0)
		acc1 = d1.MulAdd(d1, acc1)
		acc2 = d2.MulAdd(d2, acc2)
		acc3 = d3.MulAdd(d3, acc3)
	}
	for ; i+4 <= n; i += 4 {
		d := archsimd.LoadFloat64x4Array((*[4]float64)(a[i : i+4])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(b[i : i+4])))
		acc0 = d.MulAdd(d, acc0)
	}
	sum := sumF64x4(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		d := a[i] - b[i]
		sum += d * d
	}
	archsimd.ClearAVXUpperBits()
	return sum
}

func cosineDistF64AVX2(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return cosineDistF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	dot0 := archsimd.BroadcastFloat64x4(0)
	dot1 := archsimd.BroadcastFloat64x4(0)
	na0 := archsimd.BroadcastFloat64x4(0)
	na1 := archsimd.BroadcastFloat64x4(0)
	nb0 := archsimd.BroadcastFloat64x4(0)
	nb1 := archsimd.BroadcastFloat64x4(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pa := (*[8]float64)(a[i : i+8])
		pb := (*[8]float64)(b[i : i+8])
		va0 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[0:4]))
		vb0 := archsimd.LoadFloat64x4Array((*[4]float64)(pb[0:4]))
		va1 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[4:8]))
		vb1 := archsimd.LoadFloat64x4Array((*[4]float64)(pb[4:8]))
		dot0 = va0.MulAdd(vb0, dot0)
		dot1 = va1.MulAdd(vb1, dot1)
		na0 = va0.MulAdd(va0, na0)
		na1 = va1.MulAdd(va1, na1)
		nb0 = vb0.MulAdd(vb0, nb0)
		nb1 = vb1.MulAdd(vb1, nb1)
	}
	for ; i+4 <= n; i += 4 {
		va := archsimd.LoadFloat64x4Array((*[4]float64)(a[i : i+4]))
		vb := archsimd.LoadFloat64x4Array((*[4]float64)(b[i : i+4]))
		dot0 = va.MulAdd(vb, dot0)
		na0 = va.MulAdd(va, na0)
		nb0 = vb.MulAdd(vb, nb0)
	}
	dot := sumF64x4(dot0.Add(dot1))
	na := sumF64x4(na0.Add(na1))
	nb := sumF64x4(nb0.Add(nb1))
	for ; i < n; i++ {
		av, bv := a[i], b[i]
		dot += av * bv
		na += av * av
		nb += bv * bv
	}
	archsimd.ClearAVXUpperBits()
	return finalizeCosine(dot, na, nb)
}

func innerProductF64AVX2(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return innerProductF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat64x4(0)
	acc1 := archsimd.BroadcastFloat64x4(0)
	acc2 := archsimd.BroadcastFloat64x4(0)
	acc3 := archsimd.BroadcastFloat64x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float64)(a[i : i+16])
		pb := (*[16]float64)(b[i : i+16])
		acc0 = archsimd.LoadFloat64x4Array((*[4]float64)(pa[0:4])).MulAdd(archsimd.LoadFloat64x4Array((*[4]float64)(pb[0:4])), acc0)
		acc1 = archsimd.LoadFloat64x4Array((*[4]float64)(pa[4:8])).MulAdd(archsimd.LoadFloat64x4Array((*[4]float64)(pb[4:8])), acc1)
		acc2 = archsimd.LoadFloat64x4Array((*[4]float64)(pa[8:12])).MulAdd(archsimd.LoadFloat64x4Array((*[4]float64)(pb[8:12])), acc2)
		acc3 = archsimd.LoadFloat64x4Array((*[4]float64)(pa[12:16])).MulAdd(archsimd.LoadFloat64x4Array((*[4]float64)(pb[12:16])), acc3)
	}
	for ; i+4 <= n; i += 4 {
		acc0 = archsimd.LoadFloat64x4Array((*[4]float64)(a[i:i+4])).MulAdd(archsimd.LoadFloat64x4Array((*[4]float64)(b[i:i+4])), acc0)
	}
	sum := sumF64x4(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	archsimd.ClearAVXUpperBits()
	return sum
}

func l1DistF64AVX2(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return l1DistF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat64x4(0)
	acc1 := archsimd.BroadcastFloat64x4(0)
	acc2 := archsimd.BroadcastFloat64x4(0)
	acc3 := archsimd.BroadcastFloat64x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float64)(a[i : i+16])
		pb := (*[16]float64)(b[i : i+16])
		acc0 = acc0.Add(archsimd.LoadFloat64x4Array((*[4]float64)(pa[0:4])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[0:4]))).Abs())
		acc1 = acc1.Add(archsimd.LoadFloat64x4Array((*[4]float64)(pa[4:8])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[4:8]))).Abs())
		acc2 = acc2.Add(archsimd.LoadFloat64x4Array((*[4]float64)(pa[8:12])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[8:12]))).Abs())
		acc3 = acc3.Add(archsimd.LoadFloat64x4Array((*[4]float64)(pa[12:16])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(pb[12:16]))).Abs())
	}
	for ; i+4 <= n; i += 4 {
		acc0 = acc0.Add(archsimd.LoadFloat64x4Array((*[4]float64)(a[i : i+4])).Sub(archsimd.LoadFloat64x4Array((*[4]float64)(b[i : i+4]))).Abs())
	}
	sum := sumF64x4(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += math.Abs(a[i] - b[i])
	}
	archsimd.ClearAVXUpperBits()
	return sum
}

func normSqF64AVX2(a []float64) float64 {
	n := len(a)
	if n < 4 {
		return normSqF64Scalar(a)
	}
	a = a[:n]
	acc0 := archsimd.BroadcastFloat64x4(0)
	acc1 := archsimd.BroadcastFloat64x4(0)
	acc2 := archsimd.BroadcastFloat64x4(0)
	acc3 := archsimd.BroadcastFloat64x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float64)(a[i : i+16])
		v0 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[0:4]))
		v1 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[4:8]))
		v2 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[8:12]))
		v3 := archsimd.LoadFloat64x4Array((*[4]float64)(pa[12:16]))
		acc0 = v0.MulAdd(v0, acc0)
		acc1 = v1.MulAdd(v1, acc1)
		acc2 = v2.MulAdd(v2, acc2)
		acc3 = v3.MulAdd(v3, acc3)
	}
	for ; i+4 <= n; i += 4 {
		v := archsimd.LoadFloat64x4Array((*[4]float64)(a[i : i+4]))
		acc0 = v.MulAdd(v, acc0)
	}
	sum := sumF64x4(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		v := a[i]
		sum += v * v
	}
	archsimd.ClearAVXUpperBits()
	return sum
}
