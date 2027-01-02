# Architecture

`vibedb-ext` provides PostgreSQL-compatible extension lifecycle management and runtime evaluation functions in pure Go 1.27 with zero CGO and zero `"unsafe"` imports.

## Verified projections

The [plan package](plans.md) shares VibeDB's expression verifier, SQL types,
graph binding and column representation. Integer affine forms are reduced
once at load. Only exact modular arithmetic is reassociated. Other numeric
expressions use the shared code cache or portable evaluator. A live graph
is resolved from the statement's authorized catalog. A bound immutable
reader is pinned once per batch.

## Dependencies

`go.mod` uses stdlib, `github.com/cespare/xxhash/v2 v2.3.0`, `golang.org/x/sys v0.47.0`, and owned `thesyncim/*` modules:

- [`github.com/cespare/xxhash/v2`](https://github.com/cespare/xxhash) (`v2.3.0`)
  - Computes deterministic 64-bit `QueryID` fingerprints in `statstatements`.
- [`github.com/thesyncim/vibekit`](https://github.com/thesyncim/vibekit) (`v0.2.0`)
  - `bytemap.Table[V]` backs compile-time `Registry`, runtime `Manager` lookup snapshots, `statstatements.MergeStatements` deduplication maps, and `indexcodec.DecodeRangeExcludeMap`.
  - `bytemap.OrderedSlab` stores compact key and partition-key slabs decoded by `indexcodec.DecodeRangeExcludeMap`.
  - `crc32c.Table` checksums `VVRMAP01` ordinal maps in `indexcodec`.
  - `textscan.Lower` performs branch-free ASCII case folding for mixed-case function and extension lookups.
  - `bufpoison.Fill` overwrites reused byte scratch buffers under `-race` or `-tags bufpoison`.
- [`github.com/thesyncim/vibemem`](https://github.com/thesyncim/vibemem) (`v0.2.0`)
  - Exposes optional off-heap working buffer management via `NewOffHeapAllocator`, `AcquireScratch`, and `Manager.SetAllocator` / `Manager.AcquireScratch`.
  - `vibemem/memlife` provides `Pool` and `ReuseCap` for `multimodal.MultiModalScratch`.
- [`github.com/thesyncim/vibevec`](https://github.com/thesyncim/vibevec) (`v0.2.0`) — `hnsw`, `hybrid`, and `sparsevec` engines used by `multimodal`, `extops`, and `indexcodec`.
- [`github.com/thesyncim/vibetin`](https://github.com/thesyncim/vibetin) (`v0.1.0`) — `pgfts` and `trgm` engines used by `multimodal` and `extops`.
- [`github.com/thesyncim/vibegraph`](https://github.com/thesyncim/vibegraph) (`v0.2.0`) — CSR graph reader and traversal scratch used by `multimodal`.
- [`github.com/thesyncim/vibejson`](https://github.com/thesyncim/vibejson) (`v0.11.1`) — compiled JSON pointers and zero-copy `byteview` helpers used by `indexcodec` and `extops`.
- [`github.com/thesyncim/vibedb-corpus`](https://github.com/thesyncim/vibedb-corpus) (`v0.2.0`) — `rangeidx.DateRange` sentinel type used by `indexcodec`.
- `golang.org/x/sys` (`v0.47.0`)
  - `cpu.CacheLinePad` prevents false sharing across shards in `statstatements.Registry`.
- Indirect: `github.com/pierrec/lz4/v4` (`v4.1.28 // indirect`), pulled transitively by `vibevec` and `vibegraph`.

## Copy-on-Write Snapshot Registry and Manager

Both `Registry` and `Manager` separate rare write/DDL paths from wait-free read/evaluation hot paths:

- **`Registry`** (`registry.go`) stores an `atomic.Pointer[registrySnap]` containing a `bytemap.Table[uint32]` index and a dense `[]Extension` slice. Built-in extensions are lazily registered once via `sync.Once` on the first call to `DefaultRegistry()`.
- **`Manager`** (`manager.go`) serializes DDL mutations (`CreateExtension`, `DropExtension`, `DropExtensionIfExists`, `Restore`) with a `sync.Mutex` and publishes an immutable `managerSnapshot` via `atomic.Pointer[managerSnapshot]`.
- **`managerSlot`** packs four 1-based `uint16` indices (`installed`, `scalar`, `batch`, `table`) into a single pointer-free `uint64`. Each `bytemap.Table[managerSlot]` entry is 16 bytes, keeping hot-path `IsEnabled`, `LookupScalar`, `LookupBatch`, `LookupTable`, `EvalScalar`, and `EvalBatch` lock-free and `0 B/op, 0 allocs/op`.
- **Case-insensitive lookup** (`lookupName`) uses `idx.GetString(name)` directly for lowercase identifiers and only folds ASCII uppercase bytes into a stack-allocated `[128]byte` buffer when mixed case is present.
- **`Clone()`** (`manager_clone.go`) forks a `Manager` by copying the immutable snapshot pointer, the bound `StatStatementsProvider` pointer, and the bound `vibemem.Allocator` pointer.
- **`ManagerForImage(image)`** (`manager_image.go`) caches immutable `Manager` instances keyed by canonical JSON `Snapshot()` images in a `sync.Map` so repeated catalog generations build each extension set once.

## Dependency Resolution and Persistence

- `CreateExtension` validates requested versions, builds a topological install plan (with cycle detection via `depStateVisiting` / `depStatePlanned` flags in a local `bytemap.Table[uint8]`), invokes `OnEnable` callbacks with automatic reverse-order rollback on failure, and publishes the new snapshot atomically.
- `DropExtension` builds reverse dependency adjacency over the sorted installed slice, refuses drops with `SQLSTATE 2BP01` (`ErrDependentExtensions`) when `cascade` is false, and invokes `OnDisable` in reverse dependency order when cascading.
- `Snapshot` / `Restore` serialize installed extensions (`name`, `version`, `schema`) as canonical JSON with format version `1`. On any validation or `OnEnable` error, `Restore` leaves the prior manager state intact.

## Extension SPI

Every extension declares up to three execution interfaces (`types.go`):

1. **`ScalarFunc`** (`EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error)`) — appends encoded return bytes directly into caller-owned `dst`. `Manager.EvalScalar` enforces arity and `Strict` NULL propagation.
2. **`BatchFunc`** (`EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error`) — vectorized columnar evaluation with reusable `BatchOutput` buffers.
3. **`TableFunc`** (`Columns() []TableColumn`, `Scan(args []Arg, yield func(row []Arg) bool) error`) — streaming table-valued function projection (used by `pg_stat_statements`).

Scalar values are encoded with little-endian fixed-width helpers (`AppendBool`, `AppendInt64`, `AppendFloat64`, and matching `Decode*` functions).

## Zero-Allocation Scratch Pooling and Off-Heap Buffers

- **`scratchPool[T]`** (`pool.go`) wraps `sync.Pool` with optional initialization and reset hooks used by `levenshtein.go`, `pg_trgm.go`, `pgcrypto.go`, `uuid_ossp.go`, and `vector.go`.
- **`reuseCap`** resets pointer-free slices to `[:0]` when `cap(s) <= maxCap` and returns `nil` for oversized outliers so peak allocations do not stay pinned in pools.
- **`reuseBytes`** additionally calls `vibekit/bufpoison.Fill` when built with `-race` or `-tags bufpoison`.
- **`mem.go`** provides an optional bridge to `vibemem.Allocator` for callers that want off-heap scratch leases (`Manager.SetAllocator`, `Manager.AcquireScratch`) independent of Go's garbage collector.

## Host Callback and Interface Decoupling

To remain completely standalone with zero dependency on any host database engine, runtime integrations use minimal atomic hooks and interfaces:

- **ColBERT MaxSim (`bge_m3.go`, `colbert_stub.go`)**: `colbert_maxsim` defaults to a pure-Go scalar late-interaction MaxSim kernel (`defaultColBERTMaxSimF32`). Hosts can install a SIMD-accelerated implementation via `SetColBERTMaxSimFunc(ColBERTMaxSimFunc)`. Building with `-tags nocolbert` compiles `colbert_stub.go`, which disables `colbert_maxsim` at evaluation time.
- **RRF (`rrf.go`)**: `DefaultRRFK` is defined as `60.0` with no external dependency.
- **`pg_stat_statements` (`stat_statements.go`)**: hosts implement `StatStatementsProvider` (`Snapshot(StatSnapshotOptions) []StatStatementEntry`, `Reset()`) and bind it per `Manager` via `SetStatStatementsProvider`, or register a lazy default via `SetStatStatementsFactory`.

## Vector SIMD Dispatch

Vector distance and norm kernels dispatch between pure-Go scalar implementations (`vector_scalar.go`) and Go 1.27 `simd/archsimd` kernels compiled when `GOEXPERIMENT=simd` is enabled:

- `vector_simd_amd64.go` (`go1.27 && !go1.28 && goexperiment.simd && amd64`): AVX2 kernels exiting via `archsimd.ClearAVXUpperBits()`.
- `vector_simd_arm64.go` (`go1.27 && !go1.28 && goexperiment.simd && arm64`): NEON 128-bit kernels.

## Error Model

`Error` (`errors.go`) pairs a 5-character PostgreSQL SQLSTATE code (`SQLState()`) with a human-readable message, optional hint, and wrapped sentinel error (`Unwrap()`) for `errors.Is` / `errors.As`.

## `statstatements` Subpackage

Package `github.com/thesyncim/vibedb-ext/statstatements` provides standalone SQL statement statistics, live session activity tracking, and cluster-wide aggregation with zero dependency on the root `ext` package:

- **SQL Normalizer (`normalize.go`)**: single-pass lexical scanner into a caller/stack `[512]byte` buffer (`normalizeSQLInto`) capped at `MaxNormalizedQueryBytes` (4096). Strips `--` and nested `/* ... */` comments, normalizes literals/booleans/params (`'...'`, `E'...'`, `B'...'`, `X'...'`, `N'...'`, `U&'...'`, `$$...$$`, signed/unsigned/hex/scientific numbers, `TRUE`/`FALSE`, `$1`, `?`) into sequential placeholders (`$1`, `$2`, ...), collapses `IN (...)` constant lists while preserving subqueries, preserves double-quoted identifiers and `::` casts, and hashes via `xxhash.Sum64`.
- **RCU Sharded Registry (`registry.go`)**: allocates 64 cache-line-padded shards (`NumShards = 64`) when `maxStatements >= 64` (or 1 shard for exact global LRU in small-capacity configs). Each shard maintains an `atomic.Pointer[statSnapTable]` open-addressed table for wait-free, zero-allocation warm hits, lock-free atomic counters and 16-bucket latency histograms (`LatencyBucketBoundsUS`), per-entry Welford mean/`M2` updates, and second-chance LRU eviction on cold inserts.
- **Activity Tracker (`activity.go`)**: open-addressed hash table keyed by PID with backward-shift deletion (`Remove`), guarded by `sync.RWMutex`. `ActivitySnapshot` computes live `TxAgeMs` and `QueryAgeMs` and sorts longest-running sessions first.
- **Cluster Aggregation (`cluster.go`, `//go:build !noext`)**: `MergeStatements` deduplicates `(QueryID, DBName, UserName)` using `bytemap.Table[uint32]` and combines `(n, mean, M2)` with Chan's parallel Welford algorithm (reconstructing `M2` from `StdDevExecTimeNs` if omitted over JSON). `ClusterAggregator` fans out non-recursive HTTP queries (`/debug/v1/stat_statements?cluster=false&limit=0`, `/debug/v1/stat_activity?cluster=false`, `POST /debug/v1/stat_statements/reset?cluster=false`) with `DefaultPeerTimeout` (3s) and a 16 MiB per-peer response cap, reporting partial node failures in `NodeErrors`.

## `multimodal` Subpackage

Package `github.com/thesyncim/vibedb-ext/multimodal` provides the storage-independent 4-modality cost planner and executor extracted from VibeDB:

- **`PlanMultiModal`** (`planner.go`, `//go:build !noext`): evaluates cost across `MMPlanBSIPreFilterRaBitQ`, `MMPlanIVFRaBitQPostFilter`, `MMPlanHybridBP128RaBitQFusion`, `MMPlanGraphFirstExpand`, and `MMPlanVVR1Vamana` using stack-only value types (`0 B/op, 0 allocs/op`). Storage-specific BSI1 selectivity helpers remain in the host `query` adapter.
- **`MultiModalExecutor`** (`exec.go`, `//go:build !noext`): executes all five strategies with reusable `MultiModalScratch` buffers pooled via `vibemem/memlife.Pool` and cleared with `memlife.ReuseCap`.
- **`noext.go`** (`//go:build noext`): compiles minimal disabled stubs so `-tags noext` builds succeed cleanly.

## `extops` Subpackage

Package `github.com/thesyncim/vibedb-ext/extops` provides pure SQL extension dispatch metadata (`UndefinedFunctionError`, `CustomFuncProvider`, `CustomFunc`, `BuiltinExtensionProvider`, `IsPGCoreExtFallback`, `IsSparseVecLiteral`, `IsDenseVecLiteral`) and zero-allocation `TrgmOps` / `SparseVecOps` operator evaluators (`!noext`, with `noext` stubs).

## `indexcodec` Subpackage

Package `github.com/thesyncim/vibedb-ext/indexcodec` provides storage-independent metadata structs, option parsers, JSON-pointer vector/partition extractors, and binary checksummed docID map codecs for HNSW (`VVRMAP01` CRC32C), range/exclude (`VRMAP001` v2 SHA-256), sparsevec (`VSMAP001`), and trigram (`VTMAP001`) sidecar indexes.

## Test, Benchmark, and Oracle Subpackages

Six zero-`vibedb`-dependency helper packages sit alongside the extension pack:

- **`alloctest`, `benchalloc`, `benchstats`, `loopbackport`** (stdlib only): steady-state allocation assertions, unrounded batch/concurrent benchmark counters, platform disk/CPU counters (build-tagged `linux || darwin` with `!linux && !darwin` fallbacks), and persistent loopback port reservation below common OS ephemeral ranges (`[20000, 32768)`).
- **`sqloracle`** (stdlib + `vibekit/bytemap`): deterministic schema/predicate generator and differential SQL parity suites operating strictly over `database/sql`.
- **`tpch`** (stdlib + `vibekit/bytemap`): deterministic 8-table TPC-H generator, DDL, 14 SQL queries with exact `math/big.Rat` reference evaluators, and `database/sql` loader/comparator helpers.

## `benchcorpus` and `pgdump` Subpackages

- **`benchcorpus`** (stdlib only): deterministic JSON document generator with streaming (`Generate`) and materialized (`Corpus`) entry points, pinned by SHA-256 fixture digests.
- **`pgdump`** (stdlib + `vibekit/textscan`, optional `simd/archsimd`): storage-independent streaming PostgreSQL 16/17 dump toolkit comprising `StreamReader` (`bufio.Reader.ReadSlice`, zero token-size caps), Go 1.27 `GOEXPERIMENT=simd` normal-SQL byte scanning on `amd64` (AVX2 with `ClearAVXUpperBits()`) and `arm64` (NEON) with pure-Go scalar fallback, token-based `ClassifyDumpStatement`, zero-allocation COPY TSV/array decoders (`DecodeCopyRow`, `AppendPGArrayToJSON`), import options/helpers, and a standalone pgwire TCP client (`ImportPGWire`, `ImportPGWireConn`, `PingLocal`). Embedded `*sql.DB` execution (`copy.go`, `copy_values.go`, `importer.go`) remains in `vibedb` because it couples directly to `vibedb/sql` and `vibedb/sql/driver`.
- **`planner`** (stdlib + `cespare/xxhash/v2`, `vibejson`, `vibejson/x/{byteview,jsoncmp}`, `vibekit/crc32c`, `vibemem/memlife`): storage- and SQL-AST-independent query planner, access-path selector, and hypergraph DPccp cost-based join optimizer extracted verbatim from `vibedb/planner` (including `lane31k_planner_sql_bench_test.go`, rewritten to import `github.com/thesyncim/vibedb-ext/sql`).
- **`sql`** (stdlib + `vibeexpr/{pginput,sqldatetime}`, `vibejson/x/byteview`, `vibekit/{sequence,textscan}`, `vibemem/memlife`): standalone SQL lexer, parser, AST, normalizer, and prepared-statement front end extracted verbatim from `vibedb/sql` (`fuzz_jsonb_window_test.go` stays in `vibedb` because it imports `vibedb/query`). `parser_read_reuse.go` uses compile-time `unsafe.Sizeof` only for retention accounting.
