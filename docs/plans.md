# Native extension authoring

Use a typed rule for expressions that users can install or replace through
SQL. Use a linked kernel when the operation needs a Go algorithm, a vector
primitive or an application capability.

## Build a rule once

```go
package main

import (
    "fmt"
    ext "github.com/thesyncim/vibedb-ext"
    "github.com/thesyncim/vibedb-ext/plan"
)

type Cents int64

func main() {
    rule, err := plan.Binary(func(price, discount plan.Value[Cents]) plan.Value[Cents] {
        return price.Sub(discount).Max(price.Const(0))
    })
    if err != nil { panic(err) }

    cols := []ext.BatchColumn{
        {Kind: ext.KindInt64, Int64: []int64{30, 75, 120}},
        {Kind: ext.KindInt64, Int64: []int64{50}, Broadcast: true},
    }
    var out ext.BatchOutput
    if err := rule.EvalBatch(3, cols, &out); err != nil { panic(err) }
    fmt.Println(out.Int64) // [0 25 70]

    ddl, err := rule.SQL("net_price", false)
    if err != nil { panic(err) }
    fmt.Println(ddl)
}
```

The generated DDL works in a VibeDB build with `LANGUAGE plan`. After
installation, `SELECT net_price(75, 50)` returns 25. Pass `true` to
`SQL` for `CREATE OR REPLACE`. Names use lowercase ASCII identifiers of
at most 63 bytes. Input types and result type come from the expression.
Named Go domains prevent mixing incompatible values in the builder. SQL
stores their physical BIGINT or DOUBLE PRECISION representation.

`Unary` and `Binary` capture a DAG. Reusing an expression handle reuses
its node. The [conditional scoring example](../plan/differential_test.go)
uses a comparison and `Choose`. For mixed types or more arguments, use
`plan.Project` on a `vibeexpr.Program` with a numeric projection sink.
The verifier limits the DAG to 128 nodes and 32 input slots. Every
declared slot must appear. Plans are strict, so a NULL input produces a
NULL result, including under a branch. Integer arithmetic wraps at 64 bits.
Use checked application code when a domain must reject overflow.

## Execution and ownership

- The SQL body carries a checksummed expression frame or a named graph
  operation. The loader caps source length at 8 KiB, checks the entire
  frame and allows only pure scalar operations. Code pointers, parameter
  slots, hidden table inputs, filters, aggregates and optimizer assumptions
  cannot be supplied by a rule.
- The binder folds affine integer expressions to coefficients. It folds
  broadcast arguments into the constant term once per batch. Other numeric
  programs use the same verified IR in the portable evaluator or the host's
  code cache. `rule.Bind(cache)` returns a new program. The caller owns the
  cache and closes it after all execution has stopped.
- Inputs are immutable borrows until the call returns. Outputs use separate
  caller-owned storage. Reuse an `ext.BatchOutput` per worker, consume its
  values before the next call and inspect `Nulls` before reading a value.
  Variable-length text uses byte offsets. Broadcast columns hold one value
  and an optional single NULL flag. Setup and capacity growth can allocate.
- `plan.CommonFollowers("social")` counts distinct shared incoming sources.
  `plan.ShareFollower("social")` tests existence. SQL binds the name against
  the executing session. For an immutable VibeGraph image, `BindGraph`
  verifies incoming row order once, then pins the reader per call. IDs are
  ordinals scoped to that image. Close the reader after its final use.
  `SelectInto` on a bound existence plan appends only matching row indexes.
  See [shortlist](../examples/shortlist/main.go) for sparse vector scoring.

## Link trusted Go operations

```go
e := &ext.Extension{Name: "pricing", Version: "1.0"}
e.AddKernel("fee", ext.Int64Kernel(func(x Cents) Cents {
    return max(0, x/40)
}), ext.VolatilityImmutable)
ext.DefaultRegistry().MustRegister(e)
```

Register before opening the database. Run `CREATE EXTENSION pricing`
in each database that should expose `fee`. A linked callback executes
with the host process's privileges. Only link trusted code. It must handle
concurrent use, release its own resources and avoid retaining borrowed
data. Rebuild the binary to add another Go implementation. Only a
verified plan can be supplied dynamically.

| Example | What to reuse |
| --- | --- |
| [Pricing](../examples/pricing.go) | Named cents and basis points, tiered fees, mergeable weighted averages |
| [Ranking](../examples/ranking.go) | SIMD vector scoring, time decay and hybrid ranking |
| [Redaction](../examples/pii.go) | Borrowed text, predicates, masked token rows and early stop |
| [Events](../examples/events.go) | Injected policy, JSON validation, tag streaming and mergeable SLA counts |

The table functions are available via `Manager.LookupTable` and `Scan`.
The aggregate examples expose explicit Go state with `Add` and `Merge`.
They do not register new SQL aggregate syntax.
