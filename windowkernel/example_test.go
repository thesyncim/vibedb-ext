package windowkernel_test

import (
	"fmt"

	"github.com/thesyncim/vibedb-ext/qcell"
	"github.com/thesyncim/vibedb-ext/windowkernel"
)

func ExampleExecutor_Execute() {
	vals := []int64{30, 10, 20}
	var input qcell.Spool
	var payload int64
	for _, v := range vals {
		payload += int64(qcell.EncodedCellJSONBytes(qcell.IntCell(v)))
	}
	if err := input.Begin(len(vals), 1, payload); err != nil {
		panic(err)
	}
	defer input.Release()
	for i, v := range vals {
		c, err := input.OwnCell(qcell.IntCell(v), nil)
		if err != nil {
			panic(err)
		}
		input.Columns[0].Cells[i] = c
	}

	var budget qcell.IntermediateBudget
	budget.Begin(1 << 20)
	var exec windowkernel.Executor
	defer exec.Release()
	_, err := exec.Execute(&input, &windowkernel.Plan{
		Order: []windowkernel.OrderKey{{Column: 0}},
		Functions: []windowkernel.FunctionSpec{
			{Kind: windowkernel.RowNumber, Column: -1},
		},
	}, &budget, nil)
	if err != nil {
		panic(err)
	}
	res := exec.Result()
	fmt.Printf("rn=[%d %d %d]\n", res.ScalarAt(0, 0).Ival, res.ScalarAt(0, 1).Ival, res.ScalarAt(0, 2).Ival)
	// Output:
	// rn=[3 1 2]
}
