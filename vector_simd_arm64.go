//go:build go1.27 && !go1.28 && goexperiment.simd && arm64

package ext

import (
	"math"
	"simd/archsimd"
)

func init() {
	l2DistSqF32Impl = l2DistSqF32NEON
	cosineDistF32Impl = cosineDistF32NEON
	cosineDistPreNormF32Impl = cosineDistPreNormF32NEON
	innerProductF32Impl = innerProductF32NEON
	l1DistF32Impl = l1DistF32NEON
	normSqF32Impl = normSqF32NEON

	l2DistSq4F32Impl = l2DistSq4F32NEON
	cosineDist4PreNormF32Impl = cosineDist4PreNormF32NEON
	innerProduct4F32Impl = innerProduct4F32NEON
	l1Dist4F32Impl = l1Dist4F32NEON

	l2DistSqF64Impl = l2DistSqF64NEON
	cosineDistF64Impl = cosineDistF64NEON
	innerProductF64Impl = innerProductF64NEON
	l1DistF64Impl = l1DistF64NEON
	normSqF64Impl = normSqF64NEON
}

func sumF32x4ToF64(v archsimd.Float32x4) float64 {
	return (float64(v.GetElem(0)) + float64(v.GetElem(1))) +
		(float64(v.GetElem(2)) + float64(v.GetElem(3)))
}

func sumF64x2(v archsimd.Float64x2) float64 {
	return v.GetElem(0) + v.GetElem(1)
}

func finiteF64(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func l2DistSqF32NEON(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return l2DistSqF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat32x4(0)
	acc1 := archsimd.BroadcastFloat32x4(0)
	acc2 := archsimd.BroadcastFloat32x4(0)
	acc3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float32)(a[i : i+16])
		pb := (*[16]float32)(b[i : i+16])
		d0 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[0:4])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[0:4])))
		d1 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[4:8])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[4:8])))
		d2 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[8:12])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[8:12])))
		d3 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[12:16])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[12:16])))
		acc0 = d0.MulAdd(d0, acc0)
		acc1 = d1.MulAdd(d1, acc1)
		acc2 = d2.MulAdd(d2, acc2)
		acc3 = d3.MulAdd(d3, acc3)
	}
	for ; i+4 <= n; i += 4 {
		d := archsimd.LoadFloat32x4Array((*[4]float32)(a[i : i+4])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(b[i : i+4])))
		acc0 = d.MulAdd(d, acc0)
	}
	sum := sumF32x4ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		d := float64(a[i]) - float64(b[i])
		sum += d * d
	}
	if !finiteF64(sum) {
		return l2DistSqF32Scalar(a, b)
	}
	return sum
}

func cosineDistF32NEON(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return cosineDistF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	dot0 := archsimd.BroadcastFloat32x4(0)
	dot1 := archsimd.BroadcastFloat32x4(0)
	dot2 := archsimd.BroadcastFloat32x4(0)
	dot3 := archsimd.BroadcastFloat32x4(0)
	na0 := archsimd.BroadcastFloat32x4(0)
	na1 := archsimd.BroadcastFloat32x4(0)
	na2 := archsimd.BroadcastFloat32x4(0)
	na3 := archsimd.BroadcastFloat32x4(0)
	nb0 := archsimd.BroadcastFloat32x4(0)
	nb1 := archsimd.BroadcastFloat32x4(0)
	nb2 := archsimd.BroadcastFloat32x4(0)
	nb3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float32)(a[i : i+16])
		pb := (*[16]float32)(b[i : i+16])
		va0 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[0:4]))
		vb0 := archsimd.LoadFloat32x4Array((*[4]float32)(pb[0:4]))
		va1 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[4:8]))
		vb1 := archsimd.LoadFloat32x4Array((*[4]float32)(pb[4:8]))
		va2 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[8:12]))
		vb2 := archsimd.LoadFloat32x4Array((*[4]float32)(pb[8:12]))
		va3 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[12:16]))
		vb3 := archsimd.LoadFloat32x4Array((*[4]float32)(pb[12:16]))
		dot0 = va0.MulAdd(vb0, dot0)
		dot1 = va1.MulAdd(vb1, dot1)
		dot2 = va2.MulAdd(vb2, dot2)
		dot3 = va3.MulAdd(vb3, dot3)
		na0 = va0.MulAdd(va0, na0)
		na1 = va1.MulAdd(va1, na1)
		na2 = va2.MulAdd(va2, na2)
		na3 = va3.MulAdd(va3, na3)
		nb0 = vb0.MulAdd(vb0, nb0)
		nb1 = vb1.MulAdd(vb1, nb1)
		nb2 = vb2.MulAdd(vb2, nb2)
		nb3 = vb3.MulAdd(vb3, nb3)
	}
	for ; i+4 <= n; i += 4 {
		va := archsimd.LoadFloat32x4Array((*[4]float32)(a[i : i+4]))
		vb := archsimd.LoadFloat32x4Array((*[4]float32)(b[i : i+4]))
		dot0 = va.MulAdd(vb, dot0)
		na0 = va.MulAdd(va, na0)
		nb0 = vb.MulAdd(vb, nb0)
	}
	dot := sumF32x4ToF64(dot0.Add(dot1).Add(dot2.Add(dot3)))
	na := sumF32x4ToF64(na0.Add(na1).Add(na2.Add(na3)))
	nb := sumF32x4ToF64(nb0.Add(nb1).Add(nb2.Add(nb3)))
	for ; i < n; i++ {
		av, bv := float64(a[i]), float64(b[i])
		dot += av * bv
		na += av * av
		nb += bv * bv
	}
	if !finiteF64(dot) || !finiteF64(na) || !finiteF64(nb) {
		return cosineDistF32Scalar(a, b)
	}
	return finalizeCosine(dot, na, nb)
}

