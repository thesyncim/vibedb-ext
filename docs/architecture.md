# Architecture

`vibedb-ext` provides PostgreSQL-compatible extension lifecycle management and runtime evaluation functions in pure Go 1.27 with zero CGO and zero `"unsafe"` imports.

## Dependencies

`go.mod` contains only two direct dependencies:

- [`github.com/thesyncim/vibekit`](https://github.com/thesyncim/vibekit) (`v0.2.0`)
  - `bytemap.Table[V]` backs both compile-time `Registry` and runtime `Manager` lookup snapshots.
  - `textscan.Lower` performs branch-free ASCII case folding for mixed-case function and extension lookups.
  - `bufpoison.Fill` overwrites reused byte scratch buffers under `-race` or `-tags bufpoison`.
- [`github.com/thesyncim/vibemem`](https://github.com/thesyncim/vibemem) (`v0.1.2`)
  - Exposes optional off-heap working buffer management via `NewOffHeapAllocator`, `AcquireScratch`, and `Manager.SetAllocator` / `Manager.AcquireScratch` with OS RSS reclamation and optional `-tags memguard` guard-page protection.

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
