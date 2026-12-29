package slab

import (
	"sync"

	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibemem/memlife"
)

const (
	// byteSlabMinBytes is the initial dynamic slab size for ByteSlabArena.
	byteSlabMinBytes = 4 << 10
	// byteSlabMaxBytes caps standard bump-allocated slabs so tail slack stays
	// bounded while avoiding per-cell allocations. Single allocations larger
	// than this receive exact-sized dedicated slices in extra.largeSlabs.
	byteSlabMaxBytes = 256 << 10
	// queryByteSlabPoolSlots bounds the shared off-heap slab pool at 16 MiB
	// (64 * 256 KiB). Overflow falls back cleanly to Go heap allocations.
	queryByteSlabPoolSlots = 64
)

var (
	queryByteSlabOnce sync.Once
	queryByteSlabPool *memlife.TieredSlab
)

func sharedQueryByteSlabPool() *memlife.TieredSlab {
	queryByteSlabOnce.Do(func() {
		s, err := memlife.NewTieredSlab(
			memlife.TagQueryScratch,
			[]memlife.SlabTier{{Size: byteSlabMaxBytes, Capacity: queryByteSlabPoolSlots}},
			true,
		)
		if err == nil {
			queryByteSlabPool = s
		}
	})
	return queryByteSlabPool
}

// byteSlabExtra holds cold oversized-slab state and optional off-heap slab
// leases (1:1 with ByteSlabArena.slabs; zero marks a heap-backed slab) so small
// arenas avoid pointer and lease overhead.
type byteSlabExtra struct {
	largeSlabs [][]byte
	leases     []memlife.SlabLease
	largeUsed  int
}

// ByteSlabArena is a zero-unsafe bump allocator backed by immutable slabs.
// Because previously filled slabs never reallocate or move as the arena grows,
// subslices returned for earlier cells or scalars never pin abandoned
// pre-growth backing arrays in Go heap.
//
// The zero value is ready to use. When enableOffHeap is set by a strictly
// scoped owner that calls release, standard byteSlabMaxBytes slabs are leased
// from the shared memlife.TieredSlab (with clean heap fallback when full).
// reset retains warmed slabs for zero-alloc reuse; release returns every
// leased slot and drops all backing storage.
type ByteSlabArena struct {
	slabs      [][]byte       // standard bump-allocated arena slabs (4 KiB -> 256 KiB cap, or single exact slab via resetExact)
	extra      *byteSlabExtra // lazy oversized slabs + off-heap handles
	activeSlab int            // index into slabs for the current bump slab
	dataLen    int            // exact total logical payload bytes written across all slabs
	dataCap    int            // exact total byte capacity across slabs + extra.largeSlabs
	offHeap    bool           // opt-in for owners with deterministic release()
}

func (a *ByteSlabArena) EnableOffHeap() {
	if a == nil {
		return
	}
	a.offHeap = true
}

func (a *ByteSlabArena) Len() int {
	if a == nil {
		return 0
	}
	return a.dataLen
}

func (a *ByteSlabArena) Cap() int {
	if a == nil {
		return 0
	}
	return a.dataCap
}

func (a *ByteSlabArena) LargeSlabsLen() int {
	if a == nil || a.extra == nil {
		return 0
	}
	return len(a.extra.largeSlabs)
}

// SlabCount returns the number of standard bump-allocated slabs held by a.
func (a *ByteSlabArena) SlabCount() int {
	if a == nil {
		return 0
	}
	return len(a.slabs)
}

// HasExtra reports whether cold oversized/lease storage has been allocated.
func (a *ByteSlabArena) HasExtra() bool {
	return a != nil && a.extra != nil
}

// Slab returns the i-th standard slab slice (for layout/inspection tests).
func (a *ByteSlabArena) Slab(i int) []byte {
	return a.slabs[i]
}

// InstallInlineSlab installs caller-provided initial slabs (for example, a
// small inline buffer backing a single-row result) when a has no capacity yet.
func (a *ByteSlabArena) InstallInlineSlab(slabs [][]byte) {
	if a == nil || a.dataCap != 0 || len(slabs) == 0 {
		return
	}
	total := 0
	for _, s := range slabs {
		total += cap(s)
	}
	a.slabs = slabs
	a.activeSlab = 0
	a.dataLen = 0
	a.dataCap = total
}

func (a *ByteSlabArena) ensureExtra() *byteSlabExtra {
	if a.extra == nil {
		a.extra = new(byteSlabExtra)
	}
	return a.extra
}

