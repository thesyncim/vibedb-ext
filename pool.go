package ext

import (
	"sync"

	"github.com/thesyncim/vibekit/bufpoison"
)

// scratchPool is a typed, bounded wrapper around sync.Pool for reusable
// pointer-free scratch buffers. Returning false from reset drops the item so
// oversized outliers or dirty state cannot stay pinned in the pool.
type scratchPool[T any] struct {
	raw   sync.Pool
	init  func() *T
	reset func(*T) bool
}

func newScratchPool[T any](init func() *T, reset func(*T) bool) scratchPool[T] {
	return scratchPool[T]{
		init:  init,
		reset: reset,
	}
}

func (p *scratchPool[T]) Get() *T {
	if v := p.raw.Get(); v != nil {
		return v.(*T)
	}
	if p.init != nil {
		return p.init()
	}
	return new(T)
}

func (p *scratchPool[T]) Put(v *T) {
	if v == nil {
		return
	}
	if p.reset != nil && !p.reset(v) {
		return
	}
	p.raw.Put(v)
}

// reuseCap returns s[:0] without clearing elements for scalar/pointer-free
// slices, or nil if cap(s) exceeds maxCap.
func reuseCap[S ~[]E, E any](s S, maxCap int) S {
	if maxCap >= 0 && cap(s) > maxCap {
		return nil
	}
	return s[:0]
}

// reuseBytes overwrites b up to its capacity when built with -race or
// -tags bufpoison and returns b[:0], or nil if cap(b) exceeds maxCap.
func reuseBytes(b []byte, maxCap int) []byte {
	if maxCap >= 0 && cap(b) > maxCap {
		return nil
	}
	bufpoison.Fill(b)
	return b[:0]
}
