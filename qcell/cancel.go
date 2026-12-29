// Package qcell provides the compact, pointer-free value, spool, budget,
// hashing, and cancellation primitives shared by vibedb-ext's relational
// execution kernels (setkernel and windowkernel).
package qcell

import (
	"errors"
	"sync/atomic"
)

// ErrCanceled reports that an execution observed its CancelFlag.
var ErrCanceled = errors.New("qcell: execution canceled")

const cancellationCheckMask = 255

// CancelFlag is a reusable, allocation-free cooperative cancellation signal.
// Its zero value is ready to use and must not be copied after first use.
type CancelFlag struct {
	canceled atomic.Bool
	done     <-chan struct{}
	shed     *atomic.Bool
}

// BindShed binds an optional node-memory shed signal.
func (f *CancelFlag) BindShed(shed *atomic.Bool) { f.shed = shed }

// BindDone binds a cancellation channel without starting a watcher goroutine.
func (f *CancelFlag) BindDone(done <-chan struct{}) { f.done = done }

// Cancel requests cooperative cancellation. Safe concurrently and idempotent.
func (f *CancelFlag) Cancel() {
	if f != nil {
		f.canceled.Store(true)
	}
}

// Canceled reports an explicit cancellation, shed signal, or closed done channel.
func (f *CancelFlag) Canceled() bool {
	if f == nil {
		return false
	}
	if f.canceled.Load() {
		return true
	}
	if f.shed != nil && f.shed.Load() {
		return true
	}
	return f.doneCanceled()
}

func (f *CancelFlag) doneCanceled() bool {
	if f.done == nil {
		return false
	}
	select {
	case <-f.done:
		return true
	default:
		return false
	}
}

// Take atomically consumes an explicit cancellation signal.
func (f *CancelFlag) Take() bool {
	return f != nil && (f.canceled.Swap(false) || f.doneCanceled())
}

// Reset clears the explicit cancellation signal.
func (f *CancelFlag) Reset() {
	if f != nil {
		f.canceled.Store(false)
	}
}

// Err returns ErrCanceled if f is canceled, else nil.
func (f *CancelFlag) Err() error {
	if f.Canceled() {
		return ErrCanceled
	}
	return nil
}

// Checkpoint probes cancellation every 256 iterations.
func (f *CancelFlag) Checkpoint(at int) error {
	if f != nil && at&cancellationCheckMask == 0 && f.Canceled() {
		return ErrCanceled
	}
	return nil
}
