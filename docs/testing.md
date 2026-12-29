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
