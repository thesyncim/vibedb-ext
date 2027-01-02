package ext

import (
	"bytes"
	"testing"
)

func TestUnaccentZeroAllocsWarm(t *testing.T) {
	m := enableAllBuiltins(t)
	dst := make([]byte, 0, 256)

	inputs := []struct {
		name string
		data []byte
	}{
		{"ascii_long", []byte("The quick brown fox jumps over the lazy dog and executes SQL queries quickly without allocations.")},
		{"latin_pt", []byte("Constituição da República Portuguesa: execução específica, procuração, acórdão, revogação, œuvre, Straße")},
		{"nfd", []byte("cafe\u0301 ac\u0327a\u0303o re\u0301sume\u0301")},
		{"mixed_unicode", []byte("Αθήνα Москва Łódź Ștefan Țepeș ¼ ½ ¾ ﬁle ﬂow 𝐀𝐁𝐂 🄐")},
	}

	for _, tc := range inputs {
		// Warm up.
		dst = AppendUnaccent(dst[:0], tc.data)
		allocs := testing.AllocsPerRun(100, func() {
			dst = AppendUnaccent(dst[:0], tc.data)
		})
		if allocs != 0 {
			t.Fatalf("AppendUnaccent(%s): got %.2f allocs/run, want 0", tc.name, allocs)
		}

		args := []Arg{TextArg(tc.data)}
		allocs = testing.AllocsPerRun(100, func() {
			var err error
			dst, _, _, err = m.EvalScalar("unaccent", dst[:0], args)
			if err != nil {
				t.Fatal(err)
			}
		})
		if allocs != 0 {
			t.Fatalf("EvalScalar unaccent(%s): got %.2f allocs/run, want 0", tc.name, allocs)
		}
	}
}

func TestUnaccentNullAndDictArgs(t *testing.T) {
	m := enableAllBuiltins(t)
	dst := make([]byte, 0, 64)

	// 1-arg NULL (strict).
	_, _, isNull, err := m.EvalScalar("unaccent", dst[:0], []Arg{NullArg()})
	if err != nil || !isNull {
		t.Fatalf("unaccent(NULL) = null=%v err=%v, want null=true err=nil", isNull, err)
	}
	// 2-arg NULLs (strict).
	for _, args := range [][]Arg{
		{TextArg([]byte("unaccent")), NullArg()},
		{NullArg(), TextArg([]byte("café"))},
		{NullArg(), NullArg()},
	} {
		_, _, isNull, err := m.EvalScalar("unaccent", dst[:0], args)
		if err != nil || !isNull {
			t.Fatalf("unaccent(2-arg NULL) = null=%v err=%v, want null=true err=nil", isNull, err)
		}
	}
	// Valid dictionary forms.
	for _, dict := range []string{"unaccent", "public.unaccent", "UNACCENT", "  public.unaccent  ", `"public"."unaccent"`} {
		out, kind, isNull, err := m.EvalScalar("unaccent", dst[:0], []Arg{TextArg([]byte(dict)), TextArg([]byte("café"))})
		if err != nil || isNull || kind != KindText || string(out) != "cafe" {
			t.Fatalf("unaccent(%q, 'café') = %q (kind=%v null=%v err=%v), want 'cafe'", dict, out, kind, isNull, err)
		}
	}
}

func TestUnaccentLowerParity(t *testing.T) {
	got := AppendUnaccentLower(nil, []byte("CONSTITUIÇÃO & AÇÃO Æ Ø Ł"))
	want := []byte("constituicao & acao ae o l")
	if !bytes.Equal(got, want) {
		t.Fatalf("AppendUnaccentLower = %q, want %q", got, want)
	}
}

func BenchmarkAppendUnaccent(b *testing.B) {
	cases := []struct {
		name string
		src  []byte
	}{
		{"ascii_16B", []byte("Decreto-Lei 2024")},
		{"ascii_1KB", bytes.Repeat([]byte("PostgreSQL full-text search benchmark query execution engine 1234567890 "), 15)},
		{"ascii_16KB", bytes.Repeat([]byte("PostgreSQL full-text search benchmark query execution engine 1234567890 "), 230)},
		{"latin_pt_1KB", bytes.Repeat([]byte("Constituição da República Portuguesa: execução específica, procuração, acórdão, revogação. "), 11)},
		{"mixed_unicode", bytes.Repeat([]byte("Αθήνα Москва Łódź Ștefan Țepeș ¼ ½ ¾ café naïve résumé ﬁle ﬂow 𝐀𝐁𝐂 🄐 "), 12)},
		{"nfd_decomposed", bytes.Repeat([]byte("cafe\u0301 ac\u0327a\u0303o re\u0301sume\u0301 nai\u0308ve "), 30)},
	}

	dst := make([]byte, 0, 32<<10)
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.src)))
			b.ReportAllocs()
			for b.Loop() {
				dst = AppendUnaccent(dst[:0], tc.src)
			}
		})
	}
}
