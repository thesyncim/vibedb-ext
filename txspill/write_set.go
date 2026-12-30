package txspill

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibekit/bytemap"
)

// KeySpan locates one key's bytes inside WriteSet's keyArena.
type KeySpan struct {
	Off uint32
	Len uint32
}

// Keep at most the table shell's key count and bounded key-arena capacity when
// reusing a write set across transactions.
const (
	MaxReusableMutations = 256
	MaxReusableKeyBytes  = 16 << 10
)

// ErrSpilledWriteSetClone reports DDL inside a savepoint after a table's
// write set moved to disk; the pre-DDL backup would copy the whole set.
var ErrSpilledWriteSetClone = fmt.Errorf("%w: DDL inside a savepoint after a table's pending writes spilled to disk", ErrTransactionTooLarge)

// WriteSet is one table's pending writes in a transaction: at most one entry
// per primary key, enumerable in first-write order.
//
// Heap entries live in a contiguous value slice paired with a pointer-free
// key arena/span slab and a byte-keyed bytemap index (zero per-row heap
// allocations and zero duplicate []string order slice). When spilled, every
// entry lives in Spill and the heap slab fields are empty.
type WriteSet struct {
	index    *bytemap.Table[uint32]
	entries  []Mutation
	keyArena []byte
	keySpans []KeySpan
	spill    *Set
	delta    int64
}

// Spill returns the backing spilled Set, or nil if w is heap-backed.
func (w *WriteSet) Spill() *Set { return w.spill }

// SetSpill switches w to a spilled Set with the given live-row delta.
func (w *WriteSet) SetSpill(s *Set, delta int64) {
	w.spill = s
	w.delta = delta
	w.index = nil
	w.entries = nil
	w.keyArena = nil
	w.keySpans = nil
}

// AddDelta adjusts the spilled set's tracked live-row delta.
func (w *WriteSet) AddDelta(d int64) { w.delta += d }

// Entries returns the heap slab entries slice (nil when spilled).
func (w *WriteSet) Entries() []Mutation { return w.entries }

// KeySpans returns the heap slab key-span slice (nil when spilled).
func (w *WriteSet) KeySpans() []KeySpan { return w.keySpans }

// KeyArena returns the heap slab key-arena bytes (nil when spilled).
func (w *WriteSet) KeyArena() []byte { return w.keyArena }

// Len implements BinaryKeys for the heap write set.
func (w *WriteSet) Len() int { return len(w.entries) }

// Key implements BinaryKeys for the heap write set without allocation.
func (w *WriteSet) Key(i int) []byte { return w.KeyBytes(i) }

// KeyBytes returns a read-only, capacity-capped view of the i-th key in
// first-write order.
func (w *WriteSet) KeyBytes(i int) []byte {
	sp := w.keySpans[i]
	return w.keyArena[sp.Off : sp.Off+sp.Len : sp.Off+sp.Len]
}

// Count reports the number of distinct keys written.
func (w *WriteSet) Count() int {
	if w.spill != nil {
		return int(w.spill.count)
	}
	return len(w.entries)
}

// FindIndex returns key's 0-based slot in the heap value slab.
func (w *WriteSet) FindIndex(key string) (int, bool) {
	if w.index == nil {
		return 0, false
	}
	idx, ok := w.index.GetString(key)
	return int(idx), ok
}

// Get returns key's pending entry.
func (w *WriteSet) Get(key string) (Mutation, bool) {
	if w.spill != nil {
		return w.spill.Get(key)
	}
	if w.index == nil {
		return Mutation{}, false
	}
	if idx, ok := w.index.GetString(key); ok {
		return w.entries[idx], true
	}
	return Mutation{}, false
}

// GetAt returns key's first-write position and pending entry in one lookup.
func (w *WriteSet) GetAt(key string) (int, Mutation, bool) {
	if w.spill != nil {
		i, _, ok := w.spill.Find(key, w.spill.Hash(key))
		if !ok {
			return 0, Mutation{}, false
		}
		return int(i), w.spill.MutationOf(w.spill.Entry(i)), true
	}
	if w.index == nil {
		return 0, Mutation{}, false
	}
	if idx, ok := w.index.GetString(key); ok {
		return int(idx), w.entries[idx], true
	}
	return 0, Mutation{}, false
}

