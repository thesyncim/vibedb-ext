# API Reference

Package `ext` (`import ext "github.com/thesyncim/vibedb-ext"`).

## Native functions

[`ext.Kernel`](../kernel.go) combines `ScalarFunc`, `BatchFunc` and their
physical signature. `Extension.AddKernel` registers both entry points.
The [plan package](plans.md) implements the same interface for verified
projections and graph operations.

## Built-In Extension Matrix

| Extension | Version | Schema | Relocatable | Scalar Functions | Batch Functions | Table Functions |
| --- | --- | --- | --- | --- | --- | --- |
| `btree_gist` | `1.7` | `public` | yes | — | — | — |
| `citext` | `1.6` | `public` | yes | `citext_eq`, `citext_ne`, `citext_cmp`, `citext_hash` | `citext_eq`, `citext_cmp`, `citext_hash` | — |
| `daterange` | `1.0` | `public` | yes | `daterange`, `lower`, `upper`, `lower_inf`, `upper_inf`, `isempty`, `daterange_contains_date`, `daterange_overlaps`, `daterange_contains_range` | `daterange_contains_date`, `daterange_overlaps` | — |
| `fuzzystrmatch` | `1.2` | `public` | yes | `levenshtein`, `levenshtein_less_equal`, `soundex`, `dmetaphone`, `dmetaphone_alt` | `levenshtein`, `soundex` | — |
| `pg_compat_format` | `1.0` | `public` | yes | `to_char` | `to_char` | — |
| `pg_stat_statements` | `1.11` | `public` | yes | `pg_stat_statements_reset` | — | `pg_stat_statements` |
| `pg_trgm` | `1.6` | `public` | yes | `similarity`, `word_similarity`, `show_trgm` | `similarity` | — |
| `pgcrypto` | `1.3` | `public` | yes | `digest`, `hmac`, `gen_random_bytes`, `gen_random_uuid`, `gen_salt`, `crypt` | `digest` | — |
| `plpgsql` | `1.0` | `pg_catalog` | no | — | — | — |
| `unaccent` | `1.1` | `public` | yes | `unaccent` | `unaccent` | — |
| `uuid-ossp` | `1.1` | `public` | yes | `uuid_generate_v4`, `uuid_generate_v5`, `uuid_nil`, `uuid_ns_dns`, `uuid_ns_url`, `uuid_ns_oid`, `uuid_ns_x500` | `uuid_generate_v4` | — |
| `vector` | `0.8.0` | `public` | yes | `l2_distance`, `cosine_distance`, `inner_product`, `l1_distance`, `vector_dims`, `vector_norm`, `colbert_maxsim`, `rrf_score` | `l2_distance`, `cosine_distance`, `inner_product`, `l1_distance`, `vector_norm` | — |

## Registry and Manager

- `DefaultRegistry() *Registry` — lazily registers built-in extensions and returns the process-wide registry.
- `NewRegistry() *Registry` — creates an isolated empty registry.
- `(*Registry).Register(ext *Extension) error` / `MustRegister(ext *Extension)` — normalizes names to lowercase ASCII and publishes a new RCU snapshot.
- `NewManager() *Manager` / `NewManagerFromRegistry(reg *Registry) *Manager`
- `ManagerForImage(image string) (*Manager, error)` — cached immutable manager restored from canonical JSON snapshot (returns `nil, nil` for empty image).
- `(*Manager).Registry() *Registry`
- `(*Manager).Generation() uint64`
- `(*Manager).Clone() *Manager`
- `(*Manager).CreateExtension(name string, opts CreateOptions) error`
- `(*Manager).DropExtension(name string, cascade bool) error`
- `(*Manager).DropExtensionIfExists(name string, cascade bool) error`
- `(*Manager).IsEnabled(name string) bool`
- `(*Manager).Available() []AvailableExtension`
- `(*Manager).Installed() []InstalledExtension`
- `(*Manager).LookupScalar(name string) (*ScalarFuncDef, bool)`
- `(*Manager).LookupBatch(name string) (*BatchFuncDef, bool)`
- `(*Manager).LookupTable(name string) (*TableFuncDef, bool)`
- `(*Manager).EvalScalar(name string, dst []byte, args []Arg) ([]byte, Kind, bool, error)`
- `(*Manager).EvalBatch(name string, rows int, inputs []BatchColumn, out *BatchOutput) error`
- `(*Manager).Snapshot() ([]byte, error)` / `Restore(data []byte) error`

