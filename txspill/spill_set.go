package txspill

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"hash/maphash"
	"math"
	"math/bits"

	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibemem/memlife"
)

// Set is one table's write set on disk, backed by a Spill file.
type Set struct {
	sp   *Spill
	seed maphash.Seed

	data     []Region
	dataTail uint64
	// dataLast[r] is one past the highest entry ordinal whose image was ever
	// written into data region r. A committed stage releases region r once
	// apply passes it.
	dataLast []uint64

	entries []Region
	count   uint64
	// ascending is set while every new key arrived above the previous new
	// key, so first-write order is key order. An ascending set needs no
	// hash table: a key above the last one is new, and any other key is
	// found by binary search. The table is built when order first breaks.
	ascending bool

	table     Region
	slots     uint64
	slotShift uint

	// Appends are staged in two reused buffers and written in large
	// chunks: dbuf holds data region bytes [dbufAt, dataTail) of the last
	// data region, ebuf holds the entries from ordinal ebufFirst. A read
	// that hands out a view of buffered bytes writes them first; reads that
	// only compare or decode use the buffer directly.
	dbuf       []byte
	dbufAt     uint64
	dbufHolder *[]byte
	ebuf       []byte
	ebufFirst  uint64
	ebufHolder *[]byte

	scratch [EntryBytes]byte
}

var (
	dataBufPool  = memlife.NewBytePool(dataInit, dataBuffer)
	entryBufPool = memlife.NewBytePool(entryInit, entryBuffer)
)

// dataBuffer and entryBuffer cap the append buffers: large enough that the
// file system allocates and writes in big extents, small enough to stay a
// fixed cost per spilled table. Buffers start smaller and double on demand so
// small batches avoid pinning full-sized slabs.
const (
	dataInit    = 64 << 10
	dataBuffer  = 1 << 20
	entryInit   = 512 * EntryBytes
	entryBuffer = 4096 * EntryBytes
)

// Every region is a multiple of Align. Shared read-only source for pwrite.
var spillZeros [Align]byte

// Entry is one decoded fixed-width metadata record in a Set.
type Entry struct {
	Hash, Region, Off, DocLen, DocCap, Rev uint64
	KeyLen, Flags, Sum                     uint32
}

// NewSet allocates a new empty Set on sp. sp may be non-nil to register
// buffer cleanup with sp.Close.
func (sp *Spill) NewSet() (*Set, error) {
	set := &Set{sp: sp, seed: maphash.MakeSeed(), ascending: true}
	if sp != nil {
		sp.sets = append(sp.sets, set)
		return set, sp.err
	}
	return set, nil
}

// NewRecoverySet creates a Set initialized from recovered stage metadata.
func NewRecoverySet(sp *Spill, count uint64, ascending bool, data, entries []Region, table Region, slots uint64, slotShift uint, dataTail uint64) *Set {
	set := &Set{
		sp:        sp,
		seed:      maphash.MakeSeed(),
		data:      data,
		dataTail:  dataTail,
		entries:   entries,
		count:     count,
		ascending: ascending,
		table:     table,
		slots:     slots,
		slotShift: slotShift,
	}
	if sp != nil {
		sp.sets = append(sp.sets, set)
	}
	return set
}

// Spill returns the owning Spill file.
func (w *Set) Spill() *Spill { return w.sp }

// Count returns the number of distinct entries in w.
func (w *Set) Count() uint64 { return w.count }

// Ascending reports whether entries are still in strictly ascending key order.
func (w *Set) Ascending() bool { return w.ascending }

// DataRegions returns the backing data regions.
func (w *Set) DataRegions() []Region { return w.data }

// EntryRegions returns the backing entry regions.
func (w *Set) EntryRegions() []Region { return w.entries }

// TableRegion returns the hash-table region, if allocated.
func (w *Set) TableRegion() Region { return w.table }

// DataLast returns per-data-region last-entry watermarks.
func (w *Set) DataLast() []uint64 { return w.dataLast }

