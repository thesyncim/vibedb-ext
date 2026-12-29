package setkernel_test

import (
	"fmt"

	"github.com/thesyncim/vibedb-ext/qcell"
	"github.com/thesyncim/vibedb-ext/setkernel"
)

type exSource struct{ vals []int64 }

func (s exSource) Rows() int                { return len(s.vals) }
func (s exSource) Columns() int             { return 1 }
func (s exSource) Cell(r, _ int) qcell.Cell { return qcell.IntCell(s.vals[r]) }

type exProgram struct{ srcs []exSource }

func (p exProgram) Leaf(i int, _ *qcell.CancelFlag) (setkernel.SetTreeSource, error) {
	return p.srcs[i], nil
}

func ExampleSetTreeExecutor_Run() {
	var exec setkernel.SetTreeExecutor
	defer exec.Release()
	plan := setkernel.SetTreePlan{
		Root: 2,
		Nodes: []setkernel.SetTreeNode{
			setkernel.NewSetTreeLeaf(0, 1),
			setkernel.NewSetTreeLeaf(1, 1),
			setkernel.NewSetTreeBinary(setkernel.SetTreeIntersectDistinct, 0, 1),
		},
	}
	res, err := exec.Run(plan, exProgram{srcs: []exSource{{[]int64{1, 2, 3}}, {[]int64{2, 3, 4}}}}, setkernel.SetTreeOptions{})
	if err != nil {
		panic(err)
	}
	fmt.Printf("rows=%d first=%d second=%d\n", res.Rows(), res.Cell(0, 0).Int, res.Cell(1, 0).Int)
	// Output:
	// rows=2 first=2 second=3
}
