package setkernel

import (
	"errors"
	"testing"
)

func TestSetTreeOperationValidAndPrecedence(t *testing.T) {
	for _, op := range []SetTreeOperation{
		SetTreeUnionAll, SetTreeUnionDistinct,
		SetTreeIntersectAll, SetTreeIntersectDistinct,
		SetTreeExceptAll, SetTreeExceptDistinct,
	} {
		if !op.Valid() {
			t.Errorf("op %d should be valid", op)
		}
		want := uint8(1)
		if op == SetTreeIntersectAll || op == SetTreeIntersectDistinct {
			want = 2
		}
		if got := op.Precedence(); got != want {
			t.Errorf("op %d Precedence()=%d want %d", op, got, want)
		}
	}
	if SetTreeOperation(255).Valid() {
		t.Error("invalid op 255 reported valid")
	}
}

func TestValidateSetTreePlan(t *testing.T) {
	// Valid single leaf.
	if err := ValidateSetTreePlan(SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(0, 2)}, Root: 0}); err != nil {
		t.Fatalf("valid leaf: %v", err)
	}
	// Valid interleaved multi-level tree.
	valid := SetTreePlan{
		Nodes: []SetTreeNode{
			NewSetTreeLeaf(0, 2),
			NewSetTreeLeaf(1, 2),
			NewSetTreeLeaf(2, 2),
			NewSetTreeBinary(SetTreeUnionAll, 0, 1),
			NewSetTreeBinary(SetTreeIntersectDistinct, 3, 2),
		},
		Root: 4,
	}
	if err := ValidateSetTreePlan(valid); err != nil {
		t.Fatalf("valid tree: %v", err)
	}

	cases := []struct {
		name string
		plan SetTreePlan
		want error
	}{
		{"empty", SetTreePlan{}, ErrSetTreePlan},
		{"bad root", SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(0, 1)}, Root: 1}, ErrSetTreePlan},
		{"bad leaf source", SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(-1, 1)}, Root: 0}, ErrSetTreePlan},
		{"bad leaf cols", SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(0, 0)}, Root: 0}, ErrSetTreePlan},
		{"bad op", SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(0, 1), NewSetTreeLeaf(1, 1), NewSetTreeBinary(SetTreeOperation(9), 0, 1)}, Root: 2}, ErrSetTreePlan},
		{"self edge", SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(0, 1), NewSetTreeBinary(SetTreeUnionAll, 0, 0)}, Root: 1}, ErrSetTreePlan},
		{"forward edge", SetTreePlan{Nodes: []SetTreeNode{NewSetTreeLeaf(0, 1), NewSetTreeBinary(SetTreeUnionAll, 0, 1)}, Root: 1}, ErrSetTreePlan},
		{"shared dag node", SetTreePlan{Nodes: []SetTreeNode{
			NewSetTreeLeaf(0, 1),
			NewSetTreeLeaf(1, 1),
			NewSetTreeBinary(SetTreeUnionAll, 0, 1),
			NewSetTreeBinary(SetTreeUnionAll, 0, 2),
		}, Root: 3}, ErrSetTreePlan},
		{"arity mismatch", SetTreePlan{Nodes: []SetTreeNode{
			NewSetTreeLeaf(0, 1),
			NewSetTreeLeaf(1, 2),
			NewSetTreeBinary(SetTreeUnionAll, 0, 1),
		}, Root: 2}, ErrSetTreeArity},
		{"disconnected", SetTreePlan{Nodes: []SetTreeNode{
			NewSetTreeLeaf(0, 1),
			NewSetTreeLeaf(1, 1),
			NewSetTreeLeaf(2, 1),
			NewSetTreeBinary(SetTreeUnionAll, 0, 1),
		}, Root: 3}, ErrSetTreePlan},
		{"unknown kind", SetTreePlan{Nodes: []SetTreeNode{{Kind: SetTreeNodeKind(9)}}, Root: 0}, ErrSetTreePlan},
	}
	for _, tc := range cases {
		err := ValidateSetTreePlan(tc.plan)
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
	var arity *SetTreeArityError
	if err := ValidateSetTreePlan(cases[8].plan); !errors.As(err, &arity) || arity.Left != 1 || arity.Right != 2 || arity.Node != 2 {
		t.Errorf("expected SetTreeArityError{Node:2 Left:1 Right:2}, got %v", err)
	}
}