// SetDataLast replaces the per-data-region last-entry watermarks.
func (w *Set) SetDataLast(last []uint64) { w.dataLast = last }

// DataTail returns the current write tail in the last data region.
func (w *Set) DataTail() uint64 { return w.dataTail }

// Slots returns the allocated hash-table slot count.
func (w *Set) Slots() uint64 { return w.slots }

// SlotShift returns the shift applied to hashes for the current slot count.
func (w *Set) SlotShift() uint { return w.slotShift }

// ClearDataRegion drops the reference to data region r after it has been released.
func (w *Set) ClearDataRegion(r int) { w.data[r] = Region{} }

// ClearEntryRegion drops the reference to entry region r after it has been released.
func (w *Set) ClearEntryRegion(r int) { w.entries[r] = Region{} }

func (w *Set) acquireDataBuf(need int) {
	w.dbufHolder = dataBufPool.Get(min(need, dataBuffer))
	w.dbuf = *w.dbufHolder
}

func ensureSpillBufCap(buf *[]byte, holder **[]byte, need, maxCap int) {
	if need <= cap(*buf) {
		return
	}
	size := min(max(cap(*buf)*2, need), maxCap)
	grown := make([]byte, len(*buf), size)
	copy(grown, *buf)
	*buf = grown
	**holder = grown
}

func (w *Set) ensureDataBufCap(need int) {
	ensureSpillBufCap(&w.dbuf, &w.dbufHolder, need, dataBuffer)
}

func (w *Set) acquireEntryBuf() {
	w.ebufHolder = entryBufPool.Get(0)
	w.ebuf = *w.ebufHolder
}

func (w *Set) ensureEntryBufCap(need int) {
	ensureSpillBufCap(&w.ebuf, &w.ebufHolder, need, entryBuffer)
}

// ReleaseBuffers returns any unflushed staging buffers to the shared pools.
func (w *Set) ReleaseBuffers() {
	if w.dbufHolder != nil {
		dataBufPool.Put(w.dbufHolder)
		w.dbufHolder = nil
		w.dbuf = nil
	}
	if w.ebufHolder != nil {
		entryBufPool.Put(w.ebufHolder)
		w.ebufHolder = nil
		w.ebuf = nil
	}
}

// AllocTable allocates a writable hash table of slots slots.
func (w *Set) AllocTable(slots uint64) error {
	off, mem, err := w.sp.TableRegion(slots * SlotBytes)
	if err != nil {
		return err
	}
	w.table = Region{Off: off, Mem: mem}
	w.slots = slots
	w.slotShift = uint(64 - bits.TrailingZeros64(slots))
	return nil
}

// Hash hashes key with w's per-set seed.
func (w *Set) Hash(key string) uint64 {
	return maphash.String(w.seed, key)
}

func (w *Set) home(h uint64) uint64 { return h >> w.slotShift }

func (w *Set) slotAt(pos uint64) (hash, ordinal uint64) {
	b := w.table.Mem[pos*SlotBytes:]
	return binary.LittleEndian.Uint64(b), binary.LittleEndian.Uint64(b[8:])
}

func (w *Set) writeSlot(pos, hash, ordinal uint64) {
	b := w.table.Mem[pos*SlotBytes : pos*SlotBytes+SlotBytes]
	binary.LittleEndian.PutUint64(b, hash)
	binary.LittleEndian.PutUint64(b[8:], ordinal)
}

// EntryLocation maps an ordinal to its entry region and byte offset.
func EntryLocation(i uint64) (region int, offset uint64) {
	q := i/EntryBase + 1
	k := 63 - bits.LeadingZeros64(q)
	first := uint64(EntryBase) * ((uint64(1) << k) - 1)
	return k, (i - first) * EntryBytes
}

