package ext

import (
	"math"
	"testing"
)

func TestVectorMixedInputsKeepCallerStorage(t *testing.T) {
	inner := evalVectorBinary(vecOpInner)
	values := [2]float64{2, 3}
	direct := Vector64Arg(values[:])
	text := TextArg([]byte("[4, 5]"))
	packed := Arg{Kind: KindVector64, Bytes: AppendFloat64(AppendFloat64(nil, 6), 7)}
	var buf [8]byte
	for _, args := range [][]Arg{{direct, text}, {text, direct}} {
		out, _, _, err := inner(buf[:0], args)
		if err != nil || DecodeFloat64(out) != 23 {
			t.Fatalf("mixed inner product = %v, %v", DecodeFloat64(out), err)
		}
		// Decoding both arguments writes to each of the pooled buffers.
		out, _, _, err = inner(buf[:0], []Arg{packed, packed})
		if err != nil || DecodeFloat64(out) != 85 {
			t.Fatalf("packed inner product = %v, %v", DecodeFloat64(out), err)
		}
		if values != [2]float64{2, 3} {
			t.Fatalf("decoding packed vectors modified caller input to %v", values)
		}
	}
}

func TestParseVectorTextF32Validation(t *testing.T) {
	for _, bad := range []string{
		"",
		"[]",
		"[   ]",
		"[NaN,1]",
		"[Infinity,1]",
		"[-Infinity,1]",
		"[1e50,1]",
		"[-1e50,1]",
		"[1,]",
		"[,1]",
		"1,2",
	} {
		if _, err := ParseVectorTextF32(nil, []byte(bad)); err == nil {
			t.Errorf("ParseVectorTextF32(%q) should error", bad)
		}
	}
	v, err := ParseVectorTextF32(nil, []byte(" [ 1.5, -2.25 , 3e2 ] "))
	if err != nil || len(v) != 3 || v[0] != 1.5 || v[1] != -2.25 || v[2] != 300 {
		t.Fatalf("ParseVectorTextF32 valid = %v, %v", v, err)
	}
}

