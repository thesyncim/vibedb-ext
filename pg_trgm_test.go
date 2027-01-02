package ext

import (
	"bytes"
	"math"
	"testing"
)

func TestPGTrgmEdgeCases(t *testing.T) {
	cases := []struct {
		name  string
		a, b  string
		sim   float64
		wsim  float64
		swsim float64
	}{
		{"empty_empty", "", "", 0, 0, 0},
		{"empty_abc", "", "abc", 0, 0, 0},
		{"abc_empty", "abc", "", 0, 0, 0},
		{"spaces_cat", "   ", "cat", 0, 0, 0},
		{"a_a", "a", "a", 1, 1, 1},
		{"a_b", "a", "b", 0, 0, 0},
		{"a_ab", "a", "ab", 0.25, 0.5, 0.25},
		{"cat_CAT", "cat", "CAT", 1, 1, 1},
		{"cat_dog", "cat", "dog", 0, 0, 0},
		{"hello_hallo", "hello", "hallo", float64(float32(3) / float32(9)), float64(float32(3) / float32(9)), float64(float32(3) / float32(9))},
		{"procuracao_procurcao", "procuracao", "procurcao", float64(float32(8) / float32(13)), float64(float32(8) / float32(13)), float64(float32(8) / float32(13))},
		{"dog_doghouse", "dog", "doghouse", float64(float32(3) / float32(10)), 0.75, 0.3},
		{"cat_sentence", "cat", "the cat sat", float64(float32(4) / float32(11)), 1, 1},
		{"cat_concatenate", "cat", "concatenate", float64(float32(2) / float32(13)), 0.25, float64(float32(2) / float32(13))},
		{"aa_aba_aa", "aa", "aba aa", 0.5, 1, 1},
		{"cat_cat_sentence", "cat cat", "the cat sat", float64(float32(4) / float32(11)), 1, 1},
		{"cat_dog_rev", "cat dog", "dog cat", 1, 1, 1},
		{"ab_cd_spaced", "ab cd", "xx ab yy cd zz", 0.4, float64(float32(6) / float32(9)), float64(float32(2) / float32(3))},
		{"cafe_upper", "café", "CAFÉ", 1, 1, 1},
		{"cafe_sentence", "café", "un bon CAFÉ chaud", float64(float32(5) / float32(17)), 1, 1},
		{"procuracao_pt", "procuração", "PROCURAÇÃO", 1, 1, 1},
		{"turkish_i", "İSTANBUL", "istanbul", 1, 1, 1},
		{"cjk", "数据库", "数据库引擎", float64(float32(3) / float32(7)), 0.75, float64(float32(3) / float32(7))},
		{"cyrillic", "привет", "привет мир", float64(float32(7) / float32(11)), 1, 1},
		{"emoji_sep", "a🚀b", "a b", 1, 1, 1},
		{"tabs_newlines", "foo\tbar", "foo bar", 1, 1, 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Similarity([]byte(tc.a), []byte(tc.b)); math.Abs(got-tc.sim) > 1e-6 {
				t.Errorf("Similarity(%q, %q) = %.8f, want %.8f", tc.a, tc.b, got, tc.sim)
			}
			if got := WordSimilarity([]byte(tc.a), []byte(tc.b)); math.Abs(got-tc.wsim) > 1e-6 {
				t.Errorf("WordSimilarity(%q, %q) = %.8f, want %.8f", tc.a, tc.b, got, tc.wsim)
			}
			if got := StrictWordSimilarity([]byte(tc.a), []byte(tc.b)); math.Abs(got-tc.swsim) > 1e-6 {
				t.Errorf("StrictWordSimilarity(%q, %q) = %.8f, want %.8f", tc.a, tc.b, got, tc.swsim)
			}
		})
	}
}