// Entry decodes entry ordinal i from the append buffer or mapped entry region.
func (w *Set) Entry(i uint64) Entry {
	var b []byte
	if at := (i - w.ebufFirst) * EntryBytes; i >= w.ebufFirst && at < uint64(len(w.ebuf)) {
		b = w.ebuf[at : at+EntryBytes]
	} else {
		region, offset := EntryLocation(i)
		b = w.entries[region].Mem[offset : offset+EntryBytes]
		w.sp.Touch(EntryBytes)
	}
	return Entry{
		Hash:   binary.LittleEndian.Uint64(b[0:]),
		Region: binary.LittleEndian.Uint64(b[8:]),
		Off:    binary.LittleEndian.Uint64(b[16:]),
		DocLen: binary.LittleEndian.Uint64(b[24:]),
		DocCap: binary.LittleEndian.Uint64(b[32:]),
		Rev:    binary.LittleEndian.Uint64(b[40:]),
		KeyLen: binary.LittleEndian.Uint32(b[48:]),
		Flags:  binary.LittleEndian.Uint32(b[52:]),
		Sum:    binary.LittleEndian.Uint32(b[56:]),
	}
}

// WriteEntry encodes e at ordinal i, staging sequential appends in ebuf.
func (w *Set) WriteEntry(i uint64, e Entry) error {
	region, offset := EntryLocation(i)
	for region >= len(w.entries) {
		size := uint64(EntryBase) << len(w.entries) * EntryBytes
		off, mem, err := w.sp.Region(size)
		if err != nil {
			return err
		}
		w.entries = append(w.entries, Region{Off: off, Mem: mem})
	}
	var b []byte
	switch at := (i - w.ebufFirst) * EntryBytes; {
	case i >= w.ebufFirst && at < uint64(len(w.ebuf)):
		b = w.ebuf[at : at+EntryBytes]
	case i >= w.ebufFirst && at == uint64(len(w.ebuf)):
		// The next append. The buffer holds one region's entries only.
		if len(w.ebuf) == entryBuffer || (len(w.ebuf) != 0 && region != w.ebufRegion()) {
			if err := w.FlushEntries(); err != nil {
				return err
			}
		}
		if w.ebuf == nil {
			w.acquireEntryBuf()
		} else {
			w.ensureEntryBufCap(len(w.ebuf) + EntryBytes)
		}
		if len(w.ebuf) == 0 {
			w.ebufFirst = i
		}
		w.ebuf = w.ebuf[:len(w.ebuf)+EntryBytes]
		b = w.ebuf[len(w.ebuf)-EntryBytes:]
	default:
		b = w.scratch[:]
	}
	binary.LittleEndian.PutUint64(b[0:], e.Hash)
	binary.LittleEndian.PutUint64(b[8:], e.Region)
	binary.LittleEndian.PutUint64(b[16:], e.Off)
	binary.LittleEndian.PutUint64(b[24:], e.DocLen)
	binary.LittleEndian.PutUint64(b[32:], e.DocCap)
	binary.LittleEndian.PutUint64(b[40:], e.Rev)
	binary.LittleEndian.PutUint32(b[48:], e.KeyLen)
	binary.LittleEndian.PutUint32(b[52:], e.Flags)
	binary.LittleEndian.PutUint32(b[56:], e.Sum)
	binary.LittleEndian.PutUint32(b[60:], 0)
	if &b[0] == &w.scratch[0] {
		return w.sp.WriteAt(b, w.entries[region].Off+offset)
	}
	return nil
}

func (w *Set) ebufRegion() int {
	region, _ := EntryLocation(w.ebufFirst)
	return region
}

// FlushEntries writes the buffered entries with one write.
func (w *Set) FlushEntries() error {
	if len(w.ebuf) == 0 {
		return w.sp.err
	}
	region, offset := EntryLocation(w.ebufFirst)
	if err := w.sp.WriteAt(w.ebuf, w.entries[region].Off+offset); err != nil {
		return err
	}
	w.ebufFirst += uint64(len(w.ebuf)) / EntryBytes
	w.ebuf = w.ebuf[:0]
	return nil
}