func cosineDistPreNormF32NEON(cand, q []float32, qNormSq float64) float64 {
	if qNormSq == 0 {
		return math.NaN()
	}
	n := len(cand)
	if len(q) < n {
		n = len(q)
	}
	if n < 4 {
		return cosineDistPreNormF32Scalar(cand, q, qNormSq)
	}
	cand, q = cand[:n], q[:n]
	dot0 := archsimd.BroadcastFloat32x4(0)
	dot1 := archsimd.BroadcastFloat32x4(0)
	dot2 := archsimd.BroadcastFloat32x4(0)
	dot3 := archsimd.BroadcastFloat32x4(0)
	nc0 := archsimd.BroadcastFloat32x4(0)
	nc1 := archsimd.BroadcastFloat32x4(0)
	nc2 := archsimd.BroadcastFloat32x4(0)
	nc3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pc := (*[16]float32)(cand[i : i+16])
		pq := (*[16]float32)(q[i : i+16])
		vc0 := archsimd.LoadFloat32x4Array((*[4]float32)(pc[0:4]))
		vq0 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[0:4]))
		vc1 := archsimd.LoadFloat32x4Array((*[4]float32)(pc[4:8]))
		vq1 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[4:8]))
		vc2 := archsimd.LoadFloat32x4Array((*[4]float32)(pc[8:12]))
		vq2 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[8:12]))
		vc3 := archsimd.LoadFloat32x4Array((*[4]float32)(pc[12:16]))
		vq3 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[12:16]))
		dot0 = vc0.MulAdd(vq0, dot0)
		dot1 = vc1.MulAdd(vq1, dot1)
		dot2 = vc2.MulAdd(vq2, dot2)
		dot3 = vc3.MulAdd(vq3, dot3)
		nc0 = vc0.MulAdd(vc0, nc0)
		nc1 = vc1.MulAdd(vc1, nc1)
		nc2 = vc2.MulAdd(vc2, nc2)
		nc3 = vc3.MulAdd(vc3, nc3)
	}
	for ; i+4 <= n; i += 4 {
		vc := archsimd.LoadFloat32x4Array((*[4]float32)(cand[i : i+4]))
		vq := archsimd.LoadFloat32x4Array((*[4]float32)(q[i : i+4]))
		dot0 = vc.MulAdd(vq, dot0)
		nc0 = vc.MulAdd(vc, nc0)
	}
	dot := sumF32x4ToF64(dot0.Add(dot1).Add(dot2.Add(dot3)))
	nc := sumF32x4ToF64(nc0.Add(nc1).Add(nc2.Add(nc3)))
	for ; i < n; i++ {
		cv, qv := float64(cand[i]), float64(q[i])
		dot += cv * qv
		nc += cv * cv
	}
	if !finiteF64(dot) || !finiteF64(nc) {
		return cosineDistPreNormF32Scalar(cand, q, qNormSq)
	}
	return finalizeCosine(dot, nc, qNormSq)
}

