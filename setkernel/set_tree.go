package setkernel

import (
	"github.com/thesyncim/vibedb-ext/qcell"

	"errors"
	"fmt"
	"math"
	"reflect"
)

const (
	// DefaultSetTreeRows bounds rows materialized across every leaf and binary
	// node in one execution.
	DefaultSetTreeRows int64 = qcell.NoRowLimit
	// DefaultSetTreeBytes bounds the peak statement-wide relation, binary
	// workspace, and tree-control footprint.
	DefaultSetTreeBytes = qcell.NoByteLimit
	// DefaultSetTreeDepth bounds the validated expression-tree depth.
	DefaultSetTreeDepth = 256
	// DefaultSetTreeNodes bounds leaves plus binary set nodes.
	DefaultSetTreeNodes = 4_096
)

var (
	// ErrSetTreeConfig classifies invalid physical limits.
	ErrSetTreeConfig = errors.New("query: invalid set-expression configuration")
	// ErrSetTreePlan classifies malformed, cyclic, shared, or disconnected trees.
	ErrSetTreePlan = errors.New("query: invalid set-expression tree")
	// ErrSetTreeProgram reports a missing leaf provider.
	ErrSetTreeProgram = errors.New("query: set-expression program is nil")
	// ErrSetTreeSource classifies a missing or unstable leaf relation.
	ErrSetTreeSource = errors.New("query: invalid set-expression leaf relation")
	// ErrSetTreeInUse reports concurrent or re-entrant use of one executor.
	ErrSetTreeInUse = errors.New("query: set-expression executor is already running")
	// ErrSetTreeArity classifies incompatible ordinal widths.
	ErrSetTreeArity = errors.New("query: set-expression arity mismatch")
	// ErrSetTreeRows classifies exhaustion of the cumulative materialized-row limit.
	ErrSetTreeRows = errors.New("query: set-expression total row limit exceeded")
	// ErrSetTreeBytes classifies exhaustion of the peak physical byte limit.
	ErrSetTreeBytes = errors.New("query: set-expression byte limit exceeded")
	// ErrSetTreeDepth classifies a tree deeper than its configured bound.
	ErrSetTreeDepth = errors.New("query: set-expression depth limit exceeded")
	// ErrSetTreeNodes classifies a tree larger than its configured node bound.
	ErrSetTreeNodes = errors.New("query: set-expression node limit exceeded")
	// ErrSetTreeSize classifies integer or address-space overflow.
	ErrSetTreeSize = errors.New("query: set-expression size overflow")
)

// SetTreeOperation is one SQL binary set-operation mode.
type SetTreeOperation uint8

const (
	SetTreeUnionAll SetTreeOperation = iota
	SetTreeUnionDistinct
	SetTreeIntersectAll
	SetTreeIntersectDistinct
	SetTreeExceptAll
	SetTreeExceptDistinct
)

// Valid reports whether op is a known binary set operation.
func (op SetTreeOperation) Valid() bool { return op <= SetTreeExceptDistinct }

func (op SetTreeOperation) valid() bool { return op.Valid() }

var setTreeBinaryOps = [...]setOperation{
	SetTreeUnionAll:          setUnionAll,
	SetTreeUnionDistinct:     setUnionDistinct,
	SetTreeIntersectAll:      setIntersectAll,
	SetTreeIntersectDistinct: setIntersectDistinct,
	SetTreeExceptAll:         setExceptAll,
	SetTreeExceptDistinct:    setExceptDistinct,
}

func (op SetTreeOperation) binary() (setOperation, error) {
	if !op.valid() {
		return 0, fmt.Errorf("query: set-expression operation %d cannot be lowered: %w", op, ErrSetTreePlan)
	}
	return setTreeBinaryOps[op], nil
}

// Precedence returns SQL set-operation precedence: 2 for INTERSECT, 1 otherwise.
func (op SetTreeOperation) Precedence() uint8 {
	if op == SetTreeIntersectAll || op == SetTreeIntersectDistinct {
		return 2
	}
	return 1
}