// FlushData writes the buffered data bytes with one write.
func (w *Set) FlushData() error {
	if len(w.dbuf) == 0 {
		return w.sp.err
	}
	region := &w.data[len(w.data)-1]
	if err := w.sp.WriteAt(w.dbuf, region.Off+w.dbufAt); err != nil {
		return err
	}
	w.dbufAt += uint64(len(w.dbuf))
	w.dbuf = w.dbuf[:0]
	return nil
}

// Flush writes every buffered append, so the file holds the whole set, and
// returns the staging buffers to the shared pools.
func (w *Set) Flush() error {
	if err := w.FlushData(); err != nil {
		return err
	}
	if err := w.FlushEntries(); err != nil {
		return err
	}
	w.ReleaseBuffers()
	return nil
}

// BytesAt returns n bytes of data region r at off without writing buffered
// bytes out. The slice may alias the append buffer: callers only compare
// or checksum it and never retain it.
func (w *Set) BytesAt(r, off, n uint64) []byte {
	if len(w.dbuf) != 0 && r == uint64(len(w.data)-1) && off >= w.dbufAt {
		at := off - w.dbufAt
		return w.dbuf[at : at+n : at+n]
	}
	w.sp.Touch(n)
	mem := w.data[r].Mem
	return mem[off : off+n : off+n]
}

// ViewAt returns n bytes of data region r at off as a view that stays valid
// until the transaction ends, writing buffered bytes out first if needed.
func (w *Set) ViewAt(r, off, n uint64) []byte {
	if len(w.dbuf) != 0 && r == uint64(len(w.data)-1) && off+n > w.dbufAt {
		// A failed write poisons the spill; the view then reads zeros and
		// nothing built from it can commit.
		_ = w.FlushData()
	}
	w.sp.Touch(n)
	mem := w.data[r].Mem
	return mem[off : off+n : off+n]
}

// KeyOf returns e's key as a stable view valid until the spill closes.
func (w *Set) KeyOf(e Entry) string {
	return byteview.String(w.ViewAt(e.Region, e.Off, uint64(e.KeyLen)))
}

// KeyBytes returns e's key for comparison only; it may alias the append buffer.
func (w *Set) KeyBytes(e Entry) string {
	return byteview.String(w.BytesAt(e.Region, e.Off, uint64(e.KeyLen)))
}

// MutationOf returns the Mutation represented by e.
func (w *Set) MutationOf(e Entry) Mutation {
	m := Mutation{
		Remove:           e.Flags&FlagRemove != 0,
		Existed:          e.Flags&FlagExisted != 0,
		ConflictRevision: e.Rev,
	}
	if !m.Remove {
		m.Bytes = w.ViewAt(e.Region, e.Off+uint64(e.KeyLen), e.DocLen)
	}
	return m
}

// StageEntry returns entry i for apply after checking it against its region
// and its checksum. key and doc point into the mapping.
func (w *Set) StageEntry(i uint64) (key, doc []byte, remove, existed bool, err error) {
	e := w.Entry(i)
	if e.Region >= uint64(len(w.data)) {
		return nil, nil, false, false, fmt.Errorf("%w: entry %d names data region %d", ErrStagedCommitCorrupt, i, e.Region)
	}
	mem := w.data[e.Region].Mem
	keyEnd, c1 := bits.Add64(e.Off, uint64(e.KeyLen), 0)
	docEnd, c2 := bits.Add64(keyEnd, e.DocLen, 0)
	if c1 != 0 || c2 != 0 || docEnd > uint64(len(mem)) {
		return nil, nil, false, false, fmt.Errorf("%w: entry %d lies outside its region", ErrStagedCommitCorrupt, i)
	}
	key, doc = mem[e.Off:keyEnd:keyEnd], mem[keyEnd:docEnd:docEnd]
	w.sp.Touch(uint64(e.KeyLen) + e.DocLen)
	if w.ImageSum(byteview.String(key), doc, e.Flags) != e.Sum {
		return nil, nil, false, false, fmt.Errorf("%w: entry %d checksum", ErrStagedCommitCorrupt, i)
	}
	return key, doc, e.Flags&FlagRemove != 0, e.Flags&FlagExisted != 0, nil
}

