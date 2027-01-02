# Documentation

Documentation for `github.com/thesyncim/vibedb-ext` (root package `ext` and subpackages `plan`, `statstatements`, `multimodal`, `extops`, `indexcodec`, `alloctest`, `benchalloc`, `benchstats`, `loopbackport`, `sqloracle`, `tpch`, `benchcorpus`, `pgdump`, `planner`, and `sql`), a pure-Go, zero-CGO PostgreSQL-compatible extension pack built on owned `thesyncim/*` modules (`vibekit`, `vibemem`, `vibevec`, `vibetin`, `vibegraph`, `vibejson`, `vibeexpr`, and `vibedb-corpus`).

- [Native plans](plans.md) for verified expressions, graph selection, and linked Go kernels
- [Project Overview](../README.md) — extension matrix, `statstatements` subpackage, quickstart, and measured benchmarks
- [Architecture](architecture.md) — copy-on-write snapshot lookup, packed `managerSlot`, zero-alloc scratch pooling, SIMD vector dispatch, host hooks, and `statstatements` RCU design
- [API Reference](api.md) — complete extension catalog, SPI types, lifecycle methods, standalone helpers, `statstatements` API, and SQLSTATE error model
- [Testing & Benchmarks](testing.md) — verification matrix, build tags, examples, fuzz targets, cross-compilation, and benchmark reproduction