func innerProductF32NEON(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return innerProductF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat32x4(0)
	acc1 := archsimd.BroadcastFloat32x4(0)
	acc2 := archsimd.BroadcastFloat32x4(0)
	acc3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float32)(a[i : i+16])
		pb := (*[16]float32)(b[i : i+16])
		acc0 = archsimd.LoadFloat32x4Array((*[4]float32)(pa[0:4])).MulAdd(archsimd.LoadFloat32x4Array((*[4]float32)(pb[0:4])), acc0)
		acc1 = archsimd.LoadFloat32x4Array((*[4]float32)(pa[4:8])).MulAdd(archsimd.LoadFloat32x4Array((*[4]float32)(pb[4:8])), acc1)
		acc2 = archsimd.LoadFloat32x4Array((*[4]float32)(pa[8:12])).MulAdd(archsimd.LoadFloat32x4Array((*[4]float32)(pb[8:12])), acc2)
		acc3 = archsimd.LoadFloat32x4Array((*[4]float32)(pa[12:16])).MulAdd(archsimd.LoadFloat32x4Array((*[4]float32)(pb[12:16])), acc3)
	}
	for ; i+4 <= n; i += 4 {
		acc0 = archsimd.LoadFloat32x4Array((*[4]float32)(a[i:i+4])).MulAdd(archsimd.LoadFloat32x4Array((*[4]float32)(b[i:i+4])), acc0)
	}
	sum := sumF32x4ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += float64(a[i]) * float64(b[i])
	}
	if !finiteF64(sum) {
		return innerProductF32Scalar(a, b)
	}
	return sum
}

func l1DistF32NEON(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 4 {
		return l1DistF32Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat32x4(0)
	acc1 := archsimd.BroadcastFloat32x4(0)
	acc2 := archsimd.BroadcastFloat32x4(0)
	acc3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float32)(a[i : i+16])
		pb := (*[16]float32)(b[i : i+16])
		acc0 = acc0.Add(archsimd.LoadFloat32x4Array((*[4]float32)(pa[0:4])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[0:4]))).Abs())
		acc1 = acc1.Add(archsimd.LoadFloat32x4Array((*[4]float32)(pa[4:8])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[4:8]))).Abs())
		acc2 = acc2.Add(archsimd.LoadFloat32x4Array((*[4]float32)(pa[8:12])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[8:12]))).Abs())
		acc3 = acc3.Add(archsimd.LoadFloat32x4Array((*[4]float32)(pa[12:16])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(pb[12:16]))).Abs())
	}
	for ; i+4 <= n; i += 4 {
		acc0 = acc0.Add(archsimd.LoadFloat32x4Array((*[4]float32)(a[i : i+4])).Sub(archsimd.LoadFloat32x4Array((*[4]float32)(b[i : i+4]))).Abs())
	}
	sum := sumF32x4ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += math.Abs(float64(a[i]) - float64(b[i]))
	}
	if !finiteF64(sum) {
		return l1DistF32Scalar(a, b)
	}
	return sum
}

func normSqF32NEON(a []float32) float64 {
	n := len(a)
	if n < 4 {
		return normSqF32Scalar(a)
	}
	a = a[:n]
	acc0 := archsimd.BroadcastFloat32x4(0)
	acc1 := archsimd.BroadcastFloat32x4(0)
	acc2 := archsimd.BroadcastFloat32x4(0)
	acc3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+16 <= n; i += 16 {
		pa := (*[16]float32)(a[i : i+16])
		v0 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[0:4]))
		v1 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[4:8]))
		v2 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[8:12]))
		v3 := archsimd.LoadFloat32x4Array((*[4]float32)(pa[12:16]))
		acc0 = v0.MulAdd(v0, acc0)
		acc1 = v1.MulAdd(v1, acc1)
		acc2 = v2.MulAdd(v2, acc2)
		acc3 = v3.MulAdd(v3, acc3)
	}
	for ; i+4 <= n; i += 4 {
		v := archsimd.LoadFloat32x4Array((*[4]float32)(a[i : i+4]))
		acc0 = v.MulAdd(v, acc0)
	}
	sum := sumF32x4ToF64(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		v := float64(a[i])
		sum += v * v
	}
	if !finiteF64(sum) {
		return normSqF32Scalar(a)
	}
	return sum
}

// --- 1-to-4 query-vs-candidates NEON batch kernels ---------------------------

