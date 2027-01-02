package ext

import (
	"bytes"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// levRefDP is a simple textbook O(n*m) reference DP for differential verification.
func levRefDP(a, b []rune, ins, del, sub int) int {
	n, m := len(a), len(b)
	prev := make([]int, m+1)
	cur := make([]int, m+1)
	for j := 0; j <= m; j++ {
		prev[j] = j * ins
	}
	for i := 1; i <= n; i++ {
		cur[0] = i * del
		for j := 1; j <= m; j++ {
			v := prev[j-1]
			if a[i-1] != b[j-1] {
				v += sub
			}
			if d := prev[j] + del; d < v {
				v = d
			}
			if k := cur[j-1] + ins; k < v {
				v = k
			}
			cur[j] = v
		}
		prev, cur = cur, prev
	}
	return prev[m]
}

func TestLevenshteinMyersAndWeightedDifferential(t *testing.T) {
	rng := rand.New(rand.NewSource(1806))
	asciiAlpha := "abcdefghi0123"
	utf8Alpha := []rune{'a', 'á', 'ç', 'é', 'õ', 'ü', 'ß', 'λ', 'Ж', 'z'}

	lengths := []int{0, 1, 2, 7, 8, 15, 16, 32, 63, 64, 65, 127, 128, 200, 255, 256, 300}
	for _, n := range lengths {
		for trial := 0; trial < 3; trial++ {
			m := max(0, n+rng.Intn(9)-4)
			a := make([]byte, n)
			b := make([]byte, m)
			for i := range a {
				a[i] = asciiAlpha[rng.Intn(len(asciiAlpha))]
			}
			for j := range b {
				b[j] = asciiAlpha[rng.Intn(len(asciiAlpha))]
			}
			want := levRefDP([]rune(string(a)), []rune(string(b)), 1, 1, 1)
			if got := Levenshtein(a, b); got != want {
				t.Fatalf("Levenshtein(n=%d,m=%d) = %d, want %d", n, m, got, want)
			}
			if got := Levenshtein(b, a); got != want {
				t.Fatalf("Levenshtein sym(m=%d,n=%d) = %d, want %d", m, n, got, want)
			}
			for _, md := range []int{-1, 0, 1, 2, 5, 64} {
				got := LevenshteinLessEqual(a, b, md)
				if md < 0 || want <= md {
					if got != want {
						t.Fatalf("LevenshteinLessEqual(n=%d,m=%d,md=%d) = %d, want %d", n, m, md, got, want)
					}
				} else if got <= md {
					t.Fatalf("LevenshteinLessEqual(n=%d,m=%d,md=%d) = %d, want > %d (exact=%d)", n, m, md, got, md, want)
				}
			}
			if n <= 80 {
				wantW := levRefDP([]rune(string(a)), []rune(string(b)), 2, 3, 4)
				if got := LevenshteinWeighted(a, b, 2, 3, 4); got != wantW {
					t.Fatalf("LevenshteinWeighted(n=%d,m=%d) = %d, want %d", n, m, got, wantW)
				}
				for _, md := range []int{-1, 0, 1, 4, 7, 15} {
					got := LevenshteinLessEqualWeighted(a, b, 2, 3, 4, md)
					if md < 0 || wantW <= md {
						if got != wantW {
							t.Fatalf("LevenshteinLessEqualWeighted(n=%d,m=%d,md=%d) = %d, want %d", n, m, md, got, wantW)
						}
					} else if got <= md {
						t.Fatalf("LevenshteinLessEqualWeighted(n=%d,m=%d,md=%d) = %d, want > %d (exact=%d)", n, m, md, got, md, wantW)
					}
				}
			}
		}
	}

	// UTF-8 rune-level differential covering myersRunes64 and DP fallback.
	for _, n := range []int{0, 1, 5, 16, 40, 64, 65, 90} {
		ra := make([]rune, n)
		rb := make([]rune, max(0, n+rng.Intn(7)-3))
		for i := range ra {
			ra[i] = utf8Alpha[rng.Intn(len(utf8Alpha))]
		}
		for j := range rb {
			rb[j] = utf8Alpha[rng.Intn(len(utf8Alpha))]
		}
		a, b := []byte(string(ra)), []byte(string(rb))
		want := levRefDP(ra, rb, 1, 1, 1)
		if got := Levenshtein(a, b); got != want {
			t.Fatalf("UTF8 Levenshtein(n=%d) = %d, want %d", n, got, want)
		}
		for _, md := range []int{-1, 0, 1, 2, 4} {
			got := LevenshteinLessEqual(a, b, md)
			if md < 0 || want <= md {
				if got != want {
					t.Fatalf("UTF8 LevenshteinLessEqual(n=%d,md=%d) = %d, want %d", n, md, got, want)
				}
			} else if got <= md {
				t.Fatalf("UTF8 LevenshteinLessEqual(n=%d,md=%d) = %d, want > %d (exact=%d)", n, md, got, md, want)
			}
		}
	}
}

func TestFuzzyStrMatchPG18FunctionsAndKernels(t *testing.T) {
	m := enableAllBuiltins(t)
	var buf [256]byte

	// PG 18.6 255-character limit enforcement on SQL scalar entry points.
	s255 := bytes.Repeat([]byte("a"), 255)
	s256 := bytes.Repeat([]byte("a"), 256)
	if out, _, _, err := m.EvalScalar("levenshtein", buf[:0], []Arg{TextArg(s255), TextArg(s255)}); err != nil || DecodeInt64(out) != 0 {
		t.Fatalf("levenshtein(255,255) = %d err=%v, want 0", DecodeInt64(out), err)
	}
	if _, _, _, err := m.EvalScalar("levenshtein", buf[:0], []Arg{TextArg(s256), TextArg(s255)}); err == nil {
		t.Fatal("expected 255-char error on levenshtein")
	}
	if _, _, _, err := m.EvalScalar("levenshtein_less_equal", buf[:0], []Arg{TextArg(s256), TextArg(s255), Int64Arg(2)}); err == nil {
		t.Fatal("expected 255-char error on levenshtein_less_equal")
	}

	// difference + text_soundex.
	diffCases := []struct {
		a, b string
		want int64
	}{
		{"Robert", "Rupert", 4},
		{"Robert", "Rubin", 2},
		{"", "", 4},
		{"", "abc", 0},
		{"123", "456", 4},
		{"a", "b", 3},
		{"Ashcraft", "Ashcroft", 4},
	}
	for _, tc := range diffCases {
		out, _, _, err := m.EvalScalar("difference", buf[:0], []Arg{TextArg([]byte(tc.a)), TextArg([]byte(tc.b))})
		if err != nil || DecodeInt64(out) != tc.want {
			t.Fatalf("difference(%q, %q) = %d err=%v, want %d", tc.a, tc.b, DecodeInt64(out), err, tc.want)
		}
	}
	if out, _, _, err := m.EvalScalar("text_soundex", buf[:0], []Arg{TextArg([]byte("Ashcraft"))}); err != nil || string(out) != "A226" {
		t.Fatalf("text_soundex('Ashcraft') = %q err=%v, want A226", out, err)
	}

	// metaphone vectors & PG error bounds.
	if _, _, _, err := m.EvalScalar("metaphone", buf[:0], []Arg{TextArg([]byte("abc")), Int64Arg(0)}); err == nil {
		t.Fatal("expected error for metaphone max_output_length=0")
	}
	if _, _, _, err := m.EvalScalar("metaphone", buf[:0], []Arg{TextArg([]byte("abc")), Int64Arg(256)}); err == nil {
		t.Fatal("expected error for metaphone max_output_length=256")
	}
	for _, tc := range []struct {
		in   string
		n    int64
		want string
	}{
		{"Smith", 4, "SM0"},
		{"Schmidt", 4, "SKMT"},
		{"Schwartz", 8, "XWRTS"},
		{"Rhythm", 8, "R0M"},
		{"TCH", 8, "TX"},
		{"WH", 8, "H"},
		{"X", 8, "S"},
		{"XX", 8, "S"},
		{"knight", 8, "NFT"},
		{"Bough", 8, "B"},
		{"Cough", 8, "KF"},
	} {
		out, _, _, err := m.EvalScalar("metaphone", buf[:0], []Arg{TextArg([]byte(tc.in)), Int64Arg(tc.n)})
		if err != nil || string(out) != tc.want {
			t.Fatalf("metaphone(%q, %d) = %q err=%v, want %q", tc.in, tc.n, out, err, tc.want)
		}
	}

	// daitch_mokotoff vectors & NULL on non-alpha.
	if _, _, isNull, err := m.EvalScalar("daitch_mokotoff", buf[:0], []Arg{TextArg([]byte("123"))}); err != nil || !isNull {
		t.Fatalf("daitch_mokotoff('123') isNull=%v err=%v, want NULL", isNull, err)
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"Auerbach", "{097500,097400}"},
		{"Moskowitz", "{645740}"},
		{"Szczepanski", "{276450}"},
		{"Gomez", "{564000}"},
		{"Constituição", "{564335,564334,464335,464334}"},
		{"zhd", "{200000}"},
		{"ezhdsi", "{043400}"},
		{"Pu9eagi-", "{715000}"},
	} {
		out, _, isNull, err := m.EvalScalar("daitch_mokotoff", buf[:0], []Arg{TextArg([]byte(tc.in))})
		if err != nil || isNull {
			t.Fatalf("daitch_mokotoff(%q) null=%v err=%v", tc.in, isNull, err)
		}
		got := strings.Split(strings.Trim(string(out), "{}"), ",")
		want := strings.Split(strings.Trim(tc.want, "{}"), ",")
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("daitch_mokotoff(%q) = %s, want %s", tc.in, out, tc.want)
		}
	}

	// Every fixed-arity batch function implements Kernel.
	for _, fn := range []string{
		"levenshtein", "levenshtein_less_equal", "soundex", "text_soundex",
		"difference", "metaphone", "dmetaphone", "dmetaphone_alt", "daitch_mokotoff",
	} {
		def, ok := m.LookupBatch(fn)
		if !ok {
			t.Fatalf("missing batch def for %q", fn)
		}
		if _, ok := def.Func.(Kernel); !ok {
			t.Fatalf("batch def %q (%T) does not implement Kernel", fn, def.Func)
		}
	}

	// Broadcast batch execution for levenshtein & levenshtein_less_equal & metaphone.
	col := buildTestTextBatchColumn([]string{"kitten", "sitting", "procuracao"})
	bText := BatchColumn{Kind: KindText, Bytes: []byte("sitting"), Offsets: []int32{0, 7}, Broadcast: true}
	bMax := BatchColumn{Kind: KindInt64, Int64: []int64{2}, Broadcast: true}
	var out BatchOutput
	if err := m.EvalBatch("levenshtein", 3, []BatchColumn{col, bText}, &out); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Int64, []int64{3, 0, 10}) {
		t.Fatalf("broadcast levenshtein = %v, want [3 0 10]", out.Int64)
	}
	if err := m.EvalBatch("levenshtein_less_equal", 3, []BatchColumn{col, bText, bMax}, &out); err != nil {
		t.Fatal(err)
	}
	if out.Int64[0] <= 2 || out.Int64[1] != 0 || out.Int64[2] <= 2 {
		t.Fatalf("broadcast levenshtein_less_equal = %v", out.Int64)
	}
	if err := m.EvalBatch("metaphone", 3, []BatchColumn{col, BatchColumn{Kind: KindInt64, Int64: []int64{4}, Broadcast: true}}, &out); err != nil {
		t.Fatal(err)
	}
	if string(out.Bytes[out.Offsets[0]:out.Offsets[1]]) != "KTN" {
		t.Fatalf("broadcast metaphone[0] = %q, want KTN", out.Bytes[out.Offsets[0]:out.Offsets[1]])
	}
}

