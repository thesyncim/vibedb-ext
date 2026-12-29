package qcell

import (
	"errors"
	"fmt"
	"math"
	"sync/atomic"
)

// NoByteLimit and NoRowLimit denote unbounded (MaxInt64) resource budgets.
const (
	NoByteLimit int64 = math.MaxInt64
	NoRowLimit  int64 = math.MaxInt64
)

var (
	// ErrIntermediateBudget reports exceeding a statement-wide intermediate memory limit.
	ErrIntermediateBudget = errors.New("qcell: intermediate budget exceeded")
	// ErrAggregateBudget reports exceeding an exact-decimal aggregate budget limit.
	ErrAggregateBudget = errors.New("qcell: exact aggregate budget exceeded")
)

// IntermediateBudgetError records the resource name, requested total, and limit.
type IntermediateBudgetError struct {
	Resource string
	Bytes    int64
	Limit    int64
}

func (e *IntermediateBudgetError) Error() string {
	return fmt.Sprintf("qcell: %s needs %d bytes with limit %d: %v",
		e.Resource, e.Bytes, e.Limit, ErrIntermediateBudget)
}

func (e *IntermediateBudgetError) Unwrap() error { return ErrIntermediateBudget }

// AggregateBudgetError records an exact-decimal budget exhaustion.
type AggregateBudgetError struct {
	Limit     int64
	Used      int64
	Requested int64
}

func (e *AggregateBudgetError) Error() string {
	return fmt.Sprintf("qcell: exact aggregate needs %d additional bytes with %d of %d used: %v",
		e.Requested, e.Used, e.Limit, ErrAggregateBudget)
}

func (e *AggregateBudgetError) Unwrap() error { return ErrAggregateBudget }

// IntermediateBudget tracks peak retained bytes for intermediate spools and
// operator workspaces within one statement execution.
type IntermediateBudget struct {
	limit int64
	used  int64
}

// Begin resets b to a fresh execution with the given byte limit (<0 means unbounded).
func (b *IntermediateBudget) Begin(limit int64) {
	if b == nil {
		return
	}
	b.limit = limit
	b.used = 0
}

// Limit returns the configured byte limit.
func (b *IntermediateBudget) Limit() int64 {
	if b == nil {
		return -1
	}
	return b.limit
}

// Used returns the currently reserved byte total.
func (b *IntermediateBudget) Used() int64 {
	if b == nil {
		return 0
	}
	return b.used
}

// Remaining returns bytes left under the limit, or -1 if unbounded.
func (b *IntermediateBudget) Remaining() int64 {
	if b == nil || b.limit < 0 {
		return -1
	}
	if b.used >= b.limit {
		return 0
	}
	return b.limit - b.used
}

// Reserve attempts to charge delta bytes for resource.
func (b *IntermediateBudget) Reserve(resource string, delta int64) error {
	if b == nil || delta <= 0 {
		if delta < 0 {
			return &IntermediateBudgetError{Resource: resource, Bytes: math.MaxInt64, Limit: b.Limit()}
		}
		return nil
	}
	if b.limit >= 0 && delta > b.limit-b.used {
		return &IntermediateBudgetError{
			Resource: resource,
			Bytes:    SaturatedBytes(b.used, delta),
			Limit:    b.limit,
		}
	}
	b.used = SaturatedBytes(b.used, delta)
	return nil
}

// Release returns delta bytes to the budget.
func (b *IntermediateBudget) Release(delta int64) {
	if b == nil || delta <= 0 {
		return
	}
	if delta >= b.used {
		b.used = 0
		return
	}
	b.used -= delta
}