func TestPGTrgmOperatorsAndLimits(t *testing.T) {
	m := enableAllBuiltins(t)
	var dst []byte

	// show_limit default = 0.3
	out, kind, isNull, err := m.EvalScalar("show_limit", dst[:0], nil)
	if err != nil || isNull || kind != KindFloat64 || math.Abs(DecodeFloat64(out)-0.3) > 1e-6 {
		t.Fatalf("show_limit() = (%v, %v, %v, %v), want 0.3", DecodeFloat64(out), kind, isNull, err)
	}

	// set_limit validation
	for _, bad := range []float64{-0.1, 1.1, math.NaN()} {
		if _, _, _, err := m.EvalScalar("set_limit", dst[:0], []Arg{Float64Arg(bad)}); err == nil {
			t.Fatalf("set_limit(%v) expected error", bad)
		}
	}

	// similarity_op respects set_limit
	if out, _, _, err = m.EvalScalar("similarity_op", dst[:0], []Arg{TextArg([]byte("hello")), TextArg([]byte("hallo"))}); err != nil || !DecodeBool(out) {
		t.Fatalf("similarity_op(hello, hallo) at 0.3 = %v (err=%v), want true", DecodeBool(out), err)
	}
	if out, _, _, err = m.EvalScalar("set_limit", dst[:0], []Arg{Float64Arg(0.5)}); err != nil || math.Abs(DecodeFloat64(out)-0.5) > 1e-6 {
		t.Fatalf("set_limit(0.5) = %v (err=%v)", DecodeFloat64(out), err)
	}
	if out, _, _, err = m.EvalScalar("similarity_op", dst[:0], []Arg{TextArg([]byte("hello")), TextArg([]byte("hallo"))}); err != nil || DecodeBool(out) {
		t.Fatalf("similarity_op(hello, hallo) at 0.5 = %v (err=%v), want false", DecodeBool(out), err)
	}

	// Distance and word/strict operator-backing functions
	if out, _, _, err = m.EvalScalar("similarity_dist", dst[:0], []Arg{TextArg([]byte("cat")), TextArg([]byte("dog"))}); err != nil || math.Abs(DecodeFloat64(out)-1.0) > 1e-6 {
		t.Fatalf("similarity_dist(cat, dog) = %v (err=%v), want 1", DecodeFloat64(out), err)
	}
	if out, _, _, err = m.EvalScalar("word_similarity_op", dst[:0], []Arg{TextArg([]byte("dog")), TextArg([]byte("doghouse"))}); err != nil || !DecodeBool(out) {
		t.Fatalf("word_similarity_op(dog, doghouse) = %v (err=%v), want true", DecodeBool(out), err)
	}
	if out, _, _, err = m.EvalScalar("word_similarity_commutator_op", dst[:0], []Arg{TextArg([]byte("doghouse")), TextArg([]byte("dog"))}); err != nil || !DecodeBool(out) {
		t.Fatalf("word_similarity_commutator_op(doghouse, dog) = %v (err=%v), want true", DecodeBool(out), err)
	}
	if out, _, _, err = m.EvalScalar("strict_word_similarity_op", dst[:0], []Arg{TextArg([]byte("dog")), TextArg([]byte("doghouse"))}); err != nil || DecodeBool(out) {
		t.Fatalf("strict_word_similarity_op(dog, doghouse) = %v (err=%v), want false", DecodeBool(out), err)
	}
	if out, _, _, err = m.EvalScalar("strict_word_similarity_commutator_op", dst[:0], []Arg{TextArg([]byte("the cat sat")), TextArg([]byte("cat"))}); err != nil || !DecodeBool(out) {
		t.Fatalf("strict_word_similarity_commutator_op = %v (err=%v), want true", DecodeBool(out), err)
	}
	if out, _, _, err = m.EvalScalar("word_similarity_dist_op", dst[:0], []Arg{TextArg([]byte("dog")), TextArg([]byte("doghouse"))}); err != nil || math.Abs(DecodeFloat64(out)-0.25) > 1e-6 {
		t.Fatalf("word_similarity_dist_op = %v (err=%v), want 0.25", DecodeFloat64(out), err)
	}
	if out, _, _, err = m.EvalScalar("word_similarity_dist_commutator_op", dst[:0], []Arg{TextArg([]byte("doghouse")), TextArg([]byte("dog"))}); err != nil || math.Abs(DecodeFloat64(out)-0.25) > 1e-6 {
		t.Fatalf("word_similarity_dist_commutator_op = %v (err=%v), want 0.25", DecodeFloat64(out), err)
	}
	if out, _, _, err = m.EvalScalar("strict_word_similarity_dist_op", dst[:0], []Arg{TextArg([]byte("dog")), TextArg([]byte("doghouse"))}); err != nil || math.Abs(DecodeFloat64(out)-0.7) > 1e-6 {
		t.Fatalf("strict_word_similarity_dist_op = %v (err=%v), want 0.7", DecodeFloat64(out), err)
	}
	if out, _, _, err = m.EvalScalar("strict_word_similarity_dist_commutator_op", dst[:0], []Arg{TextArg([]byte("doghouse")), TextArg([]byte("dog"))}); err != nil || math.Abs(DecodeFloat64(out)-0.7) > 1e-6 {
		t.Fatalf("strict_word_similarity_dist_commutator_op = %v (err=%v), want 0.7", DecodeFloat64(out), err)
	}

	// BatchFuncs
	colA := BatchColumn{Kind: KindText, Bytes: []byte("dogcat"), Offsets: []int32{0, 3, 6}}
	colB := BatchColumn{Kind: KindText, Bytes: []byte("doghousethe cat sat"), Offsets: []int32{0, 8, 19}}
	var bout BatchOutput
	for _, tc := range []struct {
		name string
		w0   float64
		w1   float64
	}{
		{"similarity", 0.3, float64(float32(4) / float32(11))},
		{"word_similarity", 0.75, 1.0},
		{"strict_word_similarity", 0.3, 1.0},
	} {
		def, ok := m.LookupBatch(tc.name)
		if !ok {
			t.Fatalf("missing batch func %q", tc.name)
		}
		if err := def.Func.EvalBatch(2, []BatchColumn{colA, colB}, &bout); err != nil {
			t.Fatalf("batch %s: %v", tc.name, err)
		}
		if math.Abs(bout.Float64[0]-tc.w0) > 1e-6 || math.Abs(bout.Float64[1]-tc.w1) > 1e-6 {
			t.Fatalf("batch %s = %v, want [%v %v]", tc.name, bout.Float64, tc.w0, tc.w1)
		}
	}

	// OnDisable cleans up state cleanly
	if err := m.DropExtension("pg_trgm", false); err != nil {
		t.Fatalf("DropExtension pg_trgm: %v", err)
	}
	if _, loaded := trgmStates.Load(m); loaded {
		t.Fatalf("expected trgmStates entry deleted on DropExtension")
	}
}