func l2DistSq4F32NEON(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	if n < 4 {
		return l2DistSq4F32Scalar(q, c0, c1, c2, c3)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	a0 := archsimd.BroadcastFloat32x4(0)
	a1 := archsimd.BroadcastFloat32x4(0)
	a2 := archsimd.BroadcastFloat32x4(0)
	a3 := archsimd.BroadcastFloat32x4(0)
	b0 := archsimd.BroadcastFloat32x4(0)
	b1 := archsimd.BroadcastFloat32x4(0)
	b2 := archsimd.BroadcastFloat32x4(0)
	b3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pq := (*[8]float32)(q[i : i+8])
		p0 := (*[8]float32)(c0[i : i+8])
		p1 := (*[8]float32)(c1[i : i+8])
		p2 := (*[8]float32)(c2[i : i+8])
		p3 := (*[8]float32)(c3[i : i+8])

		vq0 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[0:4]))
		d0 := archsimd.LoadFloat32x4Array((*[4]float32)(p0[0:4])).Sub(vq0)
		d1 := archsimd.LoadFloat32x4Array((*[4]float32)(p1[0:4])).Sub(vq0)
		d2 := archsimd.LoadFloat32x4Array((*[4]float32)(p2[0:4])).Sub(vq0)
		d3 := archsimd.LoadFloat32x4Array((*[4]float32)(p3[0:4])).Sub(vq0)
		a0 = d0.MulAdd(d0, a0)
		a1 = d1.MulAdd(d1, a1)
		a2 = d2.MulAdd(d2, a2)
		a3 = d3.MulAdd(d3, a3)

		vq1 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[4:8]))
		e0 := archsimd.LoadFloat32x4Array((*[4]float32)(p0[4:8])).Sub(vq1)
		e1 := archsimd.LoadFloat32x4Array((*[4]float32)(p1[4:8])).Sub(vq1)
		e2 := archsimd.LoadFloat32x4Array((*[4]float32)(p2[4:8])).Sub(vq1)
		e3 := archsimd.LoadFloat32x4Array((*[4]float32)(p3[4:8])).Sub(vq1)
		b0 = e0.MulAdd(e0, b0)
		b1 = e1.MulAdd(e1, b1)
		b2 = e2.MulAdd(e2, b2)
		b3 = e3.MulAdd(e3, b3)
	}
	for ; i+4 <= n; i += 4 {
		vq := archsimd.LoadFloat32x4Array((*[4]float32)(q[i : i+4]))
		d0 := archsimd.LoadFloat32x4Array((*[4]float32)(c0[i : i+4])).Sub(vq)
		d1 := archsimd.LoadFloat32x4Array((*[4]float32)(c1[i : i+4])).Sub(vq)
		d2 := archsimd.LoadFloat32x4Array((*[4]float32)(c2[i : i+4])).Sub(vq)
		d3 := archsimd.LoadFloat32x4Array((*[4]float32)(c3[i : i+4])).Sub(vq)
		a0 = d0.MulAdd(d0, a0)
		a1 = d1.MulAdd(d1, a1)
		a2 = d2.MulAdd(d2, a2)
		a3 = d3.MulAdd(d3, a3)
	}
	s0 := sumF32x4ToF64(a0.Add(b0))
	s1 := sumF32x4ToF64(a1.Add(b1))
	s2 := sumF32x4ToF64(a2.Add(b2))
	s3 := sumF32x4ToF64(a3.Add(b3))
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
	if !finiteF64(s0) || !finiteF64(s1) || !finiteF64(s2) || !finiteF64(s3) {
		return l2DistSq4F32Scalar(q, c0, c1, c2, c3)
	}
	return s0, s1, s2, s3
}

