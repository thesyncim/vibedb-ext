// Package cbo implements the cost-based optimizer (CBO) selectivity estimator,
// functional-dependency (VFD1) rewrite engine, BSI1/Roaring exact
// multi-predicate cardinality estimator, join-graph analyzer, bushy DPsub /
// greedy join-order optimizer, and fixed-capacity pointer-free physical plan IR.
//
// All hot planning paths use caller-owned or pooled pointer-free scratch buffers
// so warm re-planning runs with zero heap allocations.
package cbo