func TestFuzzyStrMatchZeroAllocsE4(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("allocation gate skipped under -race")
	}
	m := enableAllBuiltins(t)
	var dst [256]byte
	check := func(name string, fn func()) {
		t.Helper()
		fn()
		if got := testing.AllocsPerRun(200, fn); got != 0 {
			t.Errorf("%s allocated %.2f allocs/op, want 0", name, got)
		}
	}
	levA := []Arg{TextArg([]byte("responsabilidade")), TextArg([]byte("responsabilidde"))}
	longA := bytes.Repeat([]byte("abcdefgh"), 16)
	longB := bytes.Repeat([]byte("abcxefgh"), 16)
	utf8A := []Arg{TextArg([]byte("constituição")), TextArg([]byte("constituicao"))}
	le1A := []Arg{TextArg([]byte("procuracao")), TextArg([]byte("procurcao")), Int64Arg(1)}
	lewA := []Arg{TextArg([]byte("procuracao")), TextArg([]byte("procurcao")), Int64Arg(2), Int64Arg(3), Int64Arg(4), Int64Arg(6)}
	diffA := []Arg{TextArg([]byte("Ashcraft")), TextArg([]byte("Ashcroft"))}
	metaA := []Arg{TextArg([]byte("Constituição")), Int64Arg(4)}
	dmokA := []Arg{TextArg([]byte("Szczepanski"))}
	check("levenshtein(myers64)", func() {
		_, _, _, _ = m.EvalScalar("levenshtein", dst[:0], levA)
	})
	check("levenshtein(myers256)", func() {
		_ = Levenshtein(longA, longB)
	})
	check("levenshtein(utf8-myers64)", func() {
		_, _, _, _ = m.EvalScalar("levenshtein", dst[:0], utf8A)
	})
	check("levenshtein_less_equal(d=1)", func() {
		_, _, _, _ = m.EvalScalar("levenshtein_less_equal", dst[:0], le1A)
	})
	check("levenshtein_less_equal(weighted)", func() {
		_, _, _, _ = m.EvalScalar("levenshtein_less_equal", dst[:0], lewA)
	})
	check("difference", func() {
		_, _, _, _ = m.EvalScalar("difference", dst[:0], diffA)
	})
	check("metaphone", func() {
		_, _, _, _ = m.EvalScalar("metaphone", dst[:0], metaA)
	})
	check("daitch_mokotoff", func() {
		_, _, _, _ = m.EvalScalar("daitch_mokotoff", dst[:0], dmokA)
	})
}
