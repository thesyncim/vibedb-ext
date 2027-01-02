# Testing & Benchmarks

Requires Go 1.27 or newer.

## Test Matrix

```bash
go vet ./...
go test -race -count=1 ./...
GOEXPERIMENT=simd go test -race -count=1 ./...
go test -tags nocolbert -count=1 ./...
go test -tags bufpoison -count=1 ./...
go test -tags noext -count=1 ./...
```

Note: `TestZeroAllocHotPaths` skips its strict allocation assertions when built with `-race`; run `go test -count=1 ./...` (or with `GOEXPERIMENT=simd`) to verify zero-allocation hot paths.

## Build Tags

| Tag | Effect |
| --- | --- |
| `GOEXPERIMENT=simd` | Enables Go 1.27 `simd/archsimd` vector kernels on `amd64` (AVX2) and `arm64` (NEON) |
| `nocolbert` | Replaces `colbert_maxsim` with a stub returning `ErrInvalidArgument` |
| `noext` | Excludes `statstatements/cluster.go` and switches `multimodal` and `extops` similarity/sparsevec evaluators to disabled stubs |
| `bufpoison` | Enables `vibekit/bufpoison.Fill` (`0xDB`) on reused byte scratch buffers without `-race` |
| `race` | Automatically enables `bufpoison` and skips strict zero-alloc assertions in tests |

## Runnable Examples

`example_test.go` covers `Manager.EvalScalar`, `Similarity`, `ParseDateRange`, `AppendToChar`, and `L2DistanceF32`. `statstatements/example_test.go` covers `NormalizeSQL`, `Registry`, `MergeStatements`, and `ActivityTracker`. `benchcorpus/example_test.go` covers `Corpus`. `pgdump/example_test.go` covers `StreamReader`, `ClassifyDumpStatement`, `DecodeCopyRow`, and `AppendPGArrayToJSON`:

```bash
go test -v -run '^Example' ./...
```

`planner/` tests run via `go test -race -count=1 ./planner` and `GOEXPERIMENT=simd go test -count=1 ./planner` (`planner/hypergraph_cbo_test.go` uses `github.com/thesyncim/vibedb-ext/alloctest` directly). `sql/` tests run via `go test -race -count=1 ./sql` and `GOEXPERIMENT=simd go test -count=1 ./sql`.

## Fuzz Targets

Five fuzz targets live in `fuzz_test.go`:

```bash
go test -run='^$' -fuzz=FuzzParseDateRange -fuzztime=2s .
go test -run='^$' -fuzz=FuzzParseVectorTextF32 -fuzztime=2s .
go test -run='^$' -fuzz=FuzzAppendToChar -fuzztime=2s .
go test -run='^$' -fuzz=FuzzLevenshtein -fuzztime=2s .
go test -run='^$' -fuzz=FuzzSimilarity -fuzztime=2s .
```

## Cross-Compilation Matrix

CI verifies five cross-compilation targets:

```bash
GOOS=linux GOARCH=amd64 GOEXPERIMENT=simd go build ./...
GOOS=linux GOARCH=arm64 go build ./...
GOOS=linux GOARCH=386 go build ./...
GOOS=windows GOARCH=386 go build ./...
GOOS=windows GOARCH=amd64 go build ./...
```

Additional local verification targets: `windows/arm64` and `darwin/arm64`.

## Benchmarks

Reproduce the Apple M4 Max benchmark table reported in [README.md](../README.md), and benchmark `statstatements` hot paths:

```bash
GOEXPERIMENT=simd go test -run='^$' -bench='.' -benchtime=250ms -benchmem .
go test -run='^$' -bench='.' -benchtime=250ms -benchmem ./statstatements
```

## Exact decimal remainder

`scalardec.Decimal` reuses the quotient and remainder buffers across calls.
Give each concurrent caller its own decimal workspace and reuse the output
slice. The remainder takes the dividend's sign and preserves the larger
display scale of the two operands.

```sh
GOEXPERIMENT=simd go test ./scalardec -run '^TestDecimalModuloReuse$' -bench '^BenchmarkDecimalModulo$' -cpu=1 -benchmem -benchtime=150ms -count=10
```

On an Apple M4 Max with Go 1.27.0, darwin/arm64, the median of ten warm
measurements was 62.28 ns for integer inputs, 90.32 ns for fractional inputs
and 193.2 ns for a 38-digit dividend. All three measured 0 B/op and
0 allocs/op. Growing the workspace for larger values can still allocate.

## Native plans

```sh
go test ./plan ./examples/...
go test -tags nojit ./plan ./examples/...
GOEXPERIMENT=simd go test -race ./...
GOEXPERIMENT=simd go test ./plan ./examples/shortlist -run '^$' -bench . -benchmem -count 3 -benchtime 250ms
go test ./plan -run '^$' -fuzz '^FuzzParse$' -fuzztime 10s
go test ./plan -run '^$' -fuzz '^FuzzAffine$' -fuzztime 10s
```

Apple M4 Max, darwin/arm64, Go 1.27.0, SIMD enabled. Each value is the
median of three 250 ms samples. All rows reported 0 B/op and 0 allocs/op.

| Warm operation | Median |
| --- | ---: |
| 1,024 integers, direct Go loop computing 3x + 7 | 312.7 ns |
| 1,024 integers, verified affine plan | 301.6 ns |
| 16,384 embeddings, 256 dimensions, score before graph selection | 335.7 µs |
| Same graph and embeddings, select before scoring | 94.4 µs |

The integer loops were close enough that their ordering can change across
runs. Graph selection retained one creator in 64 on a synthetic fixture.
Both search orders produced the same best ID and score. The result depends
on selectivity, degree distribution, vector width and cache locality.
Timings exclude compilation, graph construction, binding, workspace
growth and SQL materialization. The SQL integration tests live in
VibeDB under `examples/extensions` and `sql/driver`.