func (op SetTreeOperation) precedence() uint8 { return op.Precedence() }

// ValidateSetTreePlan checks that plan is a well-formed, acyclic,
// topologically ordered, single-parent set-expression tree with consistent
// arities and no disconnected nodes.
func ValidateSetTreePlan(plan SetTreePlan) error {
	n := len(plan.Nodes)
	if n == 0 || plan.Root != n-1 {
		return fmt.Errorf("query: invalid set-expression root %d for %d nodes: %w", plan.Root, n, ErrSetTreePlan)
	}
	arities := make([]int, n)
	parents := make([]int, n)
	for i, node := range plan.Nodes {
		switch node.Kind {
		case SetTreeLeafNode:
			if node.Source < 0 || node.Columns <= 0 {
				return fmt.Errorf("query: invalid set-expression leaf %d: %w", i, ErrSetTreePlan)
			}
			arities[i] = node.Columns
		case SetTreeBinaryNode:
			if !node.Operation.Valid() {
				return fmt.Errorf("query: set-expression operation %d cannot be lowered: %w", node.Operation, ErrSetTreePlan)
			}
			if node.Left < 0 || node.Left >= i || node.Right < 0 || node.Right >= i || node.Left == node.Right {
				return fmt.Errorf("query: invalid set-expression child edge at node %d: %w", i, ErrSetTreePlan)
			}
			parents[node.Left]++
			parents[node.Right]++
			if parents[node.Left] > 1 || parents[node.Right] > 1 {
				return fmt.Errorf("query: shared set-expression node at %d: %w", i, ErrSetTreePlan)
			}
			if arities[node.Left] != arities[node.Right] {
				return &SetTreeArityError{Node: i, Left: arities[node.Left], Right: arities[node.Right]}
			}
			arities[i] = arities[node.Left]
		default:
			return fmt.Errorf("query: unknown set-expression node kind %d at %d: %w", node.Kind, i, ErrSetTreePlan)
		}
	}
	for i := 0; i < n-1; i++ {
		if parents[i] != 1 {
			return fmt.Errorf("query: disconnected set-expression node %d: %w", i, ErrSetTreePlan)
		}
	}
	return nil
}

// SetTreeNodeKind distinguishes relation leaves from binary operators.
type SetTreeNodeKind uint8

const (
	SetTreeLeafNode SetTreeNodeKind = iota
	SetTreeBinaryNode
)

// SetTreeNode is one topologically ordered physical expression node. A leaf
// names a lowering-owned source and declares its ordinal width. A binary node
// refers to two earlier nodes and propagates their common width.
type SetTreeNode struct {
	Kind      SetTreeNodeKind
	Source    int
	Columns   int
	Left      int
	Right     int
	Operation SetTreeOperation
}

// NewSetTreeLeaf constructs one leaf node.
func NewSetTreeLeaf(source, columns int) SetTreeNode {
	return SetTreeNode{Kind: SetTreeLeafNode, Source: source, Columns: columns}
}

// NewSetTreeBinary constructs one binary node over earlier topological nodes.
func NewSetTreeBinary(operation SetTreeOperation, left, right int) SetTreeNode {
	return SetTreeNode{
		Kind: SetTreeBinaryNode, Operation: operation, Left: left, Right: right,
	}
}

// SetTreePlan is a lowering-supplied parenthesized tree in topological order.
// Every child must precede its parent, Root must be the final node, and every
// earlier node must have exactly one parent. Strict depth-first postorder is
// accepted but is not required: independent subtrees may be interleaved before
// their parents. The single-parent rule prevents DAG aliasing and makes
// immediate intermediate release safe.
type SetTreePlan struct {
	Nodes []SetTreeNode
	Root  int
}

// SetTreeSource is a synchronous, stable, read-only leaf relation. The source
// may be reused as soon as its Leaf callback returns because Run immediately
// materializes an owned ordinal spool.
type SetTreeSource interface {
	Rows() int
	Columns() int
	Cell(row, column int) qcell.Cell
}

