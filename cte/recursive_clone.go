package cte

import (
	"math"
	"strconv"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

// CloneFullFrameTree clones source into a standalone SelectStmt whose
// placeholders are rebased into the owner's full [0, ownerParams) parameter
// frame without mutating the caller's AST.
func CloneFullFrameTree(source *sqlast.SelectStmt, absoluteBase, ownerParams int) (*sqlast.SelectStmt, error) {
	if source == nil || source.Set != nil || source.With != nil ||
		absoluteBase < 0 || ownerParams < 0 || source.Params < 0 ||
		absoluteBase > ownerParams || source.Params > ownerParams-absoluteBase {
		return nil, ErrInvalidRecursiveDefinition
	}
	tree := *source
	tree.ParamBase, tree.Params = 0, ownerParams
	var err error
	if len(source.Columns) != 0 {
		tree.Columns = append([]sqlast.ResultColumn(nil), source.Columns...)
		for i := range tree.Columns {
			if tree.Columns[i].Scalar, err = CloneScalar(source.Columns[i].Scalar, absoluteBase, ownerParams); err != nil {
				return nil, err
			}
			if source.Columns[i].Window != nil {
				window := *source.Columns[i].Window
				if err = RebaseWindow(&window, absoluteBase, ownerParams); err != nil {
					return nil, err
				}
				tree.Columns[i].Window = &window
			}
		}
	}
	if len(source.Windows) != 0 {
		tree.Windows = append([]sqlast.NamedWindow(nil), source.Windows...)
		for i := range tree.Windows {
			if err = RebaseWindowSpec(&tree.Windows[i].Spec, absoluteBase, ownerParams); err != nil {
				return nil, err
			}
		}
	}
	if len(source.From) != 0 {
		tree.From = append([]sqlast.TableRef(nil), source.From...)
		for i := range tree.From {
			ref := &tree.From[i]
			if ref.Kind == sqlast.RelationDerived && ref.Query != nil {
				if ref.Query, err = CloneNestedRoot(ref.Query, absoluteBase, ownerParams); err != nil {
					return nil, err
				}
			}
			if ref.On != nil {
				cond := *ref.On
				if cond.Expr, err = CloneExprTree(ref.On.Expr, absoluteBase, ownerParams, false); err != nil {
					return nil, err
				}
				ref.On = &cond
			}
		}
	}
	if tree.Where, err = CloneExprTree(source.Where, absoluteBase, ownerParams, false); err != nil {
		return nil, err
	}
	if tree.Having, err = CloneExprTree(source.Having, absoluteBase, ownerParams, false); err != nil {
		return nil, err
	}
	if tree.Limit, err = CloneOperand(source.Limit, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	if tree.Offset, err = CloneOperand(source.Offset, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	return &tree, nil
}

// CloneNestedRoot shallow-clones a nested SelectStmt and rebases its ParamBase
// by absoluteBase within [0, ownerParams].
func CloneNestedRoot(source *sqlast.SelectStmt, absoluteBase, ownerParams int) (*sqlast.SelectStmt, error) {
	if source == nil || source.ParamBase < 0 || source.Params < 0 || absoluteBase > math.MaxInt-source.ParamBase {
		return nil, ErrInvalidRecursiveDefinition
	}
	base := absoluteBase + source.ParamBase
	if base > ownerParams || source.Params > ownerParams-base {
		return nil, ErrInvalidRecursiveDefinition
	}
	tree := *source
	tree.ParamBase = base
	return &tree, nil
}

// CloneExprTree clones source and rebases all embedded placeholders. When
// ownPaths is true, Path and RightPath pointers are deep-copied too.
func CloneExprTree(source *sqlast.Expr, absoluteBase, ownerParams int, ownPaths bool) (*sqlast.Expr, error) {
	if source == nil {
		return nil, nil
	}
	expr := *source
	if ownPaths {
		expr.Path = ClonePath(source.Path)
		expr.RightPath = ClonePath(source.RightPath)
	}
	if err := RebaseOperand(&expr.Value, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	if len(source.List) != 0 {
		expr.List = append([]sqlast.Operand(nil), source.List...)
		for i := range expr.List {
			if err := RebaseOperand(&expr.List[i], absoluteBase, ownerParams); err != nil {
				return nil, err
			}
		}
	}
	var err error
	if source.Subquery != nil {
		if expr.Subquery, err = CloneNestedRoot(source.Subquery, absoluteBase, ownerParams); err != nil {
			return nil, err
		}
	}
	if expr.ScalarLeft, err = CloneScalar(source.ScalarLeft, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	if expr.ScalarRight, err = CloneScalar(source.ScalarRight, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	if len(source.Kids) != 0 {
		expr.Kids = make([]*sqlast.Expr, len(source.Kids))
		for i := range source.Kids {
			if expr.Kids[i], err = CloneExprTree(source.Kids[i], absoluteBase, ownerParams, ownPaths); err != nil {
				return nil, err
			}
		}
	}
	return &expr, nil
}

// CloneScalar gives a full-frame recursive term exclusive ownership of every
// scalar node (including CASE arms, CAST, and arithmetic children) before
// rebasing its placeholders.
func CloneScalar(source *sqlast.ScalarExpr, absoluteBase, ownerParams int) (*sqlast.ScalarExpr, error) {
	if source == nil {
		return nil, nil
	}
	sc := *source
	sc.Path = ClonePath(source.Path)
	if err := RebaseOperand(&sc.Value, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	var err error
	if sc.Left, err = CloneScalar(source.Left, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	if sc.Right, err = CloneScalar(source.Right, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	if len(source.Whens) != 0 {
		sc.Whens = append([]sqlast.ScalarWhen(nil), source.Whens...)
		for i := range sc.Whens {
			arm := &sc.Whens[i]
			if arm.Predicate, err = CloneExprTree(source.Whens[i].Predicate, absoluteBase, ownerParams, true); err != nil {
				return nil, err
			}
			if arm.Match, err = CloneScalar(source.Whens[i].Match, absoluteBase, ownerParams); err != nil {
				return nil, err
			}
			if arm.Result, err = CloneScalar(source.Whens[i].Result, absoluteBase, ownerParams); err != nil {
				return nil, err
			}
		}
	}
	if sc.Else, err = CloneScalar(source.Else, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	return &sc, nil
}

// ClonePath returns a deep copy of source (or nil when source is nil).
func ClonePath(source *sqlast.PathExpr) *sqlast.PathExpr {
	if source == nil {
		return nil
	}
	path := *source
	if len(source.Segments) != 0 {
		path.Segments = append([]sqlast.Segment(nil), source.Segments...)
	}
	return &path
}

// CloneOperand clones source and rebases it if it is a parameter placeholder.
func CloneOperand(source *sqlast.Operand, absoluteBase, ownerParams int) (*sqlast.Operand, error) {
	if source == nil {
		return nil, nil
	}
	op := *source
	if err := RebaseOperand(&op, absoluteBase, ownerParams); err != nil {
		return nil, err
	}
	return &op, nil
}

// RebaseOperand adds absoluteBase to operand.Ordinal when operand is a
// parameter placeholder, verifying it remains in [0, ownerParams).
func RebaseOperand(operand *sqlast.Operand, absoluteBase, ownerParams int) error {
	if operand == nil || operand.Kind != sqlast.OperandParam {
		return nil
	}
	if operand.Ordinal < 0 || absoluteBase < 0 || absoluteBase > math.MaxInt-operand.Ordinal {
		return ErrInvalidRecursiveDefinition
	}
	if ordinal := absoluteBase + operand.Ordinal; ordinal >= 0 && ordinal < ownerParams {
		operand.Ordinal = ordinal
		return nil
	}
	return ErrInvalidRecursiveDefinition
}

// RebaseWindow rebases all parameter operands embedded in window and its spec.
func RebaseWindow(window *sqlast.WindowExpr, absoluteBase, ownerParams int) error {
	if window == nil {
		return nil
	}
	for _, op := range []*sqlast.Operand{&window.Offset, &window.Buckets, &window.Nth, &window.Default} {
		if err := RebaseOperand(op, absoluteBase, ownerParams); err != nil {
			return err
		}
	}
	return RebaseWindowSpec(&window.Spec, absoluteBase, ownerParams)
}

// RebaseWindowSpec rebases frame start/end offsets when spec.Frame.Explicit is true.
func RebaseWindowSpec(spec *sqlast.WindowSpec, absoluteBase, ownerParams int) error {
	if spec == nil || !spec.Frame.Explicit {
		return nil
	}
	if err := RebaseOperand(&spec.Frame.Start.Offset, absoluteBase, ownerParams); err != nil {
		return err
	}
	return RebaseOperand(&spec.Frame.End.Offset, absoluteBase, ownerParams)
}

// FullFrameTermTree clones plan.Term into a standalone full-frame SelectStmt
// whose direct self-reference is rebound to a synthetic private delta CTE.
func (plan *RecursiveDefinitionPlan) FullFrameTermTree(names []string, ownerParams int) (*sqlast.SelectStmt, string, error) {
	if plan == nil || plan.Term == nil || plan.Anchor == nil {
		return nil, "", ErrInvalidRecursiveDefinition
	}
	tree, err := CloneFullFrameTree(plan.Term, plan.AbsoluteTermBase, ownerParams)
	if err != nil {
		return nil, "", err
	}
	self := -1
	for i := range tree.From {
		if ref := &tree.From[i]; ref.Kind == sqlast.RelationCTE && ref.Name == plan.Definition.Name && ref.Query == plan.Anchor {
			if self >= 0 {
				return nil, "", ErrInvalidRecursiveDefinition
			}
			self = i
		}
	}
	if self < 0 {
		return nil, "", ErrInvalidRecursiveDefinition
	}
	driving, ok := PhysicalSource(plan.Term, plan.Anchor, 0)
	if !ok {
		driving, ok = PhysicalSource(plan.Anchor, plan.Anchor, 0)
	}
	var placeholder *sqlast.SelectStmt
	if ok {
		driving.Join, driving.On, driving.Lateral = sqlast.JoinNone, nil, nil
		path := &sqlast.PathExpr{Source: 0, Pos: driving.Pos}
		columns := make([]sqlast.ResultColumn, len(names))
		for i := range columns {
			columns[i] = sqlast.ResultColumn{Path: path, Alias: names[i], Pos: driving.Pos}
		}
		placeholder = &sqlast.SelectStmt{Columns: columns, From: []sqlast.TableRef{driving}}
	} else {
		pos := SelectPos(plan.Anchor)
		columns := make([]sqlast.ResultColumn, len(names))
		for i := range columns {
			columns[i] = sqlast.ResultColumn{Scalar: &sqlast.ScalarExpr{Kind: sqlast.ScalarNull, Pos: pos}, Alias: names[i], Pos: pos}
		}
		placeholder = &sqlast.SelectStmt{Columns: columns}
	}
	name := "\x00recursive-delta:" + strconv.Itoa(plan.Index)
	tree.With = &sqlast.WithClause{
		CTEs: []sqlast.CommonTableExpr{{Name: name, Columns: append([]string(nil), names...), Query: placeholder, Pos: plan.Definition.Pos, HintPos: -1}},
		Pos:  SelectPos(tree),
	}
	tree.From[self].Name = name
	tree.From[self].Query = placeholder
	return tree, name, nil
}

// PhysicalSource returns the first concrete table reference reachable from tree
// while avoiding recursion back through self and guarding depth > 2048.
func PhysicalSource(
	tree *sqlast.SelectStmt,
	self *sqlast.SelectStmt,
	depth int,
) (sqlast.TableRef, bool) {
	if tree == nil || depth > 2*1024 {
		return sqlast.TableRef{}, false
	}
	var found sqlast.TableRef
	var ok bool
	if tree.Set != nil {
		WalkSetSelects(tree.Set.Root, depth, func(sub *sqlast.SelectStmt, d int) bool {
			found, ok = PhysicalSource(sub, self, d)
			return !ok
		})
		return found, ok
	}
	for i := range tree.From {
		ref := &tree.From[i]
		switch ref.Kind {
		case sqlast.RelationTable:
			if ref.UnresolvedCTE.Kind == sqlast.CTEReferenceNone {
				return *ref, true
			}
		case sqlast.RelationDerived:
			if physical, hit := PhysicalSource(ref.Query, self, depth+1); hit {
				return physical, true
			}
		case sqlast.RelationCTE:
			if ref.Query != self {
				if physical, hit := PhysicalSource(ref.Query, self, depth+1); hit {
					return physical, true
				}
			}
		}
	}
	WalkSelectPredicateSubqueries(tree, depth, func(sub *sqlast.SelectStmt, d int) bool {
		found, ok = PhysicalSource(sub, self, d)
		return !ok
	})
	return found, ok
}