// Position returns key's place in first-write order.
func (w *WriteSet) Position(key string) (int, bool) {
	if w.spill != nil {
		i, _, ok := w.spill.Find(key, w.spill.Hash(key))
		return int(i), ok
	}
	if w.index == nil {
		return 0, false
	}
	if idx, ok := w.index.GetString(key); ok {
		return int(idx), true
	}
	return 0, false
}

// Has reports whether key has a pending entry.
func (w *WriteSet) Has(key string) bool {
	if w.spill != nil {
		_, ok := w.spill.Get(key)
		return ok
	}
	return w.index != nil && w.index.HasString(key)
}

// HasBytes reports whether key has a pending entry without allocating a string.
func (w *WriteSet) HasBytes(key []byte) bool {
	if w.spill != nil {
		_, ok := w.spill.Get(byteview.String(key))
		return ok
	}
	return w.index != nil && w.index.Has(key)
}

// At returns the i-th distinct key in first-write order and its entry.
func (w *WriteSet) At(i int) (string, Mutation) {
	if w.spill != nil {
		return w.spill.At(i)
	}
	return byteview.String(w.KeyBytes(i)), w.entries[i]
}

// Entry returns key's mutable entry for the heap set's own writers. The
// returned pointer is valid only until the next insert/append that may
// reallocate entries. A spilled set has no addressable entries.
func (w *WriteSet) Entry(key string) (*Mutation, bool) {
	if w.index == nil {
		return nil, false
	}
	if idx, ok := w.index.GetString(key); ok {
		return &w.entries[idx], true
	}
	return nil, false
}

// Reserve pre-sizes the heap slab for n additional entries.
func (w *WriteSet) Reserve(n int) {
	if n <= 0 {
		return
	}
	if w.index == nil {
		w.index = bytemap.NewTable[uint32](n)
	} else {
		w.index.Reserve(len(w.entries) + n)
	}
	w.entries = slices.Grow(w.entries, n)
	w.keySpans = slices.Grow(w.keySpans, n)
}

func growReusable[T any](s []T) []T {
	if len(s) < cap(s) || len(s) >= MaxReusableMutations {
		return s
	}
	grown := make([]T, len(s), min(max(2*len(s), 8), MaxReusableMutations))
	copy(grown, s)
	return grown
}

// InsertValue appends a new key and entry by value, returning its slot index.
// The caller guarantees key is not already present. Key bytes are copied into
// keyArena and the index arena so callers need not keep key alive.
func (w *WriteSet) InsertValue(key string, entry Mutation) int {
	return w.InsertBytes(byteview.Bytes(key), entry)
}

// InsertBytes appends a new binary key and entry by value without allocating a
// string. The caller guarantees key is not already present.
func (w *WriteSet) InsertBytes(key []byte, entry Mutation) int {
	if w.index == nil {
		w.index = bytemap.NewTable[uint32](0)
	}
	idx := len(w.entries)
	off := uint32(len(w.keyArena))
	w.keyArena = append(w.keyArena, key...)
	w.keySpans = append(growReusable(w.keySpans), KeySpan{Off: off, Len: uint32(len(key))})
	w.entries = append(growReusable(w.entries), entry)
	w.index.Put(key, uint32(idx))
	return idx
}

// Insert adds a new key with entry copied by value. The caller guarantees key
// is not present.
func (w *WriteSet) Insert(key string, entry *Mutation) {
	w.InsertValue(key, *entry)
}

// AppendBulk appends rows encoded in keyArena/docArena directly into the heap
// value slab without creating a string copy of keyArena or a separate
// []Mutation allocation.
func (w *WriteSet) AppendBulk(
	keyArena []byte,
	keyOffs []uint32,
	docArena []byte,
	docOffs []uint32,
	rows int,
	rev uint64,
) {
	if rows <= 0 {
		return
	}
	baseIdx := len(w.entries)
	baseKeyOff := uint32(len(w.keyArena))
	if w.index == nil {
		w.index = bytemap.NewTable[uint32](max(rows, 4096))
	} else {
		w.index.Reserve(baseIdx + rows)
	}
	w.keyArena = append(w.keyArena, keyArena...)
	w.keySpans = slices.Grow(w.keySpans, rows)[:baseIdx+rows]
	w.entries = slices.Grow(w.entries, rows)[:baseIdx+rows]
	spans := w.keySpans[baseIdx : baseIdx+rows]
	entries := w.entries[baseIdx : baseIdx+rows]
	for r := range rows {
		kStart, kEnd := keyOffs[r], keyOffs[r+1]
		dStart, dEnd := docOffs[r], docOffs[r+1]
		spans[r] = KeySpan{Off: baseKeyOff + kStart, Len: kEnd - kStart}
		entries[r] = Mutation{
			Bytes:            docArena[dStart:dEnd:dEnd],
			ConflictRevision: rev,
		}
		w.index.Put(keyArena[kStart:kEnd], uint32(baseIdx+r))
	}
}