## Catalog Row Helpers

- `PGExtensionRow`, `PGAvailableExtensionRow`
- `(*Manager).PGExtensionRows() []PGExtensionRow`, `PGExtensionRows(m *Manager) []PGExtensionRow`
- `(*Manager).PGAvailableExtensionRows() []PGAvailableExtensionRow`, `PGAvailableExtensionRows(m *Manager) []PGAvailableExtensionRow`

## Host Hooks and Off-Heap Memory

- `const DefaultRRFK = 60.0`
- `type ColBERTMaxSimFunc func(query, doc []float32, dim int) float32`
- `SetColBERTMaxSimFunc(fn ColBERTMaxSimFunc)` — sets a custom MaxSim kernel (`nil` restores the built-in pure-Go scalar kernel).
- `StatSnapshotOptions`, `StatStatementEntry`, `StatStatementRow`
- `StatStatementsProvider` interface (`Snapshot(StatSnapshotOptions) []StatStatementEntry`, `Reset()`)
- `StatStatementsFactory` + `SetStatStatementsFactory(fn StatStatementsFactory)`
- `(*Manager).SetStatStatementsProvider(provider StatStatementsProvider)` / `StatStatementsProvider() StatStatementsProvider`
- `(*Manager).StatStatementRows(opts StatSnapshotOptions) ([]StatStatementRow, error)`
- `SnapshotStatStatementRows(provider StatStatementsProvider, opts StatSnapshotOptions) []StatStatementRow`
- `(*Manager).ResetStatStatements() error`
- `NewOffHeapAllocator(opts ...vibemem.Option) *vibemem.Allocator`
- `AcquireScratch(alloc *vibemem.Allocator, size int) (vibemem.Lease, error)`
- `(*Manager).SetAllocator(alloc *vibemem.Allocator)` / `Allocator() *vibemem.Allocator` / `AcquireScratch(size int) (vibemem.Lease, error)`

## SPI Types and Value Codecs

- Types: `Kind`, `Volatility`, `Arg`, `ScalarFunc`, `ScalarFuncFunc`, `ScalarFuncDef`, `BatchColumn`, `BatchOutput`, `BatchFunc`, `BatchFuncFunc`, `BatchFuncDef`, `TableColumn`, `TableFunc`, `TableFuncDef`, `Extension`, `CreateOptions`, `AvailableExtension`, `InstalledExtension`
- Constructors: `NullArg()`, `BoolArg(bool)`, `Int64Arg(int64)`, `Float64Arg(float64)`, `TextArg([]byte)`, `BytesArg([]byte)`, `UUIDArg([]byte)`, `Vector32Arg([]float32)`, `Vector64Arg([]float64)`
- Codecs: `AppendBool`/`DecodeBool`, `AppendInt64`/`DecodeInt64`, `AppendFloat64`/`DecodeFloat64`

## Direct Go Helpers

### `citext`
- `CitextEq(a, b []byte) bool`
- `CitextCmp(a, b []byte) int`
- `CitextHash(a []byte) int64`

### `daterange`
- `DateRange` struct with `AppendCanonical(dst []byte) []byte`, `ContainsDate(day int32) bool`, `Overlaps(other DateRange) bool`, `ContainsRange(other DateRange) bool`
- `ParseISODate(b []byte) (int32, error)` / `AppendISODate(dst []byte, days int32) []byte`
- `NewDateRange(lower int32, lowerInf bool, upper int32, upperInf bool, lowerInc, upperInc bool) (DateRange, error)`
- `ParseDateRange(b []byte) (DateRange, error)`

