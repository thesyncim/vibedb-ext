package extops

import (
	"bytes"
	"fmt"

	ext "github.com/thesyncim/vibedb-ext"
)

// UndefinedFunctionError reports a SQL scalar function invocation whose
// providing extension is not enabled or whose runtime function does not exist
// (PostgreSQL SQLSTATE 42883).
type UndefinedFunctionError struct {
	Function  string
	Extension string
}

func (e *UndefinedFunctionError) Error() string {
	if e.Extension != "" {
		return fmt.Sprintf("function %s does not exist; enable extension %q with CREATE EXTENSION", e.Function, e.Extension)
	}
	return fmt.Sprintf("function %s does not exist", e.Function)
}

// SQLState returns PostgreSQL's undefined_function SQLSTATE ("42883").
func (e *UndefinedFunctionError) SQLState() string { return "42883" }

// CustomFuncProvider resolves dynamically registered SQL scalar functions
// (such as runtime TinyGo WASM UDFs created via CREATE FUNCTION ... LANGUAGE wasm).
type CustomFuncProvider interface {
	LookupCustomFunc(name string) (CustomFunc, bool)
}

// CustomFunc evaluates one dynamically registered scalar function invocation
// directly into dst with zero allocations on the warm path.
type CustomFunc interface {
	ReturnKind() ext.Kind
	Strict() bool
	EvalScalarInto(dst []byte, args []ext.Arg) ([]byte, ext.Kind, bool, error)
}

// BatchCustomFunc is optionally implemented by a CustomFunc backed by a
// vectorized columnar batch kernel (such as a WASM batch runner).
type BatchCustomFunc interface {
	CustomFunc
	// BatchKind reports the supported vectorized batch kernel:
	// "i64", "f64", "f32", "i64_binary", "bytes", or "".
	BatchKind() string
	EvalI64Batch(in []int64, dst []int64) error
	EvalF64Batch(in []float64, dst []float64) error
	EvalF32Batch(in []float32, dst []float32) error
	EvalI64BinaryBatch(a, b, dst []int64) error
	EvalBytesBatch(inData []byte, inOffsets []uint32, dstData []byte, dstOffsets []uint32) ([]byte, []uint32, error)
}

// BuiltinExtensionProvider returns the canonical built-in ext/ extension name
// that provides scalar function name, or "" if name is not a known built-in
// extension function. Zero allocations.
func BuiltinExtensionProvider(name string) string {
	switch name {
	case "uuid_generate_v4", "uuid_generate_v5", "uuid_nil",
		"uuid_ns_dns", "uuid_ns_url", "uuid_ns_oid", "uuid_ns_x500":
		return "uuid-ossp"
	case "digest", "hmac", "gen_random_bytes", "gen_salt", "crypt":
		return "pgcrypto"
	case "similarity", "word_similarity", "show_trgm":
		return "pg_trgm"
	case "citext_eq", "citext_ne", "citext_cmp", "citext_hash":
		return "citext"
	case "l2_distance", "cosine_distance", "inner_product", "l1_distance",
		"vector_dims", "vector_norm", "colbert_maxsim", "rrf_score":
		return "vector"
	case "pg_stat_statements_reset":
		return "pg_stat_statements"
	case "unaccent":
		return "unaccent"
	case "levenshtein", "levenshtein_less_equal", "soundex", "dmetaphone", "dmetaphone_alt":
		return "fuzzystrmatch"
	case "daterange", "lower_inf", "upper_inf", "isempty",
		"daterange_contains_date", "daterange_overlaps", "daterange_contains_range":
		return "daterange"
	case "to_char":
		return "pg_compat_format"
	default:
		return ""
	}
}

// IsPGCoreExtFallback reports whether name is a PostgreSQL core built-in
// function implemented in VibeDB's ext/ package (daterange / to_char /
// immutable_unaccent) that should remain available even when CREATE EXTENSION
// has not been run. Zero allocations.
func IsPGCoreExtFallback(name string) bool {
	switch name {
	case "to_char", "daterange", "lower_inf", "upper_inf", "isempty",
		"daterange_contains_date", "daterange_overlaps", "daterange_contains_range",
		"immutable_unaccent":
		return true
	default:
		return false
	}
}

// IsSparseVecLiteral reports whether b looks like a pgvector sparsevec literal
// (`{idx:val,...}/dim`) after trimming surrounding whitespace. Zero allocations.
func IsSparseVecLiteral(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '{'
}

// IsDenseVecLiteral reports whether b looks like a pgvector dense vector literal
// (`[v1,v2,...]`) after trimming surrounding whitespace. Zero allocations.
func IsDenseVecLiteral(b []byte) bool {
	b = bytes.TrimSpace(b)
	return len(b) > 0 && b[0] == '['
}

// VectorOp identifies a pgvector binary distance operator.
type VectorOp uint8

const (
	// VectorOpInnerProduct corresponds to pgvector `<#>` (negative inner product).
	VectorOpInnerProduct VectorOp = iota + 1
	// VectorOpCosineDist corresponds to pgvector `<=>` (cosine distance).
	VectorOpCosineDist
	// VectorOpL2Dist corresponds to pgvector `<->` (Euclidean L2 distance).
	VectorOpL2Dist
)

// DefaultTrgmSimilarityThreshold is PostgreSQL pg_trgm's default `%` threshold.
const DefaultTrgmSimilarityThreshold float32 = 0.3