func TestVectorSIMDParityAndEdgeCases(t *testing.T) {
	approx := func(a, b, tol float64) bool {
		if math.IsNaN(a) && math.IsNaN(b) {
			return true
		}
		if math.IsInf(a, 0) || math.IsInf(b, 0) {
			return a == b
		}
		scale := math.Max(1.0, math.Max(math.Abs(a), math.Abs(b)))
		return math.Abs(a-b) <= tol*scale
	}

	dims := []int{1, 3, 4, 7, 8, 15, 16, 31, 32, 33, 128, 384, 1536}
	for _, dim := range dims {
		cands := makeBenchVecF32(int64(dim)+1, 7, dim)
		q := makeBenchVecF32(int64(dim)+100, 1, dim)
		qNormSq := normSqF32Scalar(q)

		// Pairwise parity
		if g, w := L2DistanceF32(cands[:dim], q), math.Sqrt(l2DistSqF32Scalar(cands[:dim], q)); !approx(g, w, 1e-5) {
			t.Errorf("dim=%d L2 got=%v want=%v", dim, g, w)
		}
		if g, w := CosineDistanceF32(cands[:dim], q), cosineDistF32Scalar(cands[:dim], q); !approx(g, w, 1e-5) {
			t.Errorf("dim=%d Cosine got=%v want=%v", dim, g, w)
		}
		if g, w := CosineDistancePreNormF32(cands[:dim], q, qNormSq), cosineDistPreNormF32Scalar(cands[:dim], q, qNormSq); !approx(g, w, 1e-5) {
			t.Errorf("dim=%d CosinePreNorm got=%v want=%v", dim, g, w)
		}
		if g, w := InnerProductF32(cands[:dim], q), innerProductF32Scalar(cands[:dim], q); !approx(g, w, 1e-5) {
			t.Errorf("dim=%d IP got=%v want=%v", dim, g, w)
		}
		if g, w := L1DistanceF32(cands[:dim], q), l1DistF32Scalar(cands[:dim], q); !approx(g, w, 1e-5) {
			t.Errorf("dim=%d L1 got=%v want=%v", dim, g, w)
		}
		if g, w := VectorNormF32(q), math.Sqrt(normSqF32Scalar(q)); !approx(g, w, 1e-5) {
			t.Errorf("dim=%d Norm got=%v want=%v", dim, g, w)
		}

		// Broadcast 1-to-4 batch parity (7 rows = 1 full block of 4 + 3 tail rows)
		dst := make([]float64, 7)
		BatchL2DistanceBroadcastF32(dst, cands, q, dim)
		for r := range 7 {
			w := math.Sqrt(l2DistSqF32Scalar(cands[r*dim:(r+1)*dim], q))
			if !approx(dst[r], w, 1e-5) {
				t.Errorf("dim=%d BatchL2 row=%d got=%v want=%v", dim, r, dst[r], w)
			}
		}
		BatchCosineDistanceBroadcastF32(dst, cands, q, dim)
		for r := range 7 {
			w := cosineDistF32Scalar(cands[r*dim:(r+1)*dim], q)
			if !approx(dst[r], w, 1e-5) {
				t.Errorf("dim=%d BatchCosine row=%d got=%v want=%v", dim, r, dst[r], w)
			}
		}
		BatchInnerProductBroadcastF32(dst, cands, q, dim)
		for r := range 7 {
			w := innerProductF32Scalar(cands[r*dim:(r+1)*dim], q)
			if !approx(dst[r], w, 1e-5) {
				t.Errorf("dim=%d BatchIP row=%d got=%v want=%v", dim, r, dst[r], w)
			}
		}
		BatchL1DistanceBroadcastF32(dst, cands, q, dim)
		for r := range 7 {
			w := l1DistF32Scalar(cands[r*dim:(r+1)*dim], q)
			if !approx(dst[r], w, 1e-5) {
				t.Errorf("dim=%d BatchL1 row=%d got=%v want=%v", dim, r, dst[r], w)
			}
		}
	}

	// Extreme magnitude fallback parity (float32 accumulation would overflow to Inf)
	big := make([]float32, 32)
	for i := range big {
		big[i] = 1e20
	}
	if got, want := CosineDistanceF32(big, big), cosineDistF32Scalar(big, big); !approx(got, want, 1e-6) {
		t.Errorf("extreme Cosine got=%v want=%v", got, want)
	}
	if got, want := VectorNormF32(big), math.Sqrt(normSqF32Scalar(big)); !approx(got, want, 1e-6) {
		t.Errorf("extreme Norm got=%v want=%v", got, want)
	}
	if got, want := L2DistanceF32(big, make([]float32, 32)), math.Sqrt(l2DistSqF32Scalar(big, make([]float32, 32))); !approx(got, want, 1e-6) {
		t.Errorf("extreme L2 got=%v want=%v", got, want)
	}
	bigDst := make([]float64, 4)
	bigCands := make([]float32, 4*32)
	for r := range 4 {
		copy(bigCands[r*32:], big)
	}
	BatchCosineDistanceBroadcastF32(bigDst, bigCands, big, 32)
	for r := range 4 {
		if !approx(bigDst[r], 0, 1e-6) {
			t.Errorf("extreme BatchCosine row=%d got=%v want=0", r, bigDst[r])
		}
	}

	// Zero-vector cosine -> NaN
	zero := make([]float32, 16)
	one := make([]float32, 16)
	one[0] = 1
	if !math.IsNaN(CosineDistanceF32(zero, one)) {
		t.Errorf("zero cosine should be NaN")
	}
	zdst := make([]float64, 4)
	BatchCosineDistanceBroadcastF32(zdst, bigCands[:4*16], zero, 16)
	for r := range 4 {
		if !math.IsNaN(zdst[r]) {
			t.Errorf("zero query BatchCosine row=%d should be NaN, got %v", r, zdst[r])
		}
	}
}