// SetTreeProgram resolves lowering-owned leaf identifiers. The cancellation
// flag is the same cooperative signal used by the tree and binary kernels.
type SetTreeProgram interface {
	Leaf(source int, cancel *qcell.CancelFlag) (SetTreeSource, error)
}

// setTreeFrameProgram is the prepared-statement boundary. Unlike SetTreeProgram,
// it materializes each leaf directly into the executor's destination spool so
// a child SQL Result is copied once, released immediately, and charged to the
// caller's existing statement frame. consumeSetTreeResult runs while the root
// spool is still live; runInFrame releases it before returning.
type setTreeFrameProgram interface {
	materializeSetTreeLeaf(
		source, columns int,
		dst *qcell.Spool,
		frame *qcell.IntermediateBudget,
		cancel *qcell.CancelFlag,
	) (rows int, charge int64, err error)
	consumeSetTreeResult(result SetTreeResult, cancel *qcell.CancelFlag) error
}

// SetTreeOptions are total physical limits for one execution. Zero selects a
// finite default and minus one disables one limit. Values below minus one are
// invalid, and at least one limit must remain finite.
type SetTreeOptions struct {
	MaxRows  int64
	MaxBytes int64
	MaxDepth int
	MaxNodes int
	Cancel   *qcell.CancelFlag
}

type setTreeOptions struct {
	maxRows  int64
	maxBytes int64
	maxDepth int
	maxNodes int
	cancel   *qcell.CancelFlag
}

func normalizeBudgetLimit[T ~int | ~int64](scope, field string, value, fallback T, configErr error) (T, error) {
	if value == 0 {
		return fallback, nil
	}
	if value < -1 {
		return 0, fmt.Errorf("setkernel: %s %s must be >= -1: %w", scope, field, configErr)
	}
	return value, nil
}

func normalizeSetTreeOptions(options SetTreeOptions) (setTreeOptions, error) {
	rows, err := normalizeBudgetLimit("set-expression", "MaxRows", options.MaxRows, DefaultSetTreeRows, ErrSetTreeConfig)
	if err != nil {
		return setTreeOptions{}, err
	}
	bytes, err := normalizeBudgetLimit("set-expression", "MaxBytes", options.MaxBytes, DefaultSetTreeBytes, ErrSetTreeConfig)
	if err != nil {
		return setTreeOptions{}, err
	}
	depth, err := normalizeBudgetLimit("set-expression", "MaxDepth", options.MaxDepth, DefaultSetTreeDepth, ErrSetTreeConfig)
	if err != nil {
		return setTreeOptions{}, err
	}
	nodes, err := normalizeBudgetLimit("set-expression", "MaxNodes", options.MaxNodes, DefaultSetTreeNodes, ErrSetTreeConfig)
	if err != nil {
		return setTreeOptions{}, err
	}
	if rows < 0 && bytes < 0 && depth < 0 && nodes < 0 {
		return setTreeOptions{}, fmt.Errorf("query: set-expression execution must retain a finite limit: %w", ErrSetTreeConfig)
	}
	return setTreeOptions{maxRows: rows, maxBytes: bytes, maxDepth: depth, maxNodes: nodes, cancel: options.Cancel}, nil
}

// SetTreeArityError identifies the node whose positional widths disagree.
type SetTreeArityError struct {
	Node  int
	Left  int
	Right int
}

func (e *SetTreeArityError) Error() string {
	return fmt.Sprintf("query: set-expression node %d has ordinal widths %d and %d: %v", e.Node, e.Left, e.Right, ErrSetTreeArity)
}

func (e *SetTreeArityError) Unwrap() error { return ErrSetTreeArity }

// SetTreeRowBudgetError reports cumulative rows through the rejecting node.
type SetTreeRowBudgetError struct {
	Node  int
	Rows  int64
	Limit int64
}

func (e *SetTreeRowBudgetError) Error() string {
	return fmt.Sprintf("query: set-expression needs %d total rows through node %d, exceeding %d: %v", e.Rows, e.Node, e.Limit, ErrSetTreeRows)
}

