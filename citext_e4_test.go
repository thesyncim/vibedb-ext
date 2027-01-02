package ext

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

func TestCitextSWARAndPG18Functions(t *testing.T) {
	m := enableAllBuiltins(t)
	var buf [64]byte

	// Exhaustive boundary test for SWAR 8-byte ASCII case folding across all lengths 0..33.
	raw := []byte("@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_`abcdefghijklmnopqrstuvwxyz{|}~0123456789")
	for l := 0; l <= 33; l++ {
		a := raw[:l]
		b := bytes.ToLower(a)
		c := bytes.ToUpper(a)
		if !CitextEq(a, b) || !CitextEq(a, c) || !CitextEq(b, c) {
			t.Fatalf("CitextEq failed at len=%d: %q", l, a)
		}
		if CitextCmp(a, b) != 0 || CitextCmp(a, c) != 0 || CitextCmp(b, c) != 0 {
			t.Fatalf("CitextCmp != 0 at len=%d: %q", l, a)
		}
		if CitextHash(a) != CitextHash(b) || CitextHash(a) != CitextHash(c) {
			t.Fatalf("CitextHash mismatch at len=%d: %q", l, a)
		}
		if CitextHashSeed(a, 0xdeadbeef) != CitextHashSeed(b, 0xdeadbeef) {
			t.Fatalf("CitextHashSeed mismatch at len=%d: %q", l, a)
		}
	}

	// Single-byte mutations at every position in a 24-byte string.
	base := []byte("PostgreSQL_Citext_Bench!")
	for pos := 0; pos < len(base); pos++ {
		mut := bytes.Clone(base)
		mut[pos] ^= 1
		if CitextEq(base, mut) {
			t.Fatalf("expected inequality at pos=%d: %q vs %q", pos, base, mut)
		}
		want := strings.Compare(strings.ToLower(string(base)), strings.ToLower(string(mut)))
		if got := CitextCmp(base, mut); got != want {
			t.Fatalf("CitextCmp pos=%d = %d, want %d", pos, got, want)
		}
	}

	// UTF-8 Latin-1 fast path and multi-byte Kelvin sign.
	for _, tc := range []struct {
		a, b string
		eq   bool
		cmp  int
	}{
		{"Café Über", "CAFÉ ÜBER", true, 0},
		{"ÁÉÍÓÚÑ", "áéíóúñ", true, 0},
		{"×", "÷", false, -1},               // U+00D7 vs U+00F7 (must NOT be folded by Latin-1 fast path)
		{"aaaaaaa×", "aaaaaaa÷", false, -1}, // UTF-8 rune straddling 8-byte SWAR boundary
		{"é", "à", false, 1},
		{"\u212a", "k", true, 0},
		{"\u212a", "K", true, 0},
		{"Μαΐου", "μαΐου", true, 0},
	} {
		if got := CitextEq([]byte(tc.a), []byte(tc.b)); got != tc.eq {
			t.Fatalf("CitextEq(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.eq)
		}
		if got := CitextCmp([]byte(tc.a), []byte(tc.b)); got != tc.cmp {
			t.Fatalf("CitextCmp(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.cmp)
		}
		if tc.eq && CitextHash([]byte(tc.a)) != CitextHash([]byte(tc.b)) {
			t.Fatalf("CitextHash mismatch for %q vs %q", tc.a, tc.b)
		}
	}

	// PG 18.6 version & all registered functions implement Kernel.
	e, ok := DefaultRegistry().Get("citext")
	if !ok || e.Version != "1.8" {
		t.Fatalf("citext version = %q (ok=%v), want 1.8", e.Version, ok)
	}
	for _, fn := range []string{
		"citext_eq", "citext_ne", "citext_lt", "citext_le", "citext_gt", "citext_ge",
		"citext_cmp", "citext_hash", "citext_hash_extended", "citext_smaller", "citext_larger",
	} {
		def, ok := m.LookupBatch(fn)
		if !ok {
			t.Fatalf("missing batch def for %q", fn)
		}
		if _, ok := def.Func.(Kernel); !ok {
			t.Fatalf("batch def %q (%T) does not implement Kernel", fn, def.Func)
		}
	}

	// Scalar checks for new citext 1.8 functions.
	args := []Arg{TextArg([]byte("Alpha")), TextArg([]byte("beta"))}
	for _, tc := range []struct {
		fn   string
		want bool
	}{
		{"citext_lt", true},
		{"citext_le", true},
		{"citext_gt", false},
		{"citext_ge", false},
	} {
		out, _, _, err := m.EvalScalar(tc.fn, buf[:0], args)
		if err != nil || DecodeBool(out) != tc.want {
			t.Fatalf("%s = %v err=%v, want %v", tc.fn, DecodeBool(out), err, tc.want)
		}
	}
	if out, _, _, err := m.EvalScalar("citext_smaller", buf[:0], args); err != nil || string(out) != "Alpha" {
		t.Fatalf("citext_smaller = %q err=%v, want Alpha", out, err)
	}
	if out, _, _, err := m.EvalScalar("citext_larger", buf[:0], args); err != nil || string(out) != "beta" {
		t.Fatalf("citext_larger = %q err=%v, want beta", out, err)
	}
	h1, _, _, err := m.EvalScalar("citext_hash_extended", buf[:0], []Arg{TextArg([]byte("Alpha")), Int64Arg(42)})
	if err != nil {
		t.Fatal(err)
	}
	h1v := DecodeInt64(h1)
	h2, _, _, err := m.EvalScalar("citext_hash_extended", buf[:0], []Arg{TextArg([]byte("alpha")), Int64Arg(42)})
	if err != nil || DecodeInt64(h2) != h1v {
		t.Fatalf("citext_hash_extended mismatch: %d vs %d", DecodeInt64(h2), h1v)
	}

	// Broadcast pre-folded batch kernels.
	col := buildTestTextBatchColumn([]string{"alpha", "ALPHA", "Beta", "Café", "\u212a"})
	bAlpha := BatchColumn{Kind: KindText, Bytes: []byte("Alpha"), Offsets: []int32{0, 5}, Broadcast: true}
	var out BatchOutput
	if err := m.EvalBatch("citext_eq", 5, []BatchColumn{col, bAlpha}, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Bool, []bool{true, true, false, false, false}) {
		t.Fatalf("broadcast citext_eq = %v", out.Bool)
	}
	if err := m.EvalBatch("citext_cmp", 5, []BatchColumn{col, bAlpha}, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Int64, []int64{0, 0, 1, 1, 1}) {
		t.Fatalf("broadcast citext_cmp = %v", out.Int64)
	}
}

func TestCitextZeroAllocsE4(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("allocation gate skipped under -race")
	}
	m := enableAllBuiltins(t)
	var dst [64]byte
	ciASCII := []Arg{TextArg([]byte("PostgreSQL_CaseInsensitive_String")), TextArg([]byte("postgresql_caseinsensitive_string"))}
	ciUTF8 := []Arg{TextArg([]byte("Café Über Μαΐου Datenbank")), TextArg([]byte("CAFÉ ÜBER μαΐου datenbank"))}
	check := func(name string, fn func()) {
		t.Helper()
		fn()
		if got := testing.AllocsPerRun(200, fn); got != 0 {
			t.Errorf("%s allocated %.2f allocs/op, want 0", name, got)
		}
	}
	check("citext_eq(ASCII)", func() { _, _, _, _ = m.EvalScalar("citext_eq", dst[:0], ciASCII) })
	check("citext_cmp(ASCII)", func() { _, _, _, _ = m.EvalScalar("citext_cmp", dst[:0], ciASCII) })
	check("citext_cmp(UTF8)", func() { _, _, _, _ = m.EvalScalar("citext_cmp", dst[:0], ciUTF8) })
	check("citext_hash(ASCII)", func() { _, _, _, _ = m.EvalScalar("citext_hash", dst[:0], ciASCII[:1]) })
	ciHashExt := []Arg{ciASCII[0], Int64Arg(99)}
	check("citext_hash_extended", func() {
		_, _, _, _ = m.EvalScalar("citext_hash_extended", dst[:0], ciHashExt)
	})
}