### `fuzzystrmatch`
- `Levenshtein(a, b []byte) int`
- `LevenshteinWeighted(a, b []byte, insCost, delCost, subCost int) int`
- `LevenshteinLessEqual(a, b []byte, maxD int) int`
- `AppendSoundex(dst, src []byte) []byte`
- `AppendDMetaphone(dst, src []byte) []byte`
- `AppendDMetaphoneAlt(dst, src []byte) []byte`

### `pg_trgm`
- `Similarity(a, b []byte) float64`
- `WordSimilarity(query, text []byte) float64`
- `AppendShowTrgm(dst, s []byte) []byte`

### `pgcrypto`
- `AppendDigest(dst, data, alg []byte) ([]byte, error)`
- `AppendHMAC(dst, data, key, alg []byte) ([]byte, error)`
- `PBKDF2HMACSHA256(out, password, salt []byte, iterations int) error`
- `AppendGenSalt(dst, alg []byte, hasIter bool, iter int64) ([]byte, error)`
- `AppendCrypt(dst, password, salt []byte) ([]byte, error)`

### `to_char`
- `ParsedDateTime`, `ParseDateTime(b []byte) (ParsedDateTime, error)`
- `AppendToChar(dst, input, format []byte) ([]byte, error)`
- `AppendToCharParsed(dst []byte, dt ParsedDateTime, format []byte) []byte`

### `unaccent`
- `AppendUnaccent(dst, src []byte) []byte`
- `AppendUnaccentLower(dst, src []byte) []byte`

### `uuid-ossp`
- `UUIDNamespaceDNS`, `UUIDNamespaceURL`, `UUIDNamespaceOID`, `UUIDNamespaceX500`
- `AppendUUIDv4(dst []byte) []byte`
- `AppendUUIDv5(dst []byte, ns [16]byte, name []byte) []byte`
- `ParseUUID(arg Arg) ([16]byte, error)`

### `vector`
- `ParseVectorTextF32(dst []float32, text []byte) ([]float32, error)`
- `L2DistanceF32`, `CosineDistanceF32`, `InnerProductF32`, `L1DistanceF32`, `VectorNormF32`
- `L2DistanceF64`, `CosineDistanceF64`, `InnerProductF64`, `L1DistanceF64`, `VectorNormF64`

## Errors and SQLSTATE Codes

- `Error` struct with `Code`, `Message`, `Hint`, `Err`, `Error()`, `Unwrap()`, `SQLState()`
- SQLSTATE constants: `SQLStateFeatureNotSupported` (`0A000`), `SQLStateUndefinedFile` (`58P01`), `SQLStateDuplicateObject` (`42710`), `SQLStateUndefinedObject` (`42704`), `SQLStateDependentObjects` (`2BP01`), `SQLStateInvalidParamValue` (`22023`), `SQLStateDataException` (`22000`), `SQLStateInvalidTextRepr` (`22P02`)
- Sentinel errors: `ErrExtensionNotAvailable`, `ErrExtensionExists`, `ErrExtensionNotFound`, `ErrDependentExtensions`, `ErrDependencyCycle`, `ErrInvalidExtensionVersion`, `ErrInvalidExtensionName`, `ErrInvalidArgument`, `ErrDimensionMismatch`, `ErrFunctionNotFound`

## Package `statstatements`

`import "github.com/thesyncim/vibedb-ext/statstatements"`

### Normalization
- `const MaxNormalizedQueryBytes = 4096`
- `NormalizeSQL(sql string) (string, uint64)`
- `QueryID(normalized string) uint64`

### Registry and Snapshots
- `const DefaultMaxStatements = 5000`, `const NumShards = 64`
- `var LatencyBucketBoundsUS`, `const LatencyBucketCount`
- `SortOrder`: `SortByTotalTime`, `SortByMeanTime`, `SortByCalls`, `SortByRows`, `SortByErrors`, `SortByMaxTime`
- `ParseSortOrder(raw string) (SortOrder, error)`
- Types: `Observation`, `StatementStat`, `SnapshotOptions`, `RegistrySummary`
- `NewRegistry(maxStatements int) *Registry`
- `(*Registry).MaxStatements() int`
- `(*Registry).Record(obs Observation) uint64`
- `(*Registry).RecordQuery(dbName, userName, sql string, d time.Duration, rows int64, err error) uint64`
- `(*Registry).Snapshot(opts SnapshotOptions) []StatementStat`
- `(*Registry).SummarySnapshot() RegistrySummary`
- `(*Registry).Reset()`