func (e *SetTreeRowBudgetError) Unwrap() error { return ErrSetTreeRows }

// SetTreeByteBudgetError reports the peak resource reservation that failed.
type SetTreeByteBudgetError struct {
	Resource string
	Bytes    int64
	Limit    int64
	cause    error
}

func (e *SetTreeByteBudgetError) Error() string {
	return fmt.Sprintf("query: set-expression %s needs %d bytes, exceeding %d: %v", e.Resource, e.Bytes, e.Limit, ErrSetTreeBytes)
}

func (e *SetTreeByteBudgetError) Unwrap() []error { return []error{ErrSetTreeBytes, e.cause} }

// SetTreeDepthError reports the first node exceeding the configured depth.
type SetTreeDepthError struct {
	Node  int
	Depth int
	Limit int
}

func (e *SetTreeDepthError) Error() string {
	return fmt.Sprintf("query: set-expression node %d reaches depth %d, exceeding %d: %v", e.Node, e.Depth, e.Limit, ErrSetTreeDepth)
}

func (e *SetTreeDepthError) Unwrap() error { return ErrSetTreeDepth }

// SetTreeNodeBudgetError reports the complete supplied node count.
type SetTreeNodeBudgetError struct {
	Nodes int
	Limit int
}

func (e *SetTreeNodeBudgetError) Error() string {
	return fmt.Sprintf("query: set-expression has %d nodes, exceeding %d: %v", e.Nodes, e.Limit, ErrSetTreeNodes)
}

func (e *SetTreeNodeBudgetError) Unwrap() error { return ErrSetTreeNodes }

func setTreeControlRetainedBytes(nodes, slots int) int64 {
	if nodes < 0 || slots < 0 {
		return math.MaxInt64
	}
	perNode := int64(3*8 + 1)
	perSlot := int64(reflect.TypeFor[setTreeSlot]().Size()) + int64(8)
	return qcell.SaturatedBytes(
		qcell.SaturatedProduct(int64(nodes), perNode),
		qcell.SaturatedProduct(int64(slots), perSlot),
	)
}

func (e *SetTreeExecutor) observeBytes(bytes int64) {
	if bytes > e.peakBytes {
		e.peakBytes = bytes
	}
}

// PeakBytes returns the exact maximum logical bytes simultaneously admitted by
// the most recent successful Run. It includes tree-control vectors, live
// leaf/root spools, and the existing binary kernel's admitted output and
// workspace. Failed runs clear the value with every other unpublished result.
func (e *SetTreeExecutor) PeakBytes() int64 {
	if e == nil {
		return 0
	}
	return e.peakBytes
}

// Release drops all retained tree, leaf, and binary-node high-water storage.
// It must not race Run.
func (e *SetTreeExecutor) Release() {
	if e == nil {
		return
	}
	e.resetRun(&e.frame)
	for slot := range e.slots {
		e.slots[slot].release()
	}
	e.slots = nil
	e.free = nil
	e.nodeSlots = nil
	e.arities = nil
	e.depths = nil
	e.parents = nil
	e.options = setTreeOptions{}
	e.frame = qcell.IntermediateBudget{}
	e.peakBytes = 0
}

// SetTreeResult is the root ordinal relation. It borrows executor-owned storage
// until the next Run or Release.
type SetTreeResult struct{ relation *qcell.Spool }

// Rows returns root cardinality.
func (r SetTreeResult) Rows() int {
	if r.relation == nil {
		return 0
	}
	return r.relation.Rows
}

// Columns returns root ordinal width.
func (r SetTreeResult) Columns() int { return r.relation.ColumnCount() }

// qcell.Cell returns a root cell or SQL NULL for an invalid ordinal.
func (r SetTreeResult) Cell(row, column int) qcell.Cell { return r.relation.CellAtOrNull(column, row) }

// Missing reports whether an output NULL retains the missing-path marker.
func (r SetTreeResult) Missing(row, column int) bool {
	return r.relation.MissingAtOrFalse(column, row)
}

var _ SetTreeSource = SetTreeResult{}