func cosineDist4PreNormF32NEON(q, c0, c1, c2, c3 []float32, qNormSq float64) (float64, float64, float64, float64) {
	n := len(q)
	if n < 4 {
		return cosineDist4PreNormF32Scalar(q, c0, c1, c2, c3, qNormSq)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	dot0 := archsimd.BroadcastFloat32x4(0)
	dot1 := archsimd.BroadcastFloat32x4(0)
	dot2 := archsimd.BroadcastFloat32x4(0)
	dot3 := archsimd.BroadcastFloat32x4(0)
	n0 := archsimd.BroadcastFloat32x4(0)
	n1 := archsimd.BroadcastFloat32x4(0)
	n2 := archsimd.BroadcastFloat32x4(0)
	n3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pq := (*[8]float32)(q[i : i+8])
		p0 := (*[8]float32)(c0[i : i+8])
		p1 := (*[8]float32)(c1[i : i+8])
		p2 := (*[8]float32)(c2[i : i+8])
		p3 := (*[8]float32)(c3[i : i+8])

		vq0 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[0:4]))
		v0 := archsimd.LoadFloat32x4Array((*[4]float32)(p0[0:4]))
		v1 := archsimd.LoadFloat32x4Array((*[4]float32)(p1[0:4]))
		v2 := archsimd.LoadFloat32x4Array((*[4]float32)(p2[0:4]))
		v3 := archsimd.LoadFloat32x4Array((*[4]float32)(p3[0:4]))
		dot0 = v0.MulAdd(vq0, dot0)
		dot1 = v1.MulAdd(vq0, dot1)
		dot2 = v2.MulAdd(vq0, dot2)
		dot3 = v3.MulAdd(vq0, dot3)
		n0 = v0.MulAdd(v0, n0)
		n1 = v1.MulAdd(v1, n1)
		n2 = v2.MulAdd(v2, n2)
		n3 = v3.MulAdd(v3, n3)

		vq1 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[4:8]))
		w0 := archsimd.LoadFloat32x4Array((*[4]float32)(p0[4:8]))
		w1 := archsimd.LoadFloat32x4Array((*[4]float32)(p1[4:8]))
		w2 := archsimd.LoadFloat32x4Array((*[4]float32)(p2[4:8]))
		w3 := archsimd.LoadFloat32x4Array((*[4]float32)(p3[4:8]))
		dot0 = w0.MulAdd(vq1, dot0)
		dot1 = w1.MulAdd(vq1, dot1)
		dot2 = w2.MulAdd(vq1, dot2)
		dot3 = w3.MulAdd(vq1, dot3)
		n0 = w0.MulAdd(w0, n0)
		n1 = w1.MulAdd(w1, n1)
		n2 = w2.MulAdd(w2, n2)
		n3 = w3.MulAdd(w3, n3)
	}
	for ; i+4 <= n; i += 4 {
		vq := archsimd.LoadFloat32x4Array((*[4]float32)(q[i : i+4]))
		v0 := archsimd.LoadFloat32x4Array((*[4]float32)(c0[i : i+4]))
		v1 := archsimd.LoadFloat32x4Array((*[4]float32)(c1[i : i+4]))
		v2 := archsimd.LoadFloat32x4Array((*[4]float32)(c2[i : i+4]))
		v3 := archsimd.LoadFloat32x4Array((*[4]float32)(c3[i : i+4]))
		dot0 = v0.MulAdd(vq, dot0)
		dot1 = v1.MulAdd(vq, dot1)
		dot2 = v2.MulAdd(vq, dot2)
		dot3 = v3.MulAdd(vq, dot3)
		n0 = v0.MulAdd(v0, n0)
		n1 = v1.MulAdd(v1, n1)
		n2 = v2.MulAdd(v2, n2)
		n3 = v3.MulAdd(v3, n3)
	}
	d0, d1, d2, d3 := sumF32x4ToF64(dot0), sumF32x4ToF64(dot1), sumF32x4ToF64(dot2), sumF32x4ToF64(dot3)
	ns0, ns1, ns2, ns3 := sumF32x4ToF64(n0), sumF32x4ToF64(n1), sumF32x4ToF64(n2), sumF32x4ToF64(n3)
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
	if !finiteF64(d0) || !finiteF64(d1) || !finiteF64(d2) || !finiteF64(d3) ||
		!finiteF64(ns0) || !finiteF64(ns1) || !finiteF64(ns2) || !finiteF64(ns3) {
		return cosineDist4PreNormF32Scalar(q, c0, c1, c2, c3, qNormSq)
	}
	return finalizeCosine(d0, ns0, qNormSq),
		finalizeCosine(d1, ns1, qNormSq),
		finalizeCosine(d2, ns2, qNormSq),
		finalizeCosine(d3, ns3, qNormSq)
}