// ReserveSpoolBytes adjusts *charge upward by additional bytes.
func (b *IntermediateBudget) ReserveSpoolBytes(resource string, charge *int64, additional int64) error {
	if additional < 0 {
		return &IntermediateBudgetError{Resource: resource, Bytes: math.MaxInt64, Limit: b.Limit()}
	}
	if additional == 0 {
		return nil
	}
	next := SaturatedBytes(*charge, additional)
	if next == math.MaxInt64 {
		return &IntermediateBudgetError{Resource: resource, Bytes: math.MaxInt64, Limit: b.Limit()}
	}
	if err := b.Reserve(resource, next-*charge); err != nil {
		return err
	}
	*charge = next
	return nil
}

// ReserveSpoolPayload validates int address-space overflow before charging.
func (b *IntermediateBudget) ReserveSpoolPayload(resource string, charge *int64, currentLen, additional int) error {
	if additional < 0 || int64(currentLen) > int64(math.MaxInt)-int64(additional) {
		return fmt.Errorf("qcell: relation spool payload exceeds address space")
	}
	return b.ReserveSpoolBytes(resource, charge, int64(additional))
}

// AggregateBudget is an atomic byte budget shared across parallel window or
// aggregate accumulators.
type AggregateBudget struct {
	limit int64
	epoch uint64
	used  atomic.Int64
}

// Begin starts a new execution epoch with limit bytes.
func (b *AggregateBudget) Begin(limit int64) {
	if b == nil {
		return
	}
	b.limit = limit
	b.epoch++
	if b.epoch == 0 {
		b.epoch = 1
	}
	b.used.Store(0)
}

// Limit returns the configured limit, or NoByteLimit when b is nil.
func (b *AggregateBudget) Limit() int64 {
	if b == nil {
		return NoByteLimit
	}
	return b.limit
}

// BudgetError returns an AggregateBudgetError for requested bytes.
func (b *AggregateBudget) BudgetError(requested int64) error {
	if b == nil {
		return &AggregateBudgetError{Limit: NoByteLimit, Requested: requested}
	}
	return &AggregateBudgetError{Limit: b.limit, Used: b.used.Load(), Requested: requested}
}

// AggregateLease tracks one accumulator's high-water reservation in an epoch.
type AggregateLease struct {
	epoch    uint64
	reserved int64
}

// Reserve ensures at least need bytes are reserved under b for this lease.
func (l *AggregateLease) Reserve(b *AggregateBudget, need int64) error {
	if b == nil {
		return nil
	}
	if need < 0 {
		return b.BudgetError(math.MaxInt64)
	}
	if l.epoch != b.epoch {
		l.epoch = b.epoch
		l.reserved = 0
	}
	if need <= l.reserved {
		return nil
	}
	delta := need - l.reserved
	for {
		used := b.used.Load()
		if delta > b.limit-used {
			return &AggregateBudgetError{Limit: b.limit, Used: used, Requested: delta}
		}
		if b.used.CompareAndSwap(used, used+delta) {
			l.reserved = need
			return nil
		}
	}
}

// SaturatedBytes returns a+b saturated at math.MaxInt64 (or MaxInt64 on negative input).
func SaturatedBytes(a, b int64) int64 {
	if a < 0 || b < 0 || a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// SaturatedProduct returns a*b saturated at math.MaxInt64 (or MaxInt64 on negative input).
func SaturatedProduct(a, b int64) int64 {
	if a < 0 || b < 0 {
		return math.MaxInt64
	}
	if a == 0 || b == 0 {
		return 0
	}
	if a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

// CheckedSizeAdd adds two non-negative ints checking overflow.
func CheckedSizeAdd(left, right int) (int, bool) {
	if left < 0 || right < 0 || left > math.MaxInt-right {
		return 0, false
	}
	return left + right, true
}

// SaturatedIntAdd adds two ints saturating at math.MaxInt / math.MinInt.
func SaturatedIntAdd(left, right int) int {
	if right > 0 && left > math.MaxInt-right {
		return math.MaxInt
	}
	if right < 0 && left < math.MinInt-right {
		return math.MinInt
	}
	return left + right
}

// BoolInt returns 1 if v is true, else 0.
func BoolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
