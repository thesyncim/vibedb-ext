# vibedb-ext

Pure-Go PostgreSQL-compatible extension pack extracted from [VibeDB](https://github.com/thesyncim/vibedb), built on [`vibekit`](https://github.com/thesyncim/vibekit), [`vibemem`](https://github.com/thesyncim/vibemem), [`vibevec`](https://github.com/thesyncim/vibevec), [`vibetin`](https://github.com/thesyncim/vibetin), [`vibegraph`](https://github.com/thesyncim/vibegraph), [`vibejson`](https://github.com/thesyncim/vibejson), and [`vibedb-corpus`](https://github.com/thesyncim/vibedb-corpus).

- **Zero CGO**, **zero `unsafe` pointer conversions** (`sql/parser_read_reuse.go` uses compile-time `unsafe.Sizeof` only for retention accounting), **zero `vibedb` dependency**
- Dependencies and exact versions are listed in [go.mod](go.mod).
- **Zero-allocation hot paths**: lock-free copy-on-write snapshot dispatch (`managerSlot` packed `uint64` in `bytemap.Table`), bounded scratch pools, and RCU-sharded `statstatements.Registry`
- **Go 1.27 SIMD**: optional `GOEXPERIMENT=simd` acceleration via `simd/archsimd` on `amd64` (AVX2, exiting via `archsimd.ClearAVXUpperBits()`) and `arm64` (NEON), with pure-Go scalar fallbacks everywhere else
- **Host-decoupled hooks**: `colbert_maxsim` and `pg_stat_statements` integrate cleanly via small callbacks/interfaces

## Write a typed rule

```go
type Points int64
rule, err := plan.Binary(func(reads, likes plan.Value[Points]) plan.Value[Points] {
    total := reads.Add(likes.Mul(likes.Const(5)))
    return likes.Less(likes.Const(3)).Choose(reads, total)
})
```

The callback builds a verified expression once. Call `rule.EvalBatch` with
borrowed columns, or generate `CREATE FUNCTION` with `rule.SQL("points", false)`.
See [authoring plans](docs/plans.md) for a complete example and the trust boundary.

Run `go run ./examples/shortlist` to filter 16,384 creators by a shared
follower, then score only 256 embeddings. On an Apple M4 Max the median
was 94.4 µs, versus 335.7 µs scoring every embedding before applying the
same graph predicate. Both reused their buffers and allocated zero bytes
per warm search. [Reproduce the measurements](docs/testing.md#native-plans).

## Install

```bash
go get github.com/thesyncim/vibedb-ext
```

Requires Go 1.27 or newer.

## Documentation

- [Documentation Index](docs/README.md)
- [Architecture](docs/architecture.md) — snapshot registry, packed slots, scratch pooling, SIMD dispatch, and host hooks
- [API Reference](docs/api.md) — full extension catalog, SPI types, standalone helpers, and SQLSTATE error model
- [Testing & Benchmarks](docs/testing.md) — test matrix, build tags, fuzz targets, cross-builds, and benchmark reproduction

## Built-In Extensions

| Extension | Version | Schema | Scalar Functions | Batch Functions | Table Functions |
| --- | --- | --- | --- | --- | --- |
| `btree_gist` | `1.7` | `public` | — | — | — |
| `citext` | `1.6` | `public` | `citext_eq`, `citext_ne`, `citext_cmp`, `citext_hash` | `citext_eq`, `citext_cmp`, `citext_hash` | — |
| `daterange` | `1.0` | `public` | `daterange`, `lower`, `upper`, `lower_inf`, `upper_inf`, `isempty`, `daterange_contains_date`, `daterange_overlaps`, `daterange_contains_range` | `daterange_contains_date`, `daterange_overlaps` | — |
| `fuzzystrmatch` | `1.2` | `public` | `levenshtein`, `levenshtein_less_equal`, `soundex`, `dmetaphone`, `dmetaphone_alt` | `levenshtein`, `soundex` | — |
| `pg_compat_format` | `1.0` | `public` | `to_char` | `to_char` | — |
| `pg_stat_statements` | `1.11` | `public` | `pg_stat_statements_reset` | — | `pg_stat_statements` |
| `pg_trgm` | `1.6` | `public` | `similarity`, `word_similarity`, `show_trgm` | `similarity` | — |
| `pgcrypto` | `1.3` | `public` | `digest`, `hmac`, `gen_random_bytes`, `gen_random_uuid`, `gen_salt`, `crypt` | `digest` | — |
| `plpgsql` | `1.0` | `pg_catalog` | — | — | — |
| `unaccent` | `1.1` | `public` | `unaccent` | `unaccent` | — |
| `uuid-ossp` | `1.1` | `public` | `uuid_generate_v4`, `uuid_generate_v5`, `uuid_nil`, `uuid_ns_dns`, `uuid_ns_url`, `uuid_ns_oid`, `uuid_ns_x500` | `uuid_generate_v4` | — |
| `vector` | `0.8.0` | `public` | `l2_distance`, `cosine_distance`, `inner_product`, `l1_distance`, `vector_dims`, `vector_norm`, `colbert_maxsim`, `rrf_score` | `l2_distance`, `cosine_distance`, `inner_product`, `l1_distance`, `vector_norm` | — |

## Quickstart

```go
package main

import (
	"fmt"

	ext "github.com/thesyncim/vibedb-ext"
)

func main() {
	m := ext.NewManager()
	if err := m.CreateExtension("fuzzystrmatch", ext.CreateOptions{}); err != nil {
		panic(err)
	}
	out, kind, isNull, err := m.EvalScalar("levenshtein", nil, []ext.Arg{
		ext.TextArg([]byte("kitten")),
		ext.TextArg([]byte("sitting")),
	})
	if err != nil || isNull || kind != ext.KindInt64 {
		panic("unexpected evaluation result")
	}
	fmt.Println(ext.DecodeInt64(out)) // 3
}
```

### Host Integration Hooks

- **ColBERT MaxSim**: `colbert_maxsim` runs a built-in pure-Go scalar kernel by default; hosts can install a SIMD kernel via `ext.SetColBERTMaxSimFunc(fn)`. Pass `-tags nocolbert` to disable it.
- **`pg_stat_statements`**: implement `ext.StatStatementsProvider` (`Snapshot` and `Reset`) and bind it with `m.SetStatStatementsProvider(p)`, or register a lazy default with `ext.SetStatStatementsFactory(fn)`.
- **Off-heap scratch buffers**: construct a `vibemem.Allocator` with `ext.NewOffHeapAllocator(opts...)`, bind it with `m.SetAllocator(alloc)`, and acquire leases via `m.AcquireScratch(size)` (inherited across `m.Clone()`).

## Subpackages

### `github.com/thesyncim/vibedb-ext/statstatements`

Standalone, bounded, lock-sharded SQL execution statistics (`pg_stat_statements`), live session activity tracking (`pg_stat_activity`), and exact cluster-wide aggregation:

- **`NormalizeSQL`**: lexical SQL fingerprinting (comments, strings, dollar-quoted literals, numbers, booleans, positional params, `IN (...)` constant lists) with deterministic 64-bit `xxhash` `QueryID` and zero heap allocations on stack-sized buffers.
- **`Registry`**: 64 cache-line-padded shards (`golang.org/x/sys/cpu.CacheLinePad`) with wait-free RCU snapshot lookups, atomic latency histograms, online Welford mean/stddev tracking, and second-chance LRU eviction (exact global LRU when capacity `< 64`).
- **`ActivityTracker`**: thread-safe open-addressed session table implementing `ActivityProvider`, deriving live `TxAgeMs`/`QueryAgeMs` and ordering longest-running transactions first.
- **`MergeStatements` / `MergeActivity` / `ClusterAggregator`**: Chan's parallel Welford merge for exact combined mean/stddev across nodes, plus concurrent HTTP fan-out and cluster reset (`!noext` build tag).

### `github.com/thesyncim/vibedb-ext/multimodal`

Unified 4-modality cost planner and zero-allocation physical executor (`!noext`, with a minimal `noext` stub):

- **`PlanMultiModal`**: deterministic, `0 B/op, 0 allocs/op` cost-based selection across `MMPlanBSIPreFilterRaBitQ`, `MMPlanIVFRaBitQPostFilter`, `MMPlanHybridBP128RaBitQFusion`, `MMPlanGraphFirstExpand`, and `MMPlanVVR1Vamana`.
- **`MultiModalExecutor` / `MultiModalScratch`**: caller-owned and `memlife.Pool`-backed reusable scratch buffers running all 5 physical operators across `vibevec/hnsw`, `vibevec/hybrid`, `vibetin/pgfts`, and `vibegraph` at `0 B/op, 0 allocs/op` warm.

### `github.com/thesyncim/vibedb-ext/extops`

Storage-independent SQL extension dispatch metadata and zero-allocation similarity/sparsevec operator evaluators:

- **`UndefinedFunctionError`** (SQLSTATE `42883`), **`CustomFuncProvider`**, **`CustomFunc`**, **`BuiltinExtensionProvider`**, **`IsPGCoreExtFallback`**, **`IsSparseVecLiteral`**, **`IsDenseVecLiteral`**.
- **`TrgmOps`** (`%` match, `<->` distance, `Similarity`) and **`SparseVecOps`** (`<#>`, `<=>`, `<->`) evaluated through `vibetin/trgm` and `vibevec/sparsevec` at `0 B/op, 0 allocs/op` (`!noext`, with `noext` stubs).

### `github.com/thesyncim/vibedb-ext/indexcodec`

Storage-independent extension index metadata, option parsers, JSON extractors, and binary checksummed docID map codecs:

- **HNSW & VVR1**: `HNSWIndexMeta`, `HNSWCatalogFile`, `HNSWConfig`, `ParseHNSWMetricName`, `ParseHNSWQuantOptions`, `HNSWRBQLists`, `HNSWRBQNProbe`, `CmpHNSWSearchResult`, `ExtractVectorFromJSON`, `ParseHNSWQueryVectorParam`, and CRC32C-checksummed `VVRMAP01` codec (`AppendVVR1Map`, `DecodeVVR1Map`).
- **Range & Exclude**: `RangeIndexMeta`, `RangeCatalogFile`, `SentinelEqualityRange`, canonical length-framed JSON-pointer partition key encoder (`AppendExcludePartitionKey`), and SHA256-checksummed `VRMAP001` v2 codec (`AppendRangeExcludeMap`, `DecodeRangeExcludeMap`).
- **Sparsevec & Trigram**: `SparseIndexMeta`, `SparseCatalogFile`, `SparseMapMagic`, `ParseSparseQuant`, `NewSparseIndexConfig`, `TrgmIndexMeta`, `TrgmCatalogFile`, `TrgmMapMagic`.

### Testing, Benchmarking & Oracle Helpers

Zero-`vibedb`-dependency packages extracted from VibeDB's test, benchmark, and verification harnesses:

- **`github.com/thesyncim/vibedb-ext/alloctest`** (stdlib only): `PerRun` retries `testing.AllocsPerRun` until steady-state warm allocations settle (skips counting under `-race`).
- **`github.com/thesyncim/vibedb-ext/benchalloc`** (stdlib only): `Run` (cold/warm modes) and `Concurrent` (barrier-synchronized multi-stream batching) reporting unrounded `net-threads/batch`, `bytes/batch`, and `allocs/batch` metrics.
- **`github.com/thesyncim/vibedb-ext/benchstats`** (stdlib only): `DiskBytes` (allocated sector counts including sparse files on Unix, apparent size elsewhere) and `ProcessCPU` (user + system `getrusage` time on Unix, zero elsewhere).
- **`github.com/thesyncim/vibedb-ext/loopbackport`** (stdlib only): persistent loopback TCP port reservation (`Listen`, `Reserve`, `ReserveN`) in `[20000, 32768)` strictly below default OS ephemeral port ranges.
- **`github.com/thesyncim/vibedb-ext/sqloracle`** (stdlib + `vibekit/bytemap`): deterministic SQL schema/predicate/row generator and `database/sql` differential parity oracles (`ExecSchema`, `CheckTLP`, `CheckTLPGroupBy`, `CheckTLPJoin`, `CheckNoREC`, `RunTLPSeed`, `RunNoRECSeed`, `RunDQPSeed`, `RunDMLMaintenanceSeed`, `RunColumnarVsDocumentSeed`).
- **`github.com/thesyncim/vibedb-ext/tpch`** (stdlib + `vibekit/bytemap`): deterministic TPC-H dataset generator (`Generate`, `Config`, `DefaultTestConfig`, `DefaultBenchConfig`), 8-table DDL (`TableDDL`, `IndexDDL`), 14 analytical SQL queries with exact `big.Rat` reference evaluators (`Queries`), and `database/sql` helpers (`CreateTables`, `CreateIndexes`, `Load`, `ExecuteQuery`, `CompareResults`).

### `github.com/thesyncim/vibedb-ext/benchcorpus`

Deterministic JSON document corpus generator (`stdlib` only) extracted from `vibedb/internal/benchcorpus`:

- **`Key`**, **`Corpus`**, **`Generate`**, **`Document`**: fixed-width lexical keys (`doc:%08d`) and streaming/materialized deterministic JSON documents with optional fixed-length high-cardinality substitution (exact SHA-256 fixtures verified by `TestCorpusStableFixture`).

### `github.com/thesyncim/vibedb-ext/pgdump`

Pure-Go streaming PostgreSQL 16/17 `pg_dump` toolkit (`stdlib` + `vibekit/textscan`, optional `GOEXPERIMENT=simd` via `simd/archsimd`):

- **Streaming SQL splitter**: `StreamReader`, `NewStreamReader`, `ChunkKind` (`ChunkSQL`, `ChunkCopy`), `CopyHeader` with O(1) memory `ReadSlice` scanning and SIMD normal-byte acceleration on `amd64` (AVX2) and `arm64` (NEON).
- **Post-data statement classifier**: `DumpStmtClass` (`StmtBarrier`, `StmtNeutral`, `StmtPrimaryKey`, `StmtDeferred`) and token-based `ClassifyDumpStatement`.
- **Zero-allocation COPY TSV & array decoder**: `CopyField`, `CopyRowScratch`, `IsCopyTerminator`, `DecodeCopyRow`, `AppendPGArrayToJSON`.
- **Options & pgwire TCP import client**: `Options`, `Option`, `With*` builders, `ResolveOptions`, `Stats`, `Failure`, `Progress`, `PhasePostData`, `MaxRecordedFailures`, `ErrBulkUnsupported`, `ErrContinueOnErrorUnsupported`, `IsSkippableDumpError`, `TruncateSnippet`, `PGError`, `ImportPGWire`, `ImportPGWireConn`, `PingLocal`.

### `github.com/thesyncim/vibedb-ext/planner`

Zero-`vibedb`-dependency query planning, index/storage selection, predicate/projection analysis, and hypergraph DPccp join-order cost-based optimizer (33 production files, 14 test files) extracted from `vibedb/planner`:

- Uses only stdlib, `github.com/cespare/xxhash/v2`, `vibejson`, `vibejson/x/{byteview,jsoncmp}`, `vibekit/crc32c`, and `vibemem/memlife` (zero `unsafe`, zero CGO).

### `github.com/thesyncim/vibedb-ext/sql`

Standalone SQL lexer, parser, AST, normalizer, and prepared-statement front end (80 production files, 107 test files) extracted from `vibedb/sql`:

- Uses only stdlib, `vibeexpr/{pginput,sqldatetime}`, `vibejson/x/byteview`, `vibekit/{sequence,textscan}`, and `vibemem/memlife` (zero CGO; `parser_read_reuse.go` uses compile-time `unsafe.Sizeof` only for retention accounting).
- `fuzz_jsonb_window_test.go` remains in `vibedb` because it imports `vibedb/query`.

### Query Engine Subpackages (Tier 2A)

Zero-`store`, zero-`sql`, zero-new-dependency subsystems extracted from `vibedb/query`:

- **Root `ext` (`pg_to_char_num.go`)**: `AppendPGToCharNumber` and `PGNumberValue` (PostgreSQL `to_char` numeric/Roman/scientific formatting, sibling to `to_char.go`).
- **`github.com/thesyncim/vibedb-ext/asofwindow`**: `ASOFJoinInto` (`ASOFBackward`, `ASOFForward`, `ASOFNearest`), `SlidingMinMaxInto`, and `RangeWindowAggInto` (pure stdlib, `0 B/op` warm).
- **`github.com/thesyncim/vibedb-ext/jsonpath`**: `CompilePath`, `CompiledPath`, `PointerFromDotted`, and RFC 6901 escaping helpers (`vibejson`).
- **`github.com/thesyncim/vibedb-ext/graphfn`**: `Reader`, `Catalog`, `NamedGraph`, `Binding`, `LiveRouteReader`, `NodeCount`, and `AppendRouteJSON`.
- **`github.com/thesyncim/vibedb-ext/slab`**: `ByteSlabArena` (`memlife.TieredSlab`), `OrderedSlab` scalar codec/comparator (`vibejson/x/byteview`), and `PageLog` / `PageLogReader` (`memlife`, `spill`).
- **`github.com/thesyncim/vibedb-ext/pinnedjoin`**: lock-free copy-on-write `PinnedDimJoinCache`, noscan `PinnedDimTable`, and blocked Bloom filter (stdlib only).
- **`github.com/thesyncim/vibedb-ext/spool`**: bounded columnar `RelationSpool` arena/cell storage with pluggable `CompareJSONNumbers` seam (`memlife`, `vibejson/x/byteview`).
- **`github.com/thesyncim/vibedb-ext/filespill`**: bounded temporary-file run `Manager`, quota/cancel-enforced streaming writers, length-prefixed binary framing (`FrameReader`, `WriteFrame`), fail-closed `Decoder`, generic `ReduceRuns`, and `TakeSpan` (`vibekit/bytemap`, `vibejson/x/byteview`).
- **`github.com/thesyncim/vibedb-ext/fixpoint`**: `ApplyKernel` (CROSS/OUTER APPLY + memoization cache) and semi-naive `RecursiveFixpoint` (UNION ALL/DISTINCT with iteration/row/byte limits, `vibejson/x/byteview`).

### `github.com/thesyncim/vibedb-ext/cbo`

Pure cost-based optimizer engine extracted from `vibedb/query` (`cbo*.go`, `physical_plan_ir.go`) with zero `vibedb` imports:

- **Selectivity & access/join costing**: `OpenCBOStatsFromVSB1`, `CBOSelectivity`, `CBOSelectivityAND`, `CBOSelectivityANDWithFD`, `CBOSelectivityOR`, `ChooseAccessPath`, `ChooseAccessPathWithFD`, `ChooseJoinStrategy` over `vibecodec/vcs1` and `vibecodec/vsb1`.
- **Functional-dependency (VFD1) & BSI1/Roaring exact cardinality**: `FDGraph`, `PushEqPredicateViaVFD1`, `FilterVFD1EqViaDictAInto`, `EliminateRedundantFKJoins`, `BSITableIndex.EstimateExactCardinality`, `SOTACBOScratch` over `vibecodec/vdf1`, `vibedb-corpus/postings`, and `vibekit/pagechecksum`.
- **Join graph, DPsub/greedy ordering & PhysicalPlan IR**: `AnalyzeJoinGraphSOTA`, `AnalyzeSelectJoinGraph`, `SOTAStatementPlan.PlanFromSelect`, `OptimizeJoinOrder`, `OptimizeJoinOrderSOTA`, `BuildLEOPredShape`, `BuildSingleTablePlan`, `BuildTwoWayJoinPlan`, `PhysicalPlan` (fixed-capacity, pointer-free, `0 B/op` warm).

### `github.com/thesyncim/vibedb-ext/rbac`

Pure SQL role-based access control (RBAC) engine extracted from `vibedb/sql/driver` (`rbac*.go`) with zero `vibedb` imports:

- **Catalog snapshot & SHA-256 framed codec**: `RBACCatalogSnapshot`, `RBACRole`, `RBACGrant`, `RBACDefaultPrivilege`, `RBACObjectKind`, `EncodeCheckedRBACSnapshot`, `DecodeCheckedRBACSnapshot`, and `RoleMeta` (`AppendRoleMeta`, `DecodeRoleMeta`) backed by `vibejson` and `vibekit/settings`.
- **Transitive grant compiler & AST privilege extraction**: `CompileRBAC`, `CompileRBACWithOptions`, `CompiledRBAC` (O(1), `0 allocs/op` warm privilege lookup, `NOINHERIT`, `PUBLIC`, `CanSetRole`, `CanAuthenticate`, `CheckRoleAdmin`, `RoleInfos`), `ExtractStatementRBAC`, `ExtractStatementRBACWithVirtualCheck`, `IsRBACStatementKind`.
- **Copy-on-write DDL mutations & SCRAM-SHA-256**: `ApplyCreateRole`, `ApplyAlterRole`, `ApplyDropRole`, `ApplyGrant`, `ApplyRevoke`, `ApplyRemoveObjectGrants`, `ApplyRenameObjectGrants`, `HashSCRAMSHA256`, `FormatSCRAMSHA256`, `ParseSCRAMSHA256`, `NormalizeSCRAMPassword`, `ParseValidUntil`.
- **CAS persistence stores**: `RBACStore`, `MemoryRBACStore`, and crash-safe cross-process `FileRBACStore` using `vibekit/filelock` and `vibekit/pageio`.

### `github.com/thesyncim/vibedb-ext/sqlscalar`

Pure SQL scalar expression evaluation engine extracted from `vibedb/query` (13 of 19 `sql_scalar*.go` files plus pure supporting helpers: `regex_cache.go`, `scalar.go`, `scalar_container.go`, `semantic_cmp.go`, `sql_jsonb_ops.go`, `sql_pg_input.go`, `sql_array_shape.go`, `pg_parse_ident.go`) with zero `vibedb` imports:

- **Scalar values, exact decimal & integer math**: `Scalar`, `ScalarValue`, `CompareScalar`, `CompareScalarSQL`, `CompareSemantic`, `CompareJSONBScalars`, `Decimal` (reusable `scalardec.Decimal` wrapper with `qcell.AggregateBudget` accounting and positioned `ScalarDivisionByZeroError` / `ScalarNumericRangeError` / `ScalarAggregateBudgetError`), width-checked integer arithmetic, shifts, and `RoundNumberToInt64`.
- **Casts & built-in SQL functions**: `EvalCast`, `CastScalarInteger`, `CastScalarBoolean`, `CastScalarText`, `EvalFunc`, `BuiltinScalarFuncValueType`, `BuiltinScalarFuncRepresentation`, string/regexp (`CompiledPGRegexp` with bounded RE2 cache, `AppendRegexpReplace`, `AppendLower`/`Upper`/`ReplaceAll`/`Reverse`/`Pad`/`Initcap`/`Translate`), math, datetime/interval (`Clock` + `ReplayError`), JSON/JSONB (`EvalJSONBConcat`, `EvalJSONBDelete`, `AppendCanonicalJSONB`, `AppendJSONArrayAsPGArray`), `FormatPGType`, `ParsePGIdent`, `PGInputIsValid`, and `SQLArrayShape`.
- **Compiled node & CASE evaluation**: `State` (`EvalNodes`, `EvalUnary`, `EvalBinary`, `EvalCase`, `EvalCasePredicate`, `EvalPredicate`, `ResultCell`, `ResetEvalArena`, `ClearValues`) reusing caller-owned arenas at `0 allocs/op` warm. Optional runtime features plug in through `SequenceProvider`, `CatalogFuncProvider`, `SessionSettingProvider`, and `Host` (`nil` keeps pure evaluation self-contained).

See [Architecture](docs/architecture.md#statstatements-subpackage) and [API Reference](docs/api.md#package-statstatements) for details.

## Benchmarks

Measured on **Apple M4 Max** (`darwin/arm64`, `go1.27.0`, `GOEXPERIMENT=simd`, `GOMAXPROCS=2`, `-benchtime=250ms`, `-benchmem`). Reproduce with [docs/testing.md](docs/testing.md#benchmarks).

| Benchmark | ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| `BenchmarkManagerLookupScalar` | 88.81 | 0 | 0 |
| `BenchmarkManagerIsEnabled` | 173.5 | 0 | 0 |
| `BenchmarkManagerLookupScalarMixedCase` | 181.9 | 0 | 0 |
| `BenchmarkRegistryGetParallel` | 68.32 | 0 | 0 |
| `BenchmarkManagerRestore` | 77948 | 12046 | 32 |
| `BenchmarkVectorL21536F32SIMD` | 370.7 | 0 | 0 |
| `BenchmarkVectorL21536F32ScalarBaseline` | 1978 | 0 | 0 |
| `BenchmarkVectorCosine1536F32SIMD` | 693.3 | 0 | 0 |
| `BenchmarkVectorCosine1536F32ScalarBaseline` | 3170 | 0 | 0 |
| `BenchmarkVectorBatchCosine256x384` | 37269 | 0 | 0 |
| `BenchmarkLevenshteinASCII` | 52.36 | 0 | 0 |
| `BenchmarkLevenshteinUTF8` | 300.9 | 0 | 0 |
| `BenchmarkLevenshteinLessEqual` | 97.16 | 0 | 0 |
| `BenchmarkLevenshteinSoundexAndDMetaphone/Soundex` | 20.66 | 0 | 0 |
| `BenchmarkLevenshteinSoundexAndDMetaphone/DMetaphone` | 364.4 | 0 | 0 |
| `BenchmarkPGTrgmSimilarity` | 2345 | 0 | 0 |
| `BenchmarkUnaccentASCII` | 24.25 | 0 | 0 |
| `BenchmarkUnaccentPortugueseUTF8` | 502.5 | 0 | 0 |
| `BenchmarkUnaccentBatch256` | 54149 | 0 | 0 |
| `BenchmarkCitextCmpASCII` | 146.6 | 0 | 0 |
| `BenchmarkCitextCmpUTF8` | 967.4 | 0 | 0 |
| `BenchmarkPGCryptoDigestSHA256` | 445.3 | 0 | 0 |
| `BenchmarkPGCryptoHMACSHA256` | 955.8 | 0 | 0 |
| `BenchmarkUUIDGenerateV4` | 327.5 | 0 | 0 |
| `BenchmarkUUIDGenerateV5` | 444.6 | 0 | 0 |
| `BenchmarkDateRangeContainsDate` | 200.2 | 0 | 0 |
| `BenchmarkDateRangeOverlaps` | 302.5 | 0 | 0 |
| `BenchmarkDateRangeCanonicalize` | 302.7 | 0 | 0 |
| `BenchmarkToCharISODate` | 310.7 | 0 | 0 |
| `BenchmarkToCharFullTimestamp` | 1632 | 0 | 0 |

With `GOEXPERIMENT=simd` on Apple M4 Max (NEON), 1536-dim `float32` `l2_distance` is **5.34x faster** (`370.7` vs `1978 ns/op`) and `cosine_distance` is **4.57x faster** (`693.3` vs `3170 ns/op`), both at `0 B/op, 0 allocs/op`.

### Tier 3 Relational Execution Kernels (`filterterm`, `qcell`, `scalardec`, `setkernel`, `windowkernel`)

Pure-Go, zero-CGO, zero-`unsafe` query execution kernels extracted without adding any third-party dependencies:

- **`filterterm`** (`656` prod LOC): exact decimal ordering over validated JSON number spellings (`CompareValidatedJSONNumbers`, `ParseDecimal`, overflow-safe `int64` arithmetic) and WHERE conjunct `Term` definitions.
- **`qcell`** (`1,920` prod LOC): shared zero-alloc relational seam providing `Scalar`, `Cell`, pooled slab-backed pointer-free `Spool` (`SpoolCell` 24 B, 0 GC pointers), cooperative `CancelFlag`, `IntermediateBudget`/`AggregateBudget`, canonical exact-number hashing, `ExtremeOrder`, and pure-Go 16-way SWAR SwissTable matching.
- **`scalardec`** provides reusable arbitrary-precision decimal arithmetic (`+`, `-`, `*`, `/`, `%`, integer divide) with PostgreSQL display-scale preservation, half-away-from-zero division rounding and positioned errors. [Modulo benchmarks](docs/testing.md#exact-decimal-remainder) cover integer, fractional and wide operands.
- **`setkernel`** (`1,613` prod LOC): SwissTable H2 set-operation kernel (`UNION`, `INTERSECT`, `EXCEPT` with `ALL`/`DISTINCT`) and budgeted multi-node `SetTreeExecutor`.
- **`windowkernel`** (`5,652` prod LOC): single-owner SQL window-function kernel (`ROW_NUMBER`, `RANK`, `DENSE_RANK`, `LAG`, `LEAD`, `COUNT`, `SUM`, `AVG`, `MIN`, `MAX`, `NTILE`, `PERCENT_RANK`, `CUME_DIST`, `FIRST_VALUE`, `LAST_VALUE`, `NTH_VALUE`) with `PARTITION BY`, `ORDER BY`, `ROWS`/`GROUPS`/`RANGE` frames, `EXCLUDE`, `DISTINCT`, `FILTER`, `NULLS FIRST`/`LAST`, `IGNORE`/`RESPECT NULLS`, LSD radix sort, exact decimal accumulators, and parallel partition evaluation.

## License

MIT License — see [LICENSE](LICENSE).