// Find returns key's ordinal and, for a hashed set, its slot position.
func (w *Set) Find(key string, h uint64) (ordinal, pos uint64, ok bool) {
	if w.table.Mem == nil {
		return w.search(key)
	}
	mask := w.slots - 1
	for pos = w.home(h); ; pos = (pos + 1) & mask {
		w.sp.Touch(PageBytes)
		slotHash, slotOrdinal := w.slotAt(pos)
		if slotOrdinal == 0 {
			return 0, pos, false
		}
		if slotHash == h {
			// The entry and its key are two more random pages.
			w.sp.Touch(2 * PageBytes)
			if w.KeyBytes(w.Entry(slotOrdinal-1)) == key {
				return slotOrdinal - 1, pos, true
			}
		}
	}
}

// search finds key in an ascending set without a hash table: entries are in
// key order, so a key above the last is absent and any other is found by
// binary search.
func (w *Set) search(key string) (ordinal, pos uint64, ok bool) {
	if w.count == 0 || key > w.KeyBytes(w.Entry(w.count-1)) {
		return w.count, 0, false
	}
	lo, hi := uint64(0), w.count
	for lo < hi {
		mid := lo + (hi-lo)/2
		w.sp.Touch(2 * PageBytes)
		switch k := w.KeyBytes(w.Entry(mid)); {
		case k == key:
			return mid, 0, true
		case k < key:
			lo = mid + 1
		default:
			hi = mid
		}
	}
	return lo, 0, false
}

// Get looks up key in w.
func (w *Set) Get(key string) (Mutation, bool) {
	i, _, ok := w.Find(key, w.Hash(key))
	if !ok {
		return Mutation{}, false
	}
	w.sp.Touch(PageBytes)
	return w.MutationOf(w.Entry(i)), true
}

// At returns the i-th key and Mutation in first-write order.
func (w *Set) At(i int) (string, Mutation) {
	e := w.Entry(uint64(i))
	return w.KeyOf(e), w.MutationOf(e)
}

// AppendData writes key and doc as one record with capacity docCap and
// returns its location. Records are staged in the append buffer and written
// in large chunks.
func (w *Set) AppendData(ordinal uint64, key string, doc []byte, docCap uint64) (uint64, uint64, error) {
	need := uint64(len(key)) + docCap
	if len(w.data) == 0 || uint64(len(w.data[len(w.data)-1].Mem))-w.dataTail < need {
		if err := w.FlushData(); err != nil {
			return 0, 0, err
		}
		size := uint64(DataMin) << min(len(w.data), 10)
		if size > DataMax {
			size = DataMax
		}
		if need > size {
			size = AlignSize(need)
		}
		off, mem, err := w.sp.Region(size)
		if err != nil {
			return 0, 0, err
		}
		w.data = append(w.data, Region{Off: off, Mem: mem})
		w.dataLast = append(w.dataLast, 0)
		w.dataTail, w.dbufAt = 0, 0
	}
	region := uint64(len(w.data) - 1)
	at := w.dataTail
	if need > dataBuffer {
		if err := w.FlushData(); err != nil {
			return 0, 0, err
		}
		base := w.data[region].Off + at
		if err := w.sp.WriteAt(byteview.Bytes(key), base); err != nil {
			return 0, 0, err
		}
		if err := w.sp.WriteAt(doc, base+uint64(len(key))); err != nil {
			return 0, 0, err
		}
		w.dbufAt = at + need
	} else {
		if uint64(len(w.dbuf))+need > dataBuffer {
			if err := w.FlushData(); err != nil {
				return 0, 0, err
			}
		}
		if w.dbuf == nil {
			w.acquireDataBuf(int(need))
		} else {
			w.ensureDataBufCap(len(w.dbuf) + int(need))
		}
		w.dbuf = append(w.dbuf, key...)
		w.dbuf = append(w.dbuf, doc...)
		w.dbuf = w.dbuf[:uint64(len(w.dbuf))+docCap-uint64(len(doc))]
	}
	w.dataTail += need
	w.dataLast[region] = max(w.dataLast[region], ordinal+1)
	return region, at, w.sp.err
}

