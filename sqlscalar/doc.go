// Package sqlscalar provides the pure, zero-vibedb-import SQL scalar
// expression evaluation engine extracted from vibedb/query:
//
//   - Scalar value classification, total-order comparison, and semantic
//     JSONB/interval/timetz ordering
//   - Arbitrary-precision decimal arithmetic wrapping scalardec.Decimal with
//     qcell.AggregateBudget accounting and positioned SQL errors
//   - Exact width-checked integer arithmetic, shifts, and banker's rounding
//   - SQL type casts (bool, int2/int4/int8, float4/float8, numeric, text,
//     varchar, bpchar, name, oid, json/jsonb, arrays, timestamps, intervals)
//   - Built-in scalar functions: string, math, datetime/interval, JSON/JSONB,
//     regexp (with bounded RE2 cache), array shape/conversion, parse_ident,
//     pg_input_is_valid, format_type, UUID, and optional host-backed functions
//   - Compiled scalar program node and CASE expression evaluation with
//     reusable arena buffers for zero-alloc warm execution
//
// Callers may supply a nil [Host] for completely self-contained pure SQL scalar
// evaluation. Optional runtime capabilities (extensions/UDFs, sequences,
// session settings, catalog metadata, graph helpers, daterange bounds, BM25
// SCORE(), scalar subqueries) plug in through narrow interfaces.
package sqlscalar