func innerProduct4F32NEON(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	if n < 4 {
		return innerProduct4F32Scalar(q, c0, c1, c2, c3)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	a0 := archsimd.BroadcastFloat32x4(0)
	a1 := archsimd.BroadcastFloat32x4(0)
	a2 := archsimd.BroadcastFloat32x4(0)
	a3 := archsimd.BroadcastFloat32x4(0)
	b0 := archsimd.BroadcastFloat32x4(0)
	b1 := archsimd.BroadcastFloat32x4(0)
	b2 := archsimd.BroadcastFloat32x4(0)
	b3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pq := (*[8]float32)(q[i : i+8])
		p0 := (*[8]float32)(c0[i : i+8])
		p1 := (*[8]float32)(c1[i : i+8])
		p2 := (*[8]float32)(c2[i : i+8])
		p3 := (*[8]float32)(c3[i : i+8])

		vq0 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[0:4]))
		a0 = archsimd.LoadFloat32x4Array((*[4]float32)(p0[0:4])).MulAdd(vq0, a0)
		a1 = archsimd.LoadFloat32x4Array((*[4]float32)(p1[0:4])).MulAdd(vq0, a1)
		a2 = archsimd.LoadFloat32x4Array((*[4]float32)(p2[0:4])).MulAdd(vq0, a2)
		a3 = archsimd.LoadFloat32x4Array((*[4]float32)(p3[0:4])).MulAdd(vq0, a3)

		vq1 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[4:8]))
		b0 = archsimd.LoadFloat32x4Array((*[4]float32)(p0[4:8])).MulAdd(vq1, b0)
		b1 = archsimd.LoadFloat32x4Array((*[4]float32)(p1[4:8])).MulAdd(vq1, b1)
		b2 = archsimd.LoadFloat32x4Array((*[4]float32)(p2[4:8])).MulAdd(vq1, b2)
		b3 = archsimd.LoadFloat32x4Array((*[4]float32)(p3[4:8])).MulAdd(vq1, b3)
	}
	for ; i+4 <= n; i += 4 {
		vq := archsimd.LoadFloat32x4Array((*[4]float32)(q[i : i+4]))
		a0 = archsimd.LoadFloat32x4Array((*[4]float32)(c0[i:i+4])).MulAdd(vq, a0)
		a1 = archsimd.LoadFloat32x4Array((*[4]float32)(c1[i:i+4])).MulAdd(vq, a1)
		a2 = archsimd.LoadFloat32x4Array((*[4]float32)(c2[i:i+4])).MulAdd(vq, a2)
		a3 = archsimd.LoadFloat32x4Array((*[4]float32)(c3[i:i+4])).MulAdd(vq, a3)
	}
	s0 := sumF32x4ToF64(a0.Add(b0))
	s1 := sumF32x4ToF64(a1.Add(b1))
	s2 := sumF32x4ToF64(a2.Add(b2))
	s3 := sumF32x4ToF64(a3.Add(b3))
	for ; i < n; i++ {
		qv := float64(q[i])
		s0 += float64(c0[i]) * qv
		s1 += float64(c1[i]) * qv
		s2 += float64(c2[i]) * qv
		s3 += float64(c3[i]) * qv
	}
	if !finiteF64(s0) || !finiteF64(s1) || !finiteF64(s2) || !finiteF64(s3) {
		return innerProduct4F32Scalar(q, c0, c1, c2, c3)
	}
	return s0, s1, s2, s3
}

func l1Dist4F32NEON(q, c0, c1, c2, c3 []float32) (float64, float64, float64, float64) {
	n := len(q)
	if n < 4 {
		return l1Dist4F32Scalar(q, c0, c1, c2, c3)
	}
	q, c0, c1, c2, c3 = q[:n], c0[:n], c1[:n], c2[:n], c3[:n]
	a0 := archsimd.BroadcastFloat32x4(0)
	a1 := archsimd.BroadcastFloat32x4(0)
	a2 := archsimd.BroadcastFloat32x4(0)
	a3 := archsimd.BroadcastFloat32x4(0)
	b0 := archsimd.BroadcastFloat32x4(0)
	b1 := archsimd.BroadcastFloat32x4(0)
	b2 := archsimd.BroadcastFloat32x4(0)
	b3 := archsimd.BroadcastFloat32x4(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pq := (*[8]float32)(q[i : i+8])
		p0 := (*[8]float32)(c0[i : i+8])
		p1 := (*[8]float32)(c1[i : i+8])
		p2 := (*[8]float32)(c2[i : i+8])
		p3 := (*[8]float32)(c3[i : i+8])

		vq0 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[0:4]))
		a0 = a0.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p0[0:4])).Sub(vq0).Abs())
		a1 = a1.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p1[0:4])).Sub(vq0).Abs())
		a2 = a2.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p2[0:4])).Sub(vq0).Abs())
		a3 = a3.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p3[0:4])).Sub(vq0).Abs())

		vq1 := archsimd.LoadFloat32x4Array((*[4]float32)(pq[4:8]))
		b0 = b0.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p0[4:8])).Sub(vq1).Abs())
		b1 = b1.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p1[4:8])).Sub(vq1).Abs())
		b2 = b2.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p2[4:8])).Sub(vq1).Abs())
		b3 = b3.Add(archsimd.LoadFloat32x4Array((*[4]float32)(p3[4:8])).Sub(vq1).Abs())
	}
	for ; i+4 <= n; i += 4 {
		vq := archsimd.LoadFloat32x4Array((*[4]float32)(q[i : i+4]))
		a0 = a0.Add(archsimd.LoadFloat32x4Array((*[4]float32)(c0[i : i+4])).Sub(vq).Abs())
		a1 = a1.Add(archsimd.LoadFloat32x4Array((*[4]float32)(c1[i : i+4])).Sub(vq).Abs())
		a2 = a2.Add(archsimd.LoadFloat32x4Array((*[4]float32)(c2[i : i+4])).Sub(vq).Abs())
		a3 = a3.Add(archsimd.LoadFloat32x4Array((*[4]float32)(c3[i : i+4])).Sub(vq).Abs())
	}
	s0 := sumF32x4ToF64(a0.Add(b0))
	s1 := sumF32x4ToF64(a1.Add(b1))
	s2 := sumF32x4ToF64(a2.Add(b2))
	s3 := sumF32x4ToF64(a3.Add(b3))
	for ; i < n; i++ {
		qv := float64(q[i])
		s0 += math.Abs(float64(c0[i]) - qv)
		s1 += math.Abs(float64(c1[i]) - qv)
		s2 += math.Abs(float64(c2[i]) - qv)
		s3 += math.Abs(float64(c3[i]) - qv)
	}
	if !finiteF64(s0) || !finiteF64(s1) || !finiteF64(s2) || !finiteF64(s3) {
		return l1Dist4F32Scalar(q, c0, c1, c2, c3)
	}
	return s0, s1, s2, s3
}