### Live Session Activity
- Types: `ActivityEntry`, `ActivityProvider`, `ActivityProviderFunc`, `ActivityTracker`
- `NewActivityTracker(node string) *ActivityTracker`
- `(*ActivityTracker).Upsert(entry ActivityEntry)`
- `(*ActivityTracker).Remove(pid int64)`
- `(*ActivityTracker).ActivitySnapshot(ctx context.Context) ([]ActivityEntry, error)`

### Cluster Aggregation (`!noext`)
- `const DefaultPeerTimeout = 3 * time.Second`
- `MergeStatements(snapshots [][]StatementStat, opts SnapshotOptions) []StatementStat`
- `MergeActivity(snapshots [][]ActivityEntry) []ActivityEntry`
- Types: `ClusterAggregatorConfig`, `ClusterStatementsResult`, `ClusterActivityResult`, `ClusterAggregator`
- `NewClusterAggregator(cfg ClusterAggregatorConfig) *ClusterAggregator`
- `(*ClusterAggregator).CollectStatements(ctx context.Context, opts SnapshotOptions) ClusterStatementsResult`
- `(*ClusterAggregator).CollectActivity(ctx context.Context) ClusterActivityResult`
- `(*ClusterAggregator).ResetCluster(ctx context.Context) map[string]string`

## Package `multimodal`

`import "github.com/thesyncim/vibedb-ext/multimodal"` (`!noext`, with minimal `noext` stubs).

- `MultiModalStrategy`: `MMPlanBSIPreFilterRaBitQ`, `MMPlanIVFRaBitQPostFilter`, `MMPlanHybridBP128RaBitQFusion`, `MMPlanGraphFirstExpand`, `MMPlanVVR1Vamana`
- `var ErrNoMultiModalEngine`
- Types: `MultiModalQuerySpec`, `MultiModalCostParams`, `MultiModalPlanChoice`, `MultiModalQuery`, `MultiModalExecutor`, `MultiModalScratch`
- `DefaultMultiModalCostParams() MultiModalCostParams`
- `MeasureRoaringSelectivity(mask interface{ Count() uint64 }, corpusRows uint64) (uint64, float64)`
- `MeasureBP128TermSelectivity(idx *pgfts.BP128Index, term []byte) (uint64, float64)`
- `PlanMultiModal(spec MultiModalQuerySpec, params MultiModalCostParams) MultiModalPlanChoice`
- `NewMultiModalScratch() *MultiModalScratch`, `AcquireMultiModalScratch() *MultiModalScratch`, `(*MultiModalScratch).Release()`
- `(*MultiModalExecutor).ExecuteInto(q *MultiModalQuery, sc *MultiModalScratch) ([]hybrid.Hit, MultiModalPlanChoice, error)`
- `(*MultiModalExecutor).ExecuteForcedInto(strategy MultiModalStrategy, q *MultiModalQuery, sc *MultiModalScratch) ([]hybrid.Hit, error)`

## Package `extops`

`import "github.com/thesyncim/vibedb-ext/extops"`.

- `UndefinedFunctionError` (`SQLState() string` returns `"42883"`)
- Interfaces: `CustomFuncProvider`, `CustomFunc`
- `BuiltinExtensionProvider(name string) string`, `IsPGCoreExtFallback(name string) bool`
- `IsSparseVecLiteral(b []byte) bool`, `IsDenseVecLiteral(b []byte) bool`
- `VectorOp`: `VectorOpInnerProduct`, `VectorOpCosineDist`, `VectorOpL2Dist`
- `const DefaultTrgmSimilarityThreshold float32 = 0.3`
- `TrgmOps` (`!noext`, `noext` stub): `SetThreshold`, `Threshold`, `Similarity`, `Matches`, `Distance`
- `SparseVecOps` (`!noext`, `noext` stub): `EvalBinaryOp(op VectorOp, aBytes, bBytes []byte) (val float64, valid bool, err error)`

