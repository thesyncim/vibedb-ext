# Documentation

Documentation for `github.com/thesyncim/vibedb-ext`, a pure-Go, zero-CGO, zero-`unsafe` PostgreSQL-compatible extension pack built on [`vibekit`](https://github.com/thesyncim/vibekit) and [`vibemem`](https://github.com/thesyncim/vibemem).

- [Project Overview](../README.md) — extension matrix, quickstart, and measured benchmarks
- [Architecture](architecture.md) — copy-on-write snapshot lookup, packed `managerSlot`, zero-alloc scratch pooling, SIMD vector dispatch, and host hooks
- [API Reference](api.md) — complete extension catalog, SPI types, lifecycle methods, standalone helpers, and SQLSTATE error model
- [Testing & Benchmarks](testing.md) — verification matrix, build tags, fuzz targets, cross-compilation, and benchmark reproduction