// --- Float64 NEON kernels ----------------------------------------------------

func l2DistSqF64NEON(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 2 {
		return l2DistSqF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat64x2(0)
	acc1 := archsimd.BroadcastFloat64x2(0)
	acc2 := archsimd.BroadcastFloat64x2(0)
	acc3 := archsimd.BroadcastFloat64x2(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pa := (*[8]float64)(a[i : i+8])
		pb := (*[8]float64)(b[i : i+8])
		d0 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[0:2])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[0:2])))
		d1 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[2:4])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[2:4])))
		d2 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[4:6])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[4:6])))
		d3 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[6:8])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[6:8])))
		acc0 = d0.MulAdd(d0, acc0)
		acc1 = d1.MulAdd(d1, acc1)
		acc2 = d2.MulAdd(d2, acc2)
		acc3 = d3.MulAdd(d3, acc3)
	}
	for ; i+2 <= n; i += 2 {
		d := archsimd.LoadFloat64x2Array((*[2]float64)(a[i : i+2])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(b[i : i+2])))
		acc0 = d.MulAdd(d, acc0)
	}
	sum := sumF64x2(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		d := a[i] - b[i]
		sum += d * d
	}
	return sum
}

func cosineDistF64NEON(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 2 {
		return cosineDistF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	dot0 := archsimd.BroadcastFloat64x2(0)
	dot1 := archsimd.BroadcastFloat64x2(0)
	na0 := archsimd.BroadcastFloat64x2(0)
	na1 := archsimd.BroadcastFloat64x2(0)
	nb0 := archsimd.BroadcastFloat64x2(0)
	nb1 := archsimd.BroadcastFloat64x2(0)
	i := 0
	for ; i+4 <= n; i += 4 {
		pa := (*[4]float64)(a[i : i+4])
		pb := (*[4]float64)(b[i : i+4])
		va0 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[0:2]))
		vb0 := archsimd.LoadFloat64x2Array((*[2]float64)(pb[0:2]))
		va1 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[2:4]))
		vb1 := archsimd.LoadFloat64x2Array((*[2]float64)(pb[2:4]))
		dot0 = va0.MulAdd(vb0, dot0)
		dot1 = va1.MulAdd(vb1, dot1)
		na0 = va0.MulAdd(va0, na0)
		na1 = va1.MulAdd(va1, na1)
		nb0 = vb0.MulAdd(vb0, nb0)
		nb1 = vb1.MulAdd(vb1, nb1)
	}
	for ; i+2 <= n; i += 2 {
		va := archsimd.LoadFloat64x2Array((*[2]float64)(a[i : i+2]))
		vb := archsimd.LoadFloat64x2Array((*[2]float64)(b[i : i+2]))
		dot0 = va.MulAdd(vb, dot0)
		na0 = va.MulAdd(va, na0)
		nb0 = vb.MulAdd(vb, nb0)
	}
	dot := sumF64x2(dot0.Add(dot1))
	na := sumF64x2(na0.Add(na1))
	nb := sumF64x2(nb0.Add(nb1))
	for ; i < n; i++ {
		av, bv := a[i], b[i]
		dot += av * bv
		na += av * av
		nb += bv * bv
	}
	return finalizeCosine(dot, na, nb)
}