## Package `indexcodec`

`import "github.com/thesyncim/vibedb-ext/indexcodec"`.

- **HNSW / VVR1**: `HNSWCatalogSidecarFilename`, `HNSWMaxEfSearch`, `HNSWMapMagic`, `VVR1MapMagic`, `HNSWIndexMeta`, `HNSWCatalogFile`, `HNSWConfig`, `ParseHNSWMetricName`, `ParseHNSWQuantName`, `ParseHNSWQuantAndRBQ`, `ParseHNSWQuantOptions`, `HNSWRBQLists`, `HNSWRBQNProbe`, `CmpHNSWSearchResult`, `ExtractVectorFromJSON`, `ParseHNSWQueryVectorParam`, `AppendVVR1Map`, `DecodeVVR1Map`
- **Range / Exclude**: `RangeCatalogSidecarFilename`, `SidecarMapHeaderSize`, `RangeExcludeMapVersion`, `MaxSidecarMapDocID`, `RangeMapMagic`, `SentinelEqualityRange`, `RangeIndexMeta`, `RangeCatalogFile`, `RangeExcludeMapEntry`, `AppendExcludePartitionKey`, `AppendRangeExcludeMap`, `DecodeRangeExcludeMap`
- **Sparsevec**: `SparseCatalogSidecarFilename`, `SparseMapMagic`, `SparseIndexMeta`, `SparseCatalogFile`, `ParseSparseQuant`, `NewSparseIndexConfig`
- **Trigram**: `TrgmCatalogSidecarFilename`, `TrgmMapMagic`, `TrgmIndexMeta`, `TrgmCatalogFile`

## Package `alloctest`

`import "github.com/thesyncim/vibedb-ext/alloctest"` (stdlib only).

- `PerRun(runs int, f func()) float64` — steady-state `testing.AllocsPerRun` retrying until transient process allocations settle; under `-race`, executes `f` without counting.

## Package `benchalloc`

`import "github.com/thesyncim/vibedb-ext/benchalloc"` (stdlib only).

- `Run(b *testing.B, warm bool, run func())` — runs cold (`b.Loop`) or warmed batch measurements reporting `net-threads/batch`, `bytes/batch`, and `allocs/batch`.
- `Concurrent(b *testing.B, n int, run func(int) error)` — barrier-synchronized `n`-stream batch benchmark reporting the same unrounded counters.

## Package `benchstats`

`import "github.com/thesyncim/vibedb-ext/benchstats"` (stdlib only).

- `DiskBytes(info fs.FileInfo) int64` — allocated block bytes (`st.Blocks * 512`) on Linux/macOS, falling back to `info.Size()`.
- `ProcessCPU() time.Duration` — process user + system CPU time via `syscall.Getrusage` on Linux/macOS, `0` elsewhere.

## Package `loopbackport`

`import "github.com/thesyncim/vibedb-ext/loopbackport"` (stdlib only).

- `const Low = 20000`, `const High = 32768`, `var ErrExhausted`
- `Listen(listen func(network, address string) (net.Listener, error)) (net.Listener, error)`
- `Reserve() (string, error)`
- `ReserveN(count int) ([]string, error)`

## Package `sqloracle`

`import "github.com/thesyncim/vibedb-ext/sqloracle"` (stdlib + `vibekit/bytemap`).

- Generator & types: `ColType` (`ColInteger`, `ColNumeric`, `ColString`, `ColBoolean`), `Column`, `Index`, `Table`, `Schema`, `Generator`, `NewGenerator(seed uint64) *Generator`, `Predicate`, `Discrepancy`
- Schema & oracles: `ExecSchema`, `CheckTLP`, `CheckTLPGroupBy`, `CheckTLPJoin`, `CheckNoREC`, `RunTLPSeed`, `RunNoRECSeed`, `RunDQPSeed`, `RunDMLMaintenanceSeed`, `RunColumnarVsDocumentSeed`