// AppendSortedPerm fills dst with slot indices [0..len(entries)) ordered by
// key bytes ascending.
func (w *WriteSet) AppendSortedPerm(dst []uint32) []uint32 {
	n := len(w.entries)
	dst = slices.Grow(dst[:0], n)[:n]
	for i := range n {
		dst[i] = uint32(i)
	}
	slices.SortFunc(dst, func(a, b uint32) int {
		return bytes.Compare(w.KeyBytes(int(a)), w.KeyBytes(int(b)))
	})
	return dst
}

// Truncate drops every key first written at or after position n.
func (w *WriteSet) Truncate(n int) error {
	if w.spill != nil {
		for i := w.Count() - 1; i >= n; i-- {
			_, m := w.spill.At(i)
			w.delta -= RowDelta(m)
		}
		return w.spill.Truncate(uint64(n))
	}
	if n >= len(w.entries) {
		return nil
	}
	if n == 0 {
		w.Clear()
		return nil
	}
	if w.index != nil {
		for i := n; i < len(w.entries); i++ {
			w.index.Delete(w.KeyBytes(i))
		}
	}
	w.keyArena = w.keyArena[:w.keySpans[n].Off]
	clear(w.entries[n:])
	w.entries = w.entries[:n]
	w.keySpans = w.keySpans[:n]
	return nil
}

// RowDelta is m's contribution to the table's live-row count.
func RowDelta(m Mutation) int64 {
	switch {
	case m.Existed && m.Remove:
		return -1
	case !m.Existed && !m.Remove:
		return 1
	}
	return 0
}

// LenDelta reports the live-row delta of the whole set.
func (w *WriteSet) LenDelta() int64 {
	if w.spill != nil {
		return w.delta
	}
	var delta int64
	for i := range w.entries {
		delta += RowDelta(w.entries[i])
	}
	return delta
}

// ReleaseOversized drops heap buffers that grew beyond the reuse limits.
func (w *WriteSet) ReleaseOversized() {
	if cap(w.entries) > MaxReusableMutations {
		w.entries = nil
	}
	if cap(w.keySpans) > MaxReusableMutations {
		w.keySpans = nil
	}
	if cap(w.keyArena) > MaxReusableKeyBytes {
		w.keyArena = nil
	}
	if w.index != nil && w.index.SlotCount() > MaxReusableMutations*2 {
		w.index = nil
	}
}

// Reset empties the set for a new transaction, keeping bounded storage. A set
// that will not be written drops its index instead.
func (w *WriteSet) Reset(allocate bool) {
	w.spill, w.delta = nil, 0
	clear(w.entries)
	w.entries = w.entries[:0]
	w.keySpans = w.keySpans[:0]
	w.keyArena = w.keyArena[:0]
	w.ReleaseOversized()
	if !allocate {
		w.index = nil
		return
	}
	if w.index != nil {
		w.index.Reset()
	}
}

// Clear drops every entry and keeps bounded allocated storage.
func (w *WriteSet) Clear() {
	// A spilled set's file regions stay allocated until the transaction
	// ends; the next writes start a fresh heap set.
	w.Reset(true)
}

// CloneHeap returns a deep copy whose entries and documents share nothing with
// w. The caller has checked that w is not spilled.
func (w *WriteSet) CloneHeap() WriteSet {
	n := len(w.entries)
	if n == 0 {
		return WriteSet{}
	}
	out := WriteSet{
		index:    bytemap.NewTable[uint32](n),
		entries:  make([]Mutation, n),
		keyArena: append([]byte(nil), w.keyArena...),
		keySpans: append([]KeySpan(nil), w.keySpans...),
	}
	for i := range n {
		src := &w.entries[i]
		dst := Mutation{
			Remove:           src.Remove,
			Existed:          src.Existed,
			ConflictRevision: src.ConflictRevision,
		}
		if len(src.Document()) != 0 {
			dst.Bytes = append([]byte(nil), src.Document()...)
		}
		out.entries[i] = dst
		sp := out.keySpans[i]
		out.index.Put(out.keyArena[sp.Off:sp.Off+sp.Len], uint32(i))
	}
	return out
}
