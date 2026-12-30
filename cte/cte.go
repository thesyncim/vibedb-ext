package cte

import (
	"fmt"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

// ColumnAliasArityError is the runtime-schema counterpart of the parser's
// known-arity diagnostic. Wildcard expansion is deliberately resolved by the
// prepared child statement, then checked before any source is opened.
type ColumnAliasArityError struct {
	Name    string
	Aliases int
	Outputs int
	Pos     int
}

func (e *ColumnAliasArityError) Error() string {
	return fmt.Sprintf("query: common table expression %q has %d column aliases but its query has %d outputs", e.Name, e.Aliases, e.Outputs)
}

// Position returns the byte offset of the offending column alias.
func (e *ColumnAliasArityError) Position() int {
	if e == nil {
		return 0
	}
	return e.Pos
}

// ExecutionMode classifies how a CTE reference is evaluated.
type ExecutionMode uint8

const (
	ReferenceLocal ExecutionMode = iota
	SharedMaterialized
	Independent
	Fused
)

// String returns the explain label for m.
func (m ExecutionMode) String() string {
	switch m {
	case SharedMaterialized:
		return "materialized"
	case Independent:
		return "not-materialized"
	case Fused:
		return "fused"
	default:
		return "reference-local"
	}
}

// ReachableSet tracks *sqlast.SelectStmt pointers reachable from a root query
// without heap allocation for up to 16 entries.
type ReachableSet struct {
	inline [16]*sqlast.SelectStmt
	n      int
	extra  []*sqlast.SelectStmt
}

// Add inserts q if not already present and reports whether it was added.
func (r *ReachableSet) Add(q *sqlast.SelectStmt) bool {
	if r.Has(q) {
		return false
	}
	if r.n < len(r.inline) {
		r.inline[r.n] = q
		r.n++
		return true
	}
	r.extra = append(r.extra, q)
	return true
}

// Has reports whether q is in r.
func (r *ReachableSet) Has(q *sqlast.SelectStmt) bool {
	for i := 0; i < r.n; i++ {
		if r.inline[i] == q {
			return true
		}
	}
	for _, p := range r.extra {
		if p == q {
			return true
		}
	}
	return false
}

// CollectReachable returns all CTE and derived SelectStmt nodes reachable from
// root following executable query edges.
func CollectReachable(root *sqlast.SelectStmt) ReachableSet {
	var seen ReachableSet
	if root == nil || root.With == nil {
		return seen
	}
	var queueBuf [16]*sqlast.SelectStmt
	queue := queueBuf[:1]
	queue[0] = root
	enqueue := func(q *sqlast.SelectStmt) {
		if q == nil || q == root {
			return
		}
		if !seen.Add(q) {
			return
		}
		queue = append(queue, q)
	}
	var walkSet func(e *sqlast.SetExpr)
	walkSet = func(e *sqlast.SetExpr) {
		if e == nil {
			return
		}
		switch e.Kind {
		case sqlast.SetSelectExpr:
			enqueue(e.Select)
		case sqlast.SetTableExpr:
			if e.Table != nil && (e.Table.Ref.Kind == sqlast.RelationCTE || e.Table.Ref.Kind == sqlast.RelationDerived) {
				enqueue(e.Table.Ref.Query)
			}
		case sqlast.SetBinaryExpr:
			walkSet(e.Left)
			walkSet(e.Right)
		case sqlast.SetGroupExpr:
			walkSet(e.Child)
		}
	}
	for head := 0; head < len(queue); head++ {
		cur := queue[head]
		if cur.Set != nil {
			walkSet(cur.Set.Root)
		}
		for i := range cur.From {
			ref := &cur.From[i]
			if ref.Kind == sqlast.RelationCTE || ref.Kind == sqlast.RelationDerived {
				enqueue(ref.Query)
			}
		}
		_ = sqlast.EachSubquery(cur, func(sub *sqlast.SelectStmt) error {
			enqueue(sub)
			return nil
		})
	}
	return seen
}

// ConjunctivePredicate reports whether expr is nil or a pure conjunction of
// subquery-free leaf predicates.
func ConjunctivePredicate(expr *sqlast.Expr) bool {
	if expr == nil {
		return true
	}
	if expr.Subquery != nil {
		return false
	}
	if len(expr.Kids) == 0 {
		return true
	}
	if expr.Kind != sqlast.ExprAnd {
		return false
	}
	for _, kid := range expr.Kids {
		if !ConjunctivePredicate(kid) {
			return false
		}
	}
	return true
}

// RequiresCatalog reports whether tree requires a coherent multi-table database
// catalog rather than a single table snapshot.
func RequiresCatalog(tree *sqlast.SelectStmt) bool {
	scan := catalogScan{}
	if scan.selectStmt(tree) {
		return true
	}
	// A physical predicate subquery beneath a source-free root cannot be rebound
	// from one table snapshot: the root has no table identity to match.
	var driveBuf [8]*sqlast.SelectStmt
	return scan.first != "" && scan.first != DrivingTable(tree, driveBuf[:0])
}

func selectStmtSeen(visited []*sqlast.SelectStmt, tree *sqlast.SelectStmt) bool {
	for _, v := range visited {
		if v == tree {
			return true
		}
	}
	return false
}

// DrivingTable returns the first physical table name reachable from tree.
func DrivingTable(tree *sqlast.SelectStmt, visited []*sqlast.SelectStmt) string {
	if tree == nil || selectStmtSeen(visited, tree) {
		return ""
	}
	visited = append(visited, tree)
	if tree.Set != nil {
		table := ""
		WalkSetSelectsWithTable(tree.Set.Root, true, 0, func(sel *sqlast.SelectStmt, _ int) bool {
			table = DrivingTable(sel, visited)
			return table == ""
		})
		return table
	}
	if len(tree.From) == 0 {
		return ""
	}
	switch ref := &tree.From[0]; ref.Kind {
	case sqlast.RelationTable:
		return ref.Name
	case sqlast.RelationDerived, sqlast.RelationCTE:
		return DrivingTable(ref.Query, visited)
	default:
		return ""
	}
}

// catalogScan follows executable query edges rather than every lexical WITH
// definition. Dormant definitions must not make an otherwise source-free
// statement require a physical catalog.
type catalogScan struct {
	root    *sqlast.SelectStmt
	first   string
	visited []*sqlast.SelectStmt
}

func (s *catalogScan) selectStmt(tree *sqlast.SelectStmt) bool {
	if tree == nil || tree == s.root || selectStmtSeen(s.visited, tree) {
		return false
	}
	var driveBuf, physBuf [8]*sqlast.SelectStmt
	if DrivingTable(tree, driveBuf[:0]) == "" && HasReachablePhysical(tree, physBuf[:0]) {
		return true
	}
	if s.root == nil {
		s.root = tree
	} else {
		s.visited = append(s.visited, tree)
	}
	if tree.Set != nil {
		return s.setExpr(tree.Set.Root)
	}
	if len(tree.From) > 1 {
		return true
	}
	for i := range tree.From {
		ref := &tree.From[i]
		switch ref.Kind {
		case sqlast.RelationTable:
			if s.first == "" {
				s.first = ref.Name
			} else if s.first != ref.Name {
				return true
			}
		case sqlast.RelationDerived, sqlast.RelationCTE:
			if s.selectStmt(ref.Query) {
				return true
			}
		}
	}
	return s.expr(tree.Where) || s.expr(tree.Having)
}

// HasReachablePhysical reports whether tree can reach any physical base table
// through FROM, derived tables, CTEs, set operands, or predicate subqueries.
func HasReachablePhysical(tree *sqlast.SelectStmt, visited []*sqlast.SelectStmt) bool {
	if tree == nil || selectStmtSeen(visited, tree) {
		return false
	}
	visited = append(visited, tree)
	if tree.Set != nil {
		found := false
		WalkSetSelectsWithTable(tree.Set.Root, true, 0, func(sub *sqlast.SelectStmt, _ int) bool {
			found = HasReachablePhysical(sub, visited)
			return !found
		})
		return found
	}
	for i := range tree.From {
		switch ref := &tree.From[i]; ref.Kind {
		case sqlast.RelationTable:
			return true
		case sqlast.RelationDerived, sqlast.RelationCTE:
			if HasReachablePhysical(ref.Query, visited) {
				return true
			}
		}
	}
	found := false
	WalkSelectPredicateSubqueries(tree, 0, func(sub *sqlast.SelectStmt, _ int) bool {
		found = HasReachablePhysical(sub, visited)
		return !found
	})
	return found
}

func (s *catalogScan) setExpr(expr *sqlast.SetExpr) bool {
	found := false
	WalkSetSelectsWithTable(expr, true, 0, func(sub *sqlast.SelectStmt, _ int) bool {
		found = s.selectStmt(sub)
		return !found
	})
	return found
}

func (s *catalogScan) expr(expr *sqlast.Expr) bool {
	found := false
	WalkExprSubqueries(expr, 0, func(sub *sqlast.SelectStmt, _ int) bool {
		found = s.selectStmt(sub)
		return !found
	})
	return found
}