The columnar oracle requests `EXPLAIN (FORMAT JSON)` for the aggregate probe.
The sole input of the aggregate must scan `items` with `Access Path` set to
`columnar_scan`. The oracle compares results against
both indexed and unindexed document tables.

## Package `tpch`

`import "github.com/thesyncim/vibedb-ext/tpch"` (stdlib + `vibekit/bytemap`).

- Schema & generation: `TableDDL`, `IndexDDL`, `Config`, `DefaultTestConfig`, `DefaultBenchConfig`, `Region`, `Nation`, `Supplier`, `Customer`, `Part`, `PartSupp`, `Order`, `LineItem`, `DataSet`, `Generate`
- Queries & comparison: `ColKind` (`ColString`, `ColInt`, `ColNumeric`, `ColApproxNumeric`), `QuerySpec`, `Queries`, `CreateTables`, `CreateIndexes`, `Load`, `ExecuteQuery`, `CompareResults`

## Package `benchcorpus`

`import "github.com/thesyncim/vibedb-ext/benchcorpus"` (stdlib only).

- `type Document struct { Key string; JSON []byte }`
- `Key(i int) string`
- `Corpus(n int, highCardinality bool) []Document`
- `Generate(n int, highCardinality bool, visit func(Document) error) error`

## Package `pgdump`

`import "github.com/thesyncim/vibedb-ext/pgdump"` (stdlib + `vibekit/textscan`, optional `simd/archsimd`).

- **Options & errors**: `DefaultBatchSize`, `DefaultMaxBatchBytes`, `DefaultInsertBatchRows`, `DefaultMaxDeferredBytes`, `PhasePostData`, `MaxRecordedFailures`, `ErrContinueOnErrorUnsupported`, `ErrBulkUnsupported`, `Stats`, `Failure`, `Progress`, `Options`, `Option`, `WithBatchSize`, `WithMaxBatchBytes`, `WithInsertBatchRows`, `WithSkipUnsupported`, `WithBulk`, `WithMaxDeferredBytes`, `WithContinueOnError`, `WithOnFailure`, `WithOnSkipped`, `WithProgress`, `ResolveOptions`, `IsSkippableDumpError`, `TruncateSnippet`
- **Streaming splitter**: `ChunkKind` (`ChunkSQL`, `ChunkCopy`), `CopyHeader`, `StreamReader`, `NewStreamReader` (`BytesRead`, `ReadCopyLine`, `NextStatement`)
- **Post-data classifier**: `DumpStmtClass` (`StmtBarrier`, `StmtNeutral`, `StmtPrimaryKey`, `StmtDeferred`), `ClassifyDumpStatement`
- **COPY TSV & array decoding**: `CopyField`, `CopyRowScratch` (`Reset`), `IsCopyTerminator`, `DecodeCopyRow`, `AppendPGArrayToJSON`
- **pgwire TCP client**: `PGError`, `ImportPGWire`, `ImportPGWireConn`, `PingLocal`

## Package `planner`

`import "github.com/thesyncim/vibedb-ext/planner"`

Extracted verbatim from `vibedb/planner` (33 production files, zero `vibedb` dependencies, zero CGO, zero `unsafe`). Covers query plan representation, storage/index access path selection, predicate/projection analysis, cardinality estimation, and hypergraph DPccp join-order cost-based optimization.

## Package `sql`

`import "github.com/thesyncim/vibedb-ext/sql"`

`TableRef.ColumnAliasPos` gives the byte offset of the opening parenthesis
when `ColumnAliasCount` is nonzero. Binders can point diagnostics at the
list even when the relation contains a nested query or comments.

Extracted verbatim from `vibedb/sql` (80 production files, zero `vibedb` dependencies, zero CGO; `parser_read_reuse.go` uses compile-time `unsafe.Sizeof` only). Covers the PostgreSQL-compatible SQL lexer, parser, AST, expression/date/time literal parsing, DDL/DML/query normalization, and prepared-statement reuse accounting.
