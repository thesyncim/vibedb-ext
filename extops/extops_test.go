//go:build !noext

package extops

import (
	"errors"
	"math"
	"testing"

	"github.com/thesyncim/vibevec/sparsevec"
)

func TestUndefinedFunctionError(t *testing.T) {
	e1 := &UndefinedFunctionError{Function: "similarity", Extension: "pg_trgm"}
	if e1.SQLState() != "42883" {
		t.Fatalf("SQLState = %q, want 42883", e1.SQLState())
	}
	if e1.Error() == "" {
		t.Fatal("expected non-empty error message")
	}
	e2 := &UndefinedFunctionError{Function: "missing_fn"}
	if e2.SQLState() != "42883" || e2.Error() != "function missing_fn does not exist" {
		t.Fatalf("unexpected error %q", e2.Error())
	}
}

func TestBuiltinExtensionProviderAndFallbacks(t *testing.T) {
	cases := []struct {
		fn   string
		want string
	}{
		{"uuid_generate_v4", "uuid-ossp"},
		{"digest", "pgcrypto"},
		{"similarity", "pg_trgm"},
		{"citext_eq", "citext"},
		{"citext_ne", "citext"},
		{"citext_lt", "citext"},
		{"citext_le", "citext"},
		{"citext_gt", "citext"},
		{"citext_ge", "citext"},
		{"citext_cmp", "citext"},
		{"citext_hash", "citext"},
		{"citext_hash_extended", "citext"},
		{"citext_smaller", "citext"},
		{"citext_larger", "citext"},
		{"cosine_distance", "vector"},
		{"colbert_maxsim", "vector"},
		{"rrf_score", "vector"},
		{"pg_stat_statements_reset", "pg_stat_statements"},
		{"unaccent", "unaccent"},
		{"levenshtein", "fuzzystrmatch"},
		{"levenshtein_less_equal", "fuzzystrmatch"},
		{"soundex", "fuzzystrmatch"},
		{"text_soundex", "fuzzystrmatch"},
		{"difference", "fuzzystrmatch"},
		{"metaphone", "fuzzystrmatch"},
		{"dmetaphone", "fuzzystrmatch"},
		{"dmetaphone_alt", "fuzzystrmatch"},
		{"daitch_mokotoff", "fuzzystrmatch"},
		{"daterange_overlaps", "daterange"},
		{"to_char", "pg_compat_format"},
		{"unknown_fn", ""},
	}
	for _, tc := range cases {
		if got := BuiltinExtensionProvider(tc.fn); got != tc.want {
			t.Fatalf("BuiltinExtensionProvider(%q) = %q, want %q", tc.fn, got, tc.want)
		}
	}
	if !IsPGCoreExtFallback("to_char") || !IsPGCoreExtFallback("daterange") || !IsPGCoreExtFallback("immutable_unaccent") {
		t.Fatal("expected core ext fallback functions to return true")
	}
	if IsPGCoreExtFallback("cosine_distance") {
		t.Fatal("did not expect cosine_distance to be core ext fallback")
	}
	if !IsSparseVecLiteral([]byte("  {1:0.5,3:1.0}/10 ")) || IsSparseVecLiteral([]byte("[1,2]")) {
		t.Fatal("unexpected IsSparseVecLiteral result")
	}
	if !IsDenseVecLiteral([]byte(" [1,2,3]")) || IsDenseVecLiteral([]byte("{1:0.5}/4")) {
		t.Fatal("unexpected IsDenseVecLiteral result")
	}
}

func TestTrgmOpsZeroAllocs(t *testing.T) {
	var ops TrgmOps
	if ops.Threshold() != DefaultTrgmSimilarityThreshold {
		t.Fatalf("default threshold = %v, want %v", ops.Threshold(), DefaultTrgmSimilarityThreshold)
	}
	if !ops.Matches("postgresql", "postgressql") {
		t.Fatal("expected similar strings to match default threshold")
	}
	if ops.Matches("alpha", "zzzzz") {
		t.Fatal("expected dissimilar strings not to match")
	}
	ops.SetThreshold(0.95)
	if ops.Matches("postgresql", "postgressql") {
		t.Fatal("expected high threshold to reject non-identical strings")
	}
	d := ops.Distance([]byte("hello"), []byte("hello"))
	if d != 0 {
		t.Fatalf("Distance(identical) = %v, want 0", d)
	}

	ops.SetThreshold(DefaultTrgmSimilarityThreshold)
	a, b := []byte("postgresql"), []byte("postgressql")
	_ = ops.Matches("postgresql", "postgressql")
	_ = ops.Distance(a, b)
	if allocs := testing.AllocsPerRun(100, func() {
		_ = ops.Matches("postgresql", "postgressql")
	}); allocs != 0 {
		t.Fatalf("TrgmOps.Matches allocated %.2f times/run, want 0", allocs)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = ops.Distance(a, b)
	}); allocs != 0 {
		t.Fatalf("TrgmOps.Distance allocated %.2f times/run, want 0", allocs)
	}
}