func (a *ByteSlabArena) releaseHandles() {
	if a == nil || a.extra == nil || len(a.extra.leases) == 0 {
		return
	}
	for i := range a.extra.leases {
		a.extra.leases[i].Release()
	}
	a.extra.leases = nil
}

func (a *ByteSlabArena) Reset() {
	if a == nil {
		return
	}
	for i := range a.slabs {
		a.slabs[i] = a.slabs[i][:0]
	}
	if a.extra != nil {
		for i := range a.extra.largeSlabs {
			a.extra.largeSlabs[i] = a.extra.largeSlabs[i][:0]
		}
		a.extra.largeUsed = 0
	}
	a.activeSlab = 0
	a.dataLen = 0
}

// scrubAndReset zeros every used byte in all slabs before resetting lengths to
// zero so retained slabs cannot retain data across reuse boundaries while
// preserving exact warmed capacity and leased off-heap handles.
func (a *ByteSlabArena) ScrubAndReset() {
	if a == nil {
		return
	}
	for i := range a.slabs {
		clear(a.slabs[i])
		a.slabs[i] = a.slabs[i][:0]
	}
	if a.extra != nil {
		for i := range a.extra.largeSlabs {
			clear(a.extra.largeSlabs[i])
			a.extra.largeSlabs[i] = a.extra.largeSlabs[i][:0]
		}
		a.extra.largeUsed = 0
	}
	a.activeSlab = 0
	a.dataLen = 0
}

func (a *ByteSlabArena) Release() {
	if a == nil {
		return
	}
	a.releaseHandles()
	*a = ByteSlabArena{}
}

// resetExact prepares a contiguous single-slab fast path when the caller knows
// the exact payload size upfront (e.g. set_statement and recursive CTE
// publication). When slabs[0] already fits need, zero allocations occur.
func (a *ByteSlabArena) ResetExact(need int) {
	a.Reset()
	if need <= 0 {
		return
	}
	if len(a.slabs) > 0 && cap(a.slabs[0]) >= need {
		if a.extra != nil && len(a.extra.leases) > 1 {
			for i := 1; i < len(a.extra.leases); i++ {
				a.extra.leases[i].Release()
			}
			a.extra.leases = a.extra.leases[:1]
		}
		if len(a.slabs) > 1 {
			a.slabs = a.slabs[:1]
			if a.extra != nil {
				a.extra.largeSlabs = nil
				a.extra.largeUsed = 0
			}
			a.dataCap = cap(a.slabs[0])
		}
		return
	}
	a.releaseHandles()
	a.slabs = [][]byte{make([]byte, 0, need)}
	if a.extra != nil {
		a.extra.largeSlabs = nil
		a.extra.largeUsed = 0
	}
	a.activeSlab = 0
	a.dataLen = 0
	a.dataCap = need
}

// alloc reserves need contiguous bytes from an immutable slab without ever
// reallocating or moving previously filled slabs. The returned slice has
// len == cap == need so callers cannot accidentally append into neighbor cells.
func (a *ByteSlabArena) Alloc(need int) []byte {
	if need <= 0 {
		return nil
	}
	if a.activeSlab < len(a.slabs) {
		slab := a.slabs[a.activeSlab]
		if cap(slab)-len(slab) >= need {
			start := len(slab)
			end := start + need
			a.slabs[a.activeSlab] = slab[:end]
			a.dataLen += need
			return slab[start:end:end]
		}
	}
	if need > byteSlabMaxBytes {
		return a.allocLargeSlab(need)
	}
	return a.allocSlow(need)
}

//go:noinline
func (a *ByteSlabArena) allocLargeSlab(need int) []byte {
	ex := a.ensureExtra()
	idx := ex.largeUsed
	// Reuse any warmed unused large slab that fits to avoid churning large
	// allocations when oversized cells arrive in a different order across runs.
	for i := idx; i < len(ex.largeSlabs); i++ {
		if cap(ex.largeSlabs[i]) >= need {
			if i != idx {
				ex.largeSlabs[idx], ex.largeSlabs[i] = ex.largeSlabs[i], ex.largeSlabs[idx]
			}
			slab := ex.largeSlabs[idx][:need]
			ex.largeSlabs[idx] = slab
			ex.largeUsed++
			a.dataLen += need
			return slab[:need:need]
		}
	}
	if idx < len(ex.largeSlabs) {
		oldCap := cap(ex.largeSlabs[idx])
		ex.largeSlabs[idx] = make([]byte, need)
		a.dataCap += need - oldCap
	} else {
		ex.largeSlabs = append(ex.largeSlabs, make([]byte, need))
		a.dataCap += need
	}
	ex.largeUsed++
	slab := ex.largeSlabs[idx]
	a.dataLen += need
	return slab[:need:need]
}