// SpillFlags encodes remove and existed into Entry.Flags.
func SpillFlags(remove, existed bool) uint32 {
	var flags uint32
	if remove {
		flags |= FlagRemove
	}
	if existed {
		flags |= FlagExisted
	}
	return flags
}

// Put stores key's entry. A new key is appended in first-write order with
// existed and rev; an existing key keeps its existed flag and revision and
// takes the new image. It returns the previous entry when there was one.
func (w *Set) Put(key string, doc []byte, remove, existed bool, rev uint64) (Mutation, bool, error) {
	// Keys are bounded by the store far below 4 GiB; the u32 width is a
	// per-entry field, never a total.
	if uint64(len(key)) > math.MaxUint32 {
		return Mutation{}, false, fmt.Errorf("transaction spill: key of %d bytes", len(key))
	}
	h := w.Hash(key)
	i, pos, ok := w.Find(key, h)
	if ok {
		e := w.Entry(i)
		previous := w.MutationOf(e)
		e.Flags = SpillFlags(remove, e.Flags&FlagExisted != 0)
		if err := w.storeImage(i, &e, key, doc, remove); err != nil {
			return previous, true, err
		}
		return previous, true, w.WriteEntry(i, e)
	}
	switch {
	case w.table.Mem == nil && i != w.count:
		// The first key below the last one: from here on lookups hash.
		w.ascending = false
		if err := w.Rehash(MinSlots); err != nil {
			return Mutation{}, false, err
		}
		_, pos, _ = w.Find(key, h)
	case w.table.Mem != nil && (w.count+1)*2 > w.slots:
		if err := w.Rehash(w.slots * 2); err != nil {
			return Mutation{}, false, err
		}
		_, pos, _ = w.Find(key, h)
	}
	e := Entry{Hash: h, Rev: rev, KeyLen: uint32(len(key)), Flags: SpillFlags(remove, existed)}
	region, off, err := w.AppendData(w.count, key, doc, uint64(len(doc)))
	if err != nil {
		return Mutation{}, false, err
	}
	e.Region, e.Off, e.DocLen, e.DocCap = region, off, uint64(len(doc)), uint64(len(doc))
	if remove {
		e.DocLen = 0
	}
	e.Sum = w.ImageSum(key, doc[:e.DocLen], e.Flags)
	if err := w.WriteEntry(w.count, e); err != nil {
		return Mutation{}, false, err
	}
	if w.table.Mem != nil {
		w.writeSlot(pos, h, w.count+1)
	}
	w.count++
	return Mutation{}, false, nil
}

// storeImage writes doc for existing entry i, in place when it fits the
// entry's slot and appended otherwise, and reseals the entry's checksum over
// its flags, which the caller has already set.
func (w *Set) storeImage(i uint64, e *Entry, key string, doc []byte, remove bool) error {
	switch {
	case remove:
		e.DocLen = 0
		doc = nil
	case uint64(len(doc)) <= e.DocCap:
		if err := w.writeData(e.Region, e.Off+uint64(e.KeyLen), doc); err != nil {
			return err
		}
		e.DocLen = uint64(len(doc))
	default:
		region, off, err := w.AppendData(i, key, doc, uint64(len(doc)))
		if err != nil {
			return err
		}
		e.Region, e.Off, e.DocLen, e.DocCap = region, off, uint64(len(doc)), uint64(len(doc))
	}
	e.Sum = w.ImageSum(key, doc, e.Flags)
	return nil
}

// ImageSum is the CRC-32C of one entry's key, document, lengths and flags.
func (w *Set) ImageSum(key string, doc []byte, flags uint32) uint32 {
	tail := w.scratch[:16]
	binary.LittleEndian.PutUint32(tail[0:], uint32(len(key)))
	binary.LittleEndian.PutUint64(tail[4:], uint64(len(doc)))
	binary.LittleEndian.PutUint32(tail[12:], flags)
	sum := crc32.Update(0, StagedCRCTable, byteview.Bytes(key))
	sum = crc32.Update(sum, StagedCRCTable, doc)
	return crc32.Update(sum, StagedCRCTable, tail[:])
}

