package windowkernel

import "github.com/thesyncim/vibedb-ext/qcell"

func (e *windowExecutor) initOrder(cancel *qcell.CancelFlag) error {
	for row := range e.order {
		if err := cancel.Checkpoint(row); err != nil {
			return err
		}
		e.order[row] = row
	}
	return nil
}

// initAndCheckOrdered populates e.order with the identity permutation and
// reports whether the input is already sorted by (plan.partition, plan.order).
func (e *windowExecutor) initAndCheckOrdered(
	input *qcell.Spool,
	plan *windowPlan,
	cancel *qcell.CancelFlag,
) (bool, error) {
	if err := e.initOrder(cancel); err != nil {
		return false, err
	}
	return e.isOrdered(input, plan, cancel)
}

func (e *windowExecutor) isOrdered(
	input *qcell.Spool,
	plan *windowPlan,
	cancel *qcell.CancelFlag,
) (bool, error) {
	rows := len(e.order)
	if rows < 2 || len(plan.partition) == 0 && len(plan.order) == 0 {
		return true, cancel.Err()
	}
	for row := 1; row < rows; row++ {
		comparison, err := compareWindowRows(input, plan, row-1, row, cancel)
		if err != nil {
			return false, err
		}
		if comparison > 0 {
			return false, nil
		}
	}
	return true, cancel.Err()
}

// sortRows orders e.order stably by plan.partition then plan.order.
func (e *windowExecutor) sortRows(
	input *qcell.Spool,
	plan *windowPlan,
	cancel *qcell.CancelFlag,
) error {
	if err := e.initOrder(cancel); err != nil {
		return err
	}
	if len(e.order) < 2 || len(plan.partition) == 0 && len(plan.order) == 0 {
		return cancel.Err()
	}
	if handled, err := e.tryRadixSortRows(input, plan, cancel); handled || err != nil {
		return err
	}
	ordered, err := e.isOrdered(input, plan, cancel)
	if err != nil || ordered {
		return err
	}
	return mergeSortWindowRange(input, plan, e.order, e.sortScratch, cancel)
}

func compareWindowRows(input *qcell.Spool,
	plan *windowPlan,

	left, right int,
	cancel *qcell.CancelFlag,
) (int, error) {
	for at, column := range plan.partition {
		if err := cancel.Checkpoint(at); err != nil {
			return 0, err
		}
		col := input.Columns[column].Cells
		owner := input.ColOwner(column)
		if comparison := owner.CompareCells(
			col[left], owner, col[right],
		); comparison != 0 {
			return comparison, nil
		}
	}
	for at, key := range plan.order {
		if err := cancel.Checkpoint(at); err != nil {
			return 0, err
		}
		col := input.Columns[key.column].Cells
		owner := input.ColOwner(key.column)
		if comparison := compareWindowOrderCells(owner,
			col[left], col[right], key,
		); comparison != 0 {
			return comparison, nil
		}
	}
	return 0, cancel.Err()
}

func compareWindowNulls(leftNull, rightNull bool, nulls windowNullOrder) (int, bool) {
	if !leftNull && !rightNull {
		return 0, false
	}
	if leftNull == rightNull {
		return 0, true
	}
	if leftNull == (nulls == windowNullsFirst) {
		return -1, true
	}
	return 1, true
}

func compareWindowOrderCells(owner *qcell.Spool, left, right qcell.SpoolCell, key windowOrderKey) int {
	if (left.Flags|right.Flags)&qcell.SpoolFlagExternal != 0 {
		return compareWindowOrderValues(owner.ScalarOf(left), owner.ScalarOf(right), key)
	}
	if cmp, done := compareWindowNulls(left.Kind() == qcell.KindNull, right.Kind() == qcell.KindNull, key.nulls); done {
		return cmp
	}
	comparison := owner.CompareCells(left, owner, right)
	if key.descending {
		return -comparison
	}
	return comparison
}

func compareWindowOrderValues(left, right qcell.Scalar, key windowOrderKey) int {
	if cmp, done := compareWindowNulls(left.Kind == qcell.KindNull, right.Kind == qcell.KindNull, key.nulls); done {
		return cmp
	}
	comparison := qcell.CompareScalar(left, right)
	if key.descending {
		return -comparison
	}
	return comparison
}

func windowPartitionEqual(input *qcell.Spool,
	columns []int,

	left, right int,
	cancel *qcell.CancelFlag,
) (bool, error) {
	for at, column := range columns {
		if err := cancel.Checkpoint(at); err != nil {
			return false, err
		}
		col := input.Columns[column].Cells
		owner := input.ColOwner(column)
		if owner.CompareCells(col[left], owner, col[right]) != 0 {
			return false, nil
		}
	}
	return true, cancel.Err()
}

func windowPeers(input *qcell.Spool,
	keys []windowOrderKey,

	left, right int,
	cancel *qcell.CancelFlag,
) (bool, error) {
	for at, key := range keys {
		if err := cancel.Checkpoint(at); err != nil {
			return false, err
		}
		col := input.Columns[key.column].Cells
		owner := input.ColOwner(key.column)
		if compareWindowOrderCells(owner, col[left], col[right], key) != 0 {
			return false, nil
		}
	}
	return true, cancel.Err()
}