func TestSparseVecOpsAndZeroAllocs(t *testing.T) {
	var ops SparseVecOps
	a := []byte("{1:3,2:4}/10")
	b := []byte("{1:3,2:4}/10")

	ip, ok, err := ops.EvalBinaryOp(VectorOpInnerProduct, a, b)
	if err != nil || !ok || math.Abs(ip-(-25.0)) > 1e-5 {
		t.Fatalf("inner product got (%v,%v,%v), want (-25,true,nil)", ip, ok, err)
	}
	cos, ok, err := ops.EvalBinaryOp(VectorOpCosineDist, a, b)
	if err != nil || !ok || math.Abs(cos) > 1e-5 {
		t.Fatalf("cosine dist got (%v,%v,%v), want (0,true,nil)", cos, ok, err)
	}
	l2, ok, err := ops.EvalBinaryOp(VectorOpL2Dist, a, b)
	if err != nil || !ok || math.Abs(l2) > 1e-5 {
		t.Fatalf("l2 dist got (%v,%v,%v), want (0,true,nil)", l2, ok, err)
	}

	// Empty (zero-norm) sparsevec cosine distance returns NaN in vibevec/sparsevec,
	// mapping to SQL NULL (valid=false, err=nil) for pgvector parity.
	cosEmpty, ok, err := ops.EvalBinaryOp(VectorOpCosineDist, []byte("{}/10"), b)
	if err != nil || ok || cosEmpty != 0 {
		t.Fatalf("empty cosine dist got (%v, ok=%v, err=%v), want (0, false, nil)", cosEmpty, ok, err)
	}
	// Dimension mismatches must return errors wrapping sparsevec.ErrDimMismatch.
	dim3 := []byte("{1:1}/3")
	dim5 := []byte("{1:1}/5")
	for _, op := range []VectorOp{VectorOpInnerProduct, VectorOpCosineDist, VectorOpL2Dist} {
		val, ok, err := ops.EvalBinaryOp(op, dim3, dim5)
		if !errors.Is(err, sparsevec.ErrDimMismatch) || ok || val != 0 {
			t.Fatalf("dim mismatch op %d got (%v, ok=%v, err=%v), want (0, false, ErrDimMismatch)", op, val, ok, err)
		}
	}
	// Even empty vectors with mismatched dimensions must error.
	if val, ok, err := ops.EvalBinaryOp(VectorOpCosineDist, []byte("{}/3"), []byte("{}/5")); !errors.Is(err, sparsevec.ErrDimMismatch) || ok || val != 0 {
		t.Fatalf("empty dim mismatch cosine got (%v, ok=%v, err=%v), want (0, false, ErrDimMismatch)", val, ok, err)
	}
	if _, _, err := ops.EvalBinaryOp(VectorOp(99), a, b); err == nil {
		t.Fatal("expected error for invalid VectorOp")
	}
	if _, _, err := ops.EvalBinaryOp(VectorOpL2Dist, []byte("not-a-vec"), b); err == nil {
		t.Fatal("expected parse error for malformed sparsevec")
	}

	for _, op := range []VectorOp{VectorOpInnerProduct, VectorOpCosineDist, VectorOpL2Dist} {
		if _, _, err := ops.EvalBinaryOp(op, a, b); err != nil {
			t.Fatal(err)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			_, _, _ = ops.EvalBinaryOp(op, a, b)
		}); allocs != 0 {
			t.Fatalf("SparseVecOps.EvalBinaryOp(%d) allocated %.2f times/run, want 0", op, allocs)
		}
	}
}