func TestVectorPGFunctions(t *testing.T) {
	m := NewManager()
	if err := m.CreateExtension("vector", CreateOptions{}); err != nil {
		t.Fatalf("create vector ext: %v", err)
	}
	var buf [256]byte
	for _, tc := range []struct {
		fn   string
		args []Arg
		want string
	}{
		{"l2_normalize", []Arg{TextArg([]byte("[3,4]"))}, "[0.6,0.8]"},
		{"l2_normalize", []Arg{TextArg([]byte("[0,0,0]"))}, "[0,0,0]"},
		{"subvector", []Arg{TextArg([]byte("[1,2,3,4,5]")), Int64Arg(2), Int64Arg(3)}, "[2,3,4]"},
		{"subvector", []Arg{TextArg([]byte("[1,2,3]")), Int64Arg(2), Int64Arg(10)}, "[2,3]"},
		{"subvector", []Arg{TextArg([]byte("[1,2,3]")), Int64Arg(0), Int64Arg(2)}, "[1]"},
		{"binary_quantize", []Arg{TextArg([]byte("[1,-1,0,2.5]"))}, "1001"},
		{"binary_quantize", []Arg{TextArg([]byte("[0,-0.0,0.001,-0.001]"))}, "0010"},
		{"vector_add", []Arg{TextArg([]byte("[1,2,3]")), TextArg([]byte("[4,5,6]"))}, "[5,7,9]"},
		{"vector_sub", []Arg{TextArg([]byte("[4,5,6]")), TextArg([]byte("[1,2,3]"))}, "[3,3,3]"},
		{"vector_mul", []Arg{TextArg([]byte("[1,2,3]")), TextArg([]byte("[4,5,6]"))}, "[4,10,18]"},
		{"vector_concat", []Arg{TextArg([]byte("[1,2]")), TextArg([]byte("[3,4]"))}, "[1,2,3,4]"},
		{"vector_concat", []Arg{TextArg([]byte("[1,2]")), TextArg([]byte("[3]"))}, "[1,2,3]"},
	} {
		out, kind, null, err := m.EvalScalar(tc.fn, buf[:0], tc.args)
		if err != nil || null || kind != KindText || string(out) != tc.want {
			t.Errorf("%s = %q (kind=%v null=%v err=%v), want %q", tc.fn, string(out), kind, null, err, tc.want)
		}
	}

	// subvector negative end errors
	if _, _, _, err := m.EvalScalar("subvector", buf[:0], []Arg{TextArg([]byte("[1,2,3]")), Int64Arg(-1), Int64Arg(2)}); err == nil {
		t.Errorf("subvector out-of-range should error")
	}

	// vector_cmp numeric ordering
	out, _, _, err := m.EvalScalar("vector_cmp", buf[:0], []Arg{TextArg([]byte("[1,2]")), TextArg([]byte("[1,10]"))})
	if err != nil || DecodeInt64(out) != -1 {
		t.Errorf("vector_cmp([1,2],[1,10]) = %v, %v, want -1", DecodeInt64(out), err)
	}

	// hamming & jaccard
	out, _, _, err = m.EvalScalar("hamming_distance", buf[:0], []Arg{TextArg([]byte("1010")), TextArg([]byte("1100"))})
	if err != nil || DecodeFloat64(out) != 2 {
		t.Errorf("hamming_distance = %v, %v, want 2", DecodeFloat64(out), err)
	}
	out, _, _, err = m.EvalScalar("jaccard_distance", buf[:0], []Arg{TextArg([]byte("1010")), TextArg([]byte("1100"))})
	if err != nil || math.Abs(DecodeFloat64(out)-2.0/3.0) > 1e-12 {
		t.Errorf("jaccard_distance = %v, %v, want 0.666666...", DecodeFloat64(out), err)
	}
	out, _, _, err = m.EvalScalar("jaccard_distance", buf[:0], []Arg{TextArg([]byte("0000")), TextArg([]byte("0000"))})
	if err != nil || DecodeFloat64(out) != 1 {
		t.Errorf("jaccard_distance(0000,0000) = %v, %v, want 1", DecodeFloat64(out), err)
	}
	if _, _, _, err := m.EvalScalar("hamming_distance", buf[:0], []Arg{TextArg([]byte("10")), TextArg([]byte("101"))}); err == nil {
		t.Errorf("hamming_distance length mismatch should error")
	}
	if _, _, _, err := m.EvalScalar("jaccard_distance", buf[:0], []Arg{TextArg([]byte("10")), TextArg([]byte("101"))}); err == nil {
		t.Errorf("jaccard_distance length mismatch should error")
	}

	// l2_squared and negative inner product
	out, _, _, err = m.EvalScalar("vector_l2_squared_distance", buf[:0], []Arg{TextArg([]byte("[1,2,3]")), TextArg([]byte("[4,5,6]"))})
	if err != nil || DecodeFloat64(out) != 27 {
		t.Errorf("vector_l2_squared_distance = %v, %v, want 27", DecodeFloat64(out), err)
	}
	out, _, _, err = m.EvalScalar("vector_negative_inner_product", buf[:0], []Arg{TextArg([]byte("[1,2,3]")), TextArg([]byte("[4,5,6]"))})
	if err != nil || DecodeFloat64(out) != -32 {
		t.Errorf("vector_negative_inner_product = %v, %v, want -32", DecodeFloat64(out), err)
	}
}