// Restore replaces key's entry with m wholesale (savepoint rollback).
func (w *Set) Restore(key string, m Mutation) error {
	i, _, ok := w.Find(key, w.Hash(key))
	if !ok {
		return nil
	}
	e := w.Entry(i)
	e.Flags, e.Rev = SpillFlags(m.Remove, m.Existed), m.ConflictRevision
	if err := w.storeImage(i, &e, key, m.Bytes, m.Remove); err != nil {
		return err
	}
	return w.WriteEntry(i, e)
}

// writeData overwrites bytes of a record already appended, in the append
// buffer when they are still there.
func (w *Set) writeData(r, off uint64, b []byte) error {
	if len(w.dbuf) != 0 && r == uint64(len(w.data)-1) && off >= w.dbufAt {
		copy(w.dbuf[off-w.dbufAt:], b)
		return w.sp.err
	}
	return w.sp.WriteAt(b, w.data[r].Off+off)
}

// Rehash moves the set into a fresh hash table of at least slots slots
// holding every entry, and releases the old one.
func (w *Set) Rehash(slots uint64) error {
	for (w.count+1)*2 > slots {
		if slots > math.MaxUint64/2/SlotBytes {
			return w.sp.Fail(errors.New("hash index size overflow"))
		}
		slots *= 2
	}
	old := w.table
	if err := w.AllocTable(slots); err != nil {
		return err
	}
	mask := w.slots - 1
	for i := uint64(0); i < w.count; i++ {
		h := w.Entry(i).Hash
		pos := w.home(h)
		for {
			w.sp.Touch(PageBytes)
			if _, ordinal := w.slotAt(pos); ordinal == 0 {
				break
			}
			pos = (pos + 1) & mask
		}
		w.writeSlot(pos, h, i+1)
	}
	if old.Mem != nil {
		w.sp.ReleaseTable(old.Off, old.Mem)
	}
	return nil
}

// Truncate drops every entry at or after ordinal n. Data bytes of dropped
// entries stay as dead space until the transaction ends.
func (w *Set) Truncate(n uint64) error {
	for w.count > n {
		i := w.count - 1
		if w.table.Mem != nil {
			if err := w.deleteSlot(w.Entry(i).Hash, i+1); err != nil {
				return err
			}
		}
		w.count--
	}
	if end := w.ebufFirst + uint64(len(w.ebuf))/EntryBytes; n < end {
		if n > w.ebufFirst {
			w.ebuf = w.ebuf[:(n-w.ebufFirst)*EntryBytes]
		} else {
			w.ebuf, w.ebufFirst = w.ebuf[:0], n
		}
	} else if len(w.ebuf) == 0 {
		w.ebufFirst = n
	}
	return nil
}

// deleteSlot removes the slot holding ordinal with backward-shift deletion,
// so no tombstones accumulate.
func (w *Set) deleteSlot(h, ordinal uint64) error {
	mask := w.slots - 1
	pos := w.home(h)
	for {
		w.sp.Touch(PageBytes)
		_, slotOrdinal := w.slotAt(pos)
		if slotOrdinal == ordinal {
			break
		}
		if slotOrdinal == 0 {
			return w.sp.Fail(errors.New("hash index lost an entry"))
		}
		pos = (pos + 1) & mask
	}
	hole := pos
	for next := (hole + 1) & mask; ; next = (next + 1) & mask {
		slotHash, slotOrdinal := w.slotAt(next)
		if slotOrdinal == 0 {
			break
		}
		home := w.home(slotHash)
		// Move next into hole unless its home lies cyclically in (hole, next].
		if (next-home)&mask >= (next-hole)&mask {
			w.writeSlot(hole, slotHash, slotOrdinal)
			hole = next
		}
	}
	w.writeSlot(hole, 0, 0)
	return nil
}
