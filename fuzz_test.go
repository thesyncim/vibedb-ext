package ext

import "testing"

func FuzzParseDateRange(f *testing.F) {
	f.Add([]byte("[2026-01-01,2026-12-31]"))
	f.Add([]byte("(2026-01-01,2026-01-02)"))
	f.Add([]byte("empty"))
	f.Add([]byte("[,2026-06-01)"))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := ParseDateRange(data)
		if err != nil {
			return
		}
		canon := r.AppendCanonical(nil)
		r2, err := ParseDateRange(canon)
		if err != nil {
			t.Fatalf("canonical %q failed to re-parse: %v", canon, err)
		}
		if r != r2 {
			t.Fatalf("round-trip mismatch for %q: %+v vs %+v", canon, r, r2)
		}
	})
}

func FuzzParseVectorTextF32(f *testing.F) {
	f.Add([]byte("[1,2,3]"))
	f.Add([]byte("[-0.5, 1.25e-2, 0]"))
	f.Add([]byte("[]"))
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = ParseVectorTextF32(nil, data)
	})
}

func FuzzAppendToChar(f *testing.F) {
	f.Add([]byte("2026-12-28 14:05:09"), []byte("YYYY-MM-DD HH24:MI:SS"))
	f.Add([]byte("2026-01-01"), []byte("FMMonth DD, YYYY"))
	f.Fuzz(func(t *testing.T, input, format []byte) {
		_, _ = AppendToChar(nil, input, format)
	})
}

func FuzzLevenshtein(f *testing.F) {
	f.Add([]byte("kitten"), []byte("sitting"))
	f.Add([]byte("café"), []byte("cafe"))
	f.Add([]byte(""), []byte("abc"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		if len(a) > 256 || len(b) > 256 {
			return
		}
		d1 := Levenshtein(a, b)
		d2 := Levenshtein(b, a)
		if d1 != d2 {
			t.Fatalf("asymmetric distance: %d vs %d", d1, d2)
		}
		if d1 < 0 {
			t.Fatalf("negative distance: %d", d1)
		}
	})
}

func FuzzSimilarity(f *testing.F) {
	f.Add([]byte("postgres"), []byte("postgresql"))
	f.Add([]byte("hello world"), []byte("world hello"))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		if len(a) > 256 || len(b) > 256 {
			return
		}
		s := Similarity(a, b)
		if s < 0 || s > 1 {
			t.Fatalf("similarity out of [0,1]: %v", s)
		}
	})
}