func TestVectorZeroAllocs(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("skipping AllocsPerRun under -race")
	}
	m := NewManager()
	if err := m.CreateExtension("vector", CreateOptions{}); err != nil {
		t.Fatalf("create vector ext: %v", err)
	}
	var dst [256]byte
	a := []Arg{TextArg([]byte("[1,2,3,4]"))}
	ab := []Arg{TextArg([]byte("[1,2,3,4]")), TextArg([]byte("[5,6,7,8]"))}
	bits := []Arg{TextArg([]byte("10101100")), TextArg([]byte("11001010"))}
	sub := []Arg{TextArg([]byte("[1,2,3,4,5]")), Int64Arg(2), Int64Arg(3)}

	check := func(name string, fn func()) {
		t.Helper()
		fn() // warm
		if allocs := testing.AllocsPerRun(100, fn); allocs != 0 {
			t.Errorf("%s allocated %.2f allocs/op, want 0", name, allocs)
		}
	}
	check("l2_normalize", func() { _, _, _, _ = m.EvalScalar("l2_normalize", dst[:0], a) })
	check("subvector", func() { _, _, _, _ = m.EvalScalar("subvector", dst[:0], sub) })
	check("binary_quantize", func() { _, _, _, _ = m.EvalScalar("binary_quantize", dst[:0], a) })
	check("vector_add", func() { _, _, _, _ = m.EvalScalar("vector_add", dst[:0], ab) })
	check("vector_concat", func() { _, _, _, _ = m.EvalScalar("vector_concat", dst[:0], ab) })
	check("vector_cmp", func() { _, _, _, _ = m.EvalScalar("vector_cmp", dst[:0], ab) })
	check("hamming_distance", func() { _, _, _, _ = m.EvalScalar("hamming_distance", dst[:0], bits) })
	check("jaccard_distance", func() { _, _, _, _ = m.EvalScalar("jaccard_distance", dst[:0], bits) })

	cands := makeBenchVecF32(1, 64, 384)
	q := makeBenchVecF32(2, 1, 384)
	out := make([]float64, 64)
	check("BatchL2_384d", func() { BatchL2DistanceBroadcastF32(out, cands, q, 384) })
	check("BatchCosine_384d", func() { BatchCosineDistanceBroadcastF32(out, cands, q, 384) })
	check("BatchIP_384d", func() { BatchInnerProductBroadcastF32(out, cands, q, 384) })
	check("BatchL1_384d", func() { BatchL1DistanceBroadcastF32(out, cands, q, 384) })
}

func TestRRFScore(t *testing.T) {
	var buf [8]byte
	for _, tc := range []struct {
		args []Arg
		want float64
	}{
		{[]Arg{Int64Arg(2)}, 1.0 / 62},
		{[]Arg{TextArg([]byte("2.5")), BytesArg([]byte("1.5"))}, 0.25},
		{[]Arg{Float64Arg(2), Int64Arg(0)}, 0.5},
		{[]Arg{Int64Arg(-1)}, 0},
		{[]Arg{Int64Arg(0), Int64Arg(0)}, 0},
	} {
		out, kind, null, err := evalRRFScore(buf[:0], tc.args)
		if err != nil || null || kind != KindFloat64 || len(out) != 8 || DecodeFloat64(out) != tc.want {
			t.Fatalf("rrf_score(%v) = %v, %v, %v, %v, want %v", tc.args, out, kind, null, err, tc.want)
		}
	}
	for _, args := range [][]Arg{
		nil, {NullArg()}, {Float64Arg(math.NaN())}, {TextArg([]byte("1e9999"))},
		{Int64Arg(1), Int64Arg(-1)}, {Int64Arg(1), Float64Arg(math.Inf(1))},
	} {
		if _, _, _, err := evalRRFScore(buf[:0], args); err == nil {
			t.Errorf("rrf_score(%v) should fail", args)
		}
	}
}