func innerProductF64NEON(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 2 {
		return innerProductF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat64x2(0)
	acc1 := archsimd.BroadcastFloat64x2(0)
	acc2 := archsimd.BroadcastFloat64x2(0)
	acc3 := archsimd.BroadcastFloat64x2(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pa := (*[8]float64)(a[i : i+8])
		pb := (*[8]float64)(b[i : i+8])
		acc0 = archsimd.LoadFloat64x2Array((*[2]float64)(pa[0:2])).MulAdd(archsimd.LoadFloat64x2Array((*[2]float64)(pb[0:2])), acc0)
		acc1 = archsimd.LoadFloat64x2Array((*[2]float64)(pa[2:4])).MulAdd(archsimd.LoadFloat64x2Array((*[2]float64)(pb[2:4])), acc1)
		acc2 = archsimd.LoadFloat64x2Array((*[2]float64)(pa[4:6])).MulAdd(archsimd.LoadFloat64x2Array((*[2]float64)(pb[4:6])), acc2)
		acc3 = archsimd.LoadFloat64x2Array((*[2]float64)(pa[6:8])).MulAdd(archsimd.LoadFloat64x2Array((*[2]float64)(pb[6:8])), acc3)
	}
	for ; i+2 <= n; i += 2 {
		acc0 = archsimd.LoadFloat64x2Array((*[2]float64)(a[i:i+2])).MulAdd(archsimd.LoadFloat64x2Array((*[2]float64)(b[i:i+2])), acc0)
	}
	sum := sumF64x2(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}

func l1DistF64NEON(a, b []float64) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	if n < 2 {
		return l1DistF64Scalar(a, b)
	}
	a, b = a[:n], b[:n]
	acc0 := archsimd.BroadcastFloat64x2(0)
	acc1 := archsimd.BroadcastFloat64x2(0)
	acc2 := archsimd.BroadcastFloat64x2(0)
	acc3 := archsimd.BroadcastFloat64x2(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pa := (*[8]float64)(a[i : i+8])
		pb := (*[8]float64)(b[i : i+8])
		acc0 = acc0.Add(archsimd.LoadFloat64x2Array((*[2]float64)(pa[0:2])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[0:2]))).Abs())
		acc1 = acc1.Add(archsimd.LoadFloat64x2Array((*[2]float64)(pa[2:4])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[2:4]))).Abs())
		acc2 = acc2.Add(archsimd.LoadFloat64x2Array((*[2]float64)(pa[4:6])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[4:6]))).Abs())
		acc3 = acc3.Add(archsimd.LoadFloat64x2Array((*[2]float64)(pa[6:8])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(pb[6:8]))).Abs())
	}
	for ; i+2 <= n; i += 2 {
		acc0 = acc0.Add(archsimd.LoadFloat64x2Array((*[2]float64)(a[i : i+2])).Sub(archsimd.LoadFloat64x2Array((*[2]float64)(b[i : i+2]))).Abs())
	}
	sum := sumF64x2(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += math.Abs(a[i] - b[i])
	}
	return sum
}

func normSqF64NEON(a []float64) float64 {
	n := len(a)
	if n < 2 {
		return normSqF64Scalar(a)
	}
	a = a[:n]
	acc0 := archsimd.BroadcastFloat64x2(0)
	acc1 := archsimd.BroadcastFloat64x2(0)
	acc2 := archsimd.BroadcastFloat64x2(0)
	acc3 := archsimd.BroadcastFloat64x2(0)
	i := 0
	for ; i+8 <= n; i += 8 {
		pa := (*[8]float64)(a[i : i+8])
		v0 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[0:2]))
		v1 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[2:4]))
		v2 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[4:6]))
		v3 := archsimd.LoadFloat64x2Array((*[2]float64)(pa[6:8]))
		acc0 = v0.MulAdd(v0, acc0)
		acc1 = v1.MulAdd(v1, acc1)
		acc2 = v2.MulAdd(v2, acc2)
		acc3 = v3.MulAdd(v3, acc3)
	}
	for ; i+2 <= n; i += 2 {
		v := archsimd.LoadFloat64x2Array((*[2]float64)(a[i : i+2]))
		acc0 = v.MulAdd(v, acc0)
	}
	sum := sumF64x2(acc0.Add(acc1).Add(acc2.Add(acc3)))
	for ; i < n; i++ {
		sum += a[i] * a[i]
	}
	return sum
}