//go:noinline
func (a *ByteSlabArena) allocSlow(need int) []byte {
	// Reuse a warmed subsequent slab if one fits; swap with the earliest empty
	// slot at or after activeSlab so no warmed slab is orphaned behind activeSlab.
	for next := a.activeSlab + 1; next < len(a.slabs); next++ {
		slab := a.slabs[next]
		if cap(slab)-len(slab) >= need {
			target := next
			if len(a.slabs[a.activeSlab]) == 0 {
				target = a.activeSlab
				a.slabs[target], a.slabs[next] = a.slabs[next], a.slabs[target]
			} else if next > a.activeSlab+1 && len(a.slabs[a.activeSlab+1]) == 0 {
				target = a.activeSlab + 1
				a.slabs[target], a.slabs[next] = a.slabs[next], a.slabs[target]
			}
			if target != next && a.extra != nil && len(a.extra.leases) > 0 {
				a.extra.leases[target], a.extra.leases[next] = a.extra.leases[next], a.extra.leases[target]
			}
			a.activeSlab = target
			slab = a.slabs[target]
			start := len(slab)
			end := start + need
			a.slabs[target] = slab[:end]
			a.dataLen += need
			return slab[start:end:end]
		}
	}

	slabSize := byteSlabMinBytes
	if len(a.slabs) > 0 {
		prevCap := cap(a.slabs[len(a.slabs)-1])
		if a.activeSlab < len(a.slabs) && cap(a.slabs[a.activeSlab]) > prevCap {
			prevCap = cap(a.slabs[a.activeSlab])
		}
		if prevCap >= byteSlabMaxBytes {
			slabSize = byteSlabMaxBytes
		} else if prevCap*2 > slabSize {
			slabSize = prevCap * 2
		}
	}
	if slabSize > byteSlabMaxBytes {
		slabSize = byteSlabMaxBytes
	}
	if slabSize < need {
		slabSize = need
	}
	var (
		slab  []byte
		lease memlife.SlabLease
	)
	if a.offHeap && slabSize == byteSlabMaxBytes && slabSize >= need {
		if pool := sharedQueryByteSlabPool(); pool != nil {
			if l, ok := pool.AcquireTier(0, byteSlabMaxBytes); ok {
				buf := l.Bytes()
				slab = buf[:need:byteSlabMaxBytes]
				lease = l
			}
		}
	}
	if slab == nil {
		slab = make([]byte, need, slabSize)
	}
	a.activeSlab = len(a.slabs)
	a.slabs = append(a.slabs, slab)
	if lease.IsOffHeap() {
		ex := a.ensureExtra()
		for len(ex.leases) < a.activeSlab {
			ex.leases = append(ex.leases, memlife.SlabLease{})
		}
		ex.leases = append(ex.leases, lease)
	} else if a.extra != nil && len(a.extra.leases) > 0 {
		a.extra.leases = append(a.extra.leases, memlife.SlabLease{})
	}
	a.dataCap += slabSize
	a.dataLen += need
	return slab[:need:need]
}

func (a *ByteSlabArena) AppendBytes(src []byte) []byte {
	if len(src) == 0 {
		return nil
	}
	dst := a.Alloc(len(src))
	copy(dst, src)
	return dst
}

func (a *ByteSlabArena) AppendString(s string) string {
	if len(s) == 0 {
		return ""
	}
	dst := a.Alloc(len(s))
	copy(dst, s)
	return byteview.String(dst)
}

func (a *ByteSlabArena) AppendJSONString(s string) []byte {
	n := int(jsonStringEncodedLen(s))
	dst := a.Alloc(n)
	out := appendJSONString(dst[:0], s)
	return out[:len(out):len(out)]
}

// jsonStringEncodedLen returns the exact byte length produced by appendJSONString(dst, s).
func jsonStringEncodedLen(s string) int64 {
	var extra int64 = 2 // opening and closing quotes
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		switch c {
		case '"', '\\', '\n', '\r', '\t':
			extra++
		default:
			extra += 5 // \u00XX is 6 bytes vs 1 original byte
		}
	}
	return saturatedBytes(int64(len(s)), extra)
}

func saturatedBytes(a, b int64) int64 {
	if b > 0 && a > int64(^uint64(0)>>1)-b {
		return int64(^uint64(0) >> 1)
	}
	return a + b
}

func appendJSONString(dst []byte, s string) []byte {
	const hex = "0123456789abcdef"
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			dst = append(dst, c)
			continue
		}
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
	}
	return append(dst, '"')
}
