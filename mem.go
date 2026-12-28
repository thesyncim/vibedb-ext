package ext

import (
	"github.com/thesyncim/vibemem"
)

// NewOffHeapAllocator constructs a vibemem.Allocator for off-heap extension
// working buffers with OS RSS reclamation and optional -tags memguard
// guard-page protection. Callers must call Close when finished.
func NewOffHeapAllocator(opts ...vibemem.Option) *vibemem.Allocator {
	return vibemem.New(opts...)
}

// AcquireScratch acquires an off-heap working buffer lease of size bytes from
// alloc (or from m's bound allocator when alloc is nil). Call Lease.Release
// when done to return the slot immediately without waiting for Go's GC.
func AcquireScratch(alloc *vibemem.Allocator, size int) (vibemem.Lease, error) {
	if alloc == nil {
		return vibemem.Lease{}, errInvalidArg("nil vibemem allocator")
	}
	return alloc.Acquire(size)
}

// SetAllocator binds an optional off-heap vibemem.Allocator to this Manager.
// Cloned managers share the same allocator pointer.
func (m *Manager) SetAllocator(alloc *vibemem.Allocator) {
	if m == nil {
		return
	}
	m.alloc.Store(alloc)
}

// Allocator returns the vibemem.Allocator bound to m, or nil if none is set.
func (m *Manager) Allocator() *vibemem.Allocator {
	if m == nil {
		return nil
	}
	return m.alloc.Load()
}

// AcquireScratch acquires an off-heap working buffer lease of size bytes from
// m's bound vibemem.Allocator. Returns an invalid-argument error if no
// allocator is bound.
func (m *Manager) AcquireScratch(size int) (vibemem.Lease, error) {
	if m == nil {
		return vibemem.Lease{}, errInvalidArg("nil extension manager")
	}
	return AcquireScratch(m.alloc.Load(), size)
}