func TestShowTrgmPG18Parity(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", `{}`},
		{"a", `{"  a"," a "}`},
		{"ab", `{"  a"," ab","ab "}`},
		{"cat", `{"  c"," ca","at ",cat}`},
		{"foo bar", `{"  b","  f"," ba"," fo","ar ",bar,foo,"oo "}`},
		{"123", `{"  1"," 12",123,"23 "}`},
		{"NULL", `{"  n"," nu","ll ",nul,ull}`},
		{"café", `{0xef5960,"  c"," ca",0x544980,caf}`},
		{"é", `{0xe69b54,0xe82c48}`},
		{"über", `{0xb1fa7d,0x0d7f89,0x4f84fe,ber,"er "}`},
		{"日本語", `{0x8194c0,0x836e53,0x1dc363,0x1e22e9}`},
		{"á", `{0xd4138f,0xef3378}`},
		{"ñ", `{0xb00338,0x363b6e}`},
		{"ö", `{0x13965c,0x75264c}`},
	}
	var dst []byte
	for _, tc := range cases {
		got := string(AppendShowTrgm(dst[:0], []byte(tc.in)))
		if got != tc.want {
			t.Errorf("AppendShowTrgm(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Long ASCII string (>256 bytes) exercises the non-stack path with the same quoting rule.
	longASCII := string(bytes.Repeat([]byte("cat "), 80))
	if got, want := string(AppendShowTrgm(dst[:0], []byte(longASCII))), `{"  c"," ca","at ",cat}`; got != want {
		t.Errorf("AppendShowTrgm(longASCII) = %q, want %q", got, want)
	}
}

func TestPGTrgmZeroAllocs(t *testing.T) {
	a := []byte("distributed postgresql database engine")
	b := []byte("distributed postgres storage engine")
	longA := bytes.Repeat(a, 20)
	longB := bytes.Repeat(b, 20)
	uniA := []byte("Acórdão do Supremo Tribunal de Justiça")
	uniB := []byte("Acórdão do Tribunal Constitucional")

	// Warm pool once
	_ = Similarity(longA, longB)
	_ = WordSimilarity(uniA, uniB)
	_ = StrictWordSimilarity(uniA, uniB)
	dst := make([]byte, 0, 512)
	_ = AppendShowTrgm(dst[:0], uniA)

	check := func(name string, fn func()) {
		t.Helper()
		if allocs := testing.AllocsPerRun(200, fn); allocs != 0 {
			t.Errorf("%s allocated %.2f times/op, want 0", name, allocs)
		}
	}
	// Stack-allocated ASCII paths never touch a pool and allocate 0 even under -race.
	check("Similarity_ASCII", func() { _ = Similarity(a, b) })
	check("AppendShowTrgm_ASCII", func() { dst = AppendShowTrgm(dst[:0], a) })
	if raceDetectorEnabled {
		// Go's race detector intentionally drops sync.Pool entries randomly.
		return
	}
	check("Similarity_ASCII_Long", func() { _ = Similarity(longA, longB) })
	check("Similarity_Unicode", func() { _ = Similarity(uniA, uniB) })
	check("WordSimilarity_ASCII", func() { _ = WordSimilarity(a, b) })
	check("WordSimilarity_Unicode", func() { _ = WordSimilarity(uniA, uniB) })
	check("StrictWordSimilarity_ASCII", func() { _ = StrictWordSimilarity(a, b) })
	check("StrictWordSimilarity_Unicode", func() { _ = StrictWordSimilarity(uniA, uniB) })
	check("AppendShowTrgm_Unicode", func() { dst = AppendShowTrgm(dst[:0], uniA) })
}

func BenchmarkPGTrgm(b *testing.B) {
	asciiA := []byte("postgresql database engine optimizer")
	asciiB := []byte("postgres query engine optimizer")
	longA := bytes.Repeat([]byte("distributed transaction storage engine "), 20)
	longB := bytes.Repeat([]byte("distributed consensus storage engine "), 20)
	uniA := []byte("Acórdão do Supremo Tribunal de Justiça n.º 142/2025")
	uniB := []byte("Acórdão do Tribunal Constitucional n.º 88/2025")
	cjkA := []byte("分布式数据库查询优化器")
	cjkB := []byte("数据库查询优化引擎")
	wordQ := []byte("tribunal constitucional")
	wordT := []byte("Acórdão do Tribunal Constitucional n.º 88/2025 — Fiscalização Abstrata")
	asciiWQ := []byte("database engine")
	asciiWT := []byte("high performance distributed postgresql database engine optimizer v18")

	b.Run("Similarity_ASCII", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += Similarity(asciiA, asciiB)
		}
		_ = sink
	})
	b.Run("Similarity_ASCII_Long", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += Similarity(longA, longB)
		}
		_ = sink
	})
	b.Run("Similarity_Unicode", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += Similarity(uniA, uniB)
		}
		_ = sink
	})
	b.Run("Similarity_CJK", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += Similarity(cjkA, cjkB)
		}
		_ = sink
	})
	b.Run("WordSimilarity_ASCII", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += WordSimilarity(asciiWQ, asciiWT)
		}
		_ = sink
	})
	b.Run("WordSimilarity_Unicode", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += WordSimilarity(wordQ, wordT)
		}
		_ = sink
	})
	b.Run("StrictWordSimilarity_ASCII", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += StrictWordSimilarity(asciiWQ, asciiWT)
		}
		_ = sink
	})
	b.Run("StrictWordSimilarity_Unicode", func(b *testing.B) {
		b.ReportAllocs()
		var sink float64
		for i := 0; i < b.N; i++ {
			sink += StrictWordSimilarity(wordQ, wordT)
		}
		_ = sink
	})
	b.Run("AppendShowTrgm_ASCII", func(b *testing.B) {
		b.ReportAllocs()
		dst := make([]byte, 0, 256)
		for i := 0; i < b.N; i++ {
			dst = AppendShowTrgm(dst[:0], asciiA)
		}
	})
	b.Run("AppendShowTrgm_Unicode", func(b *testing.B) {
		b.ReportAllocs()
		dst := make([]byte, 0, 512)
		for i := 0; i < b.N; i++ {
			dst = AppendShowTrgm(dst[:0], uniA)
		}
	})
}
