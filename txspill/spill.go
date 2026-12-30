package txspill

import (
	"errors"
	"fmt"
	"io"
	"math/bits"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/thesyncim/vibekit/flatmap"
)

// Spilled transaction write sets.
//
// A table's write set starts on the heap (WriteSet's map and order slice).
// Once its estimated heap footprint passes Threshold it moves, whole,
// into a scratch file beside the catalog and stays there until the
// transaction ends. Nothing per row remains on the Go heap:
//
//	data log    key and document bytes, appended; a rewrite that fits the
//	            previous slot overwrites it in place (the heap set's
//	            append(buf[:0], ...) aliasing, unchanged)
//	entry array one fixed-width entry per distinct key, in first-write order
//	hash index  open addressing with linear probing; a slot holds the key's
//	            hash and entry ordinal; doubled when half full
//
// Every byte is written with pwrite and read through a read-only shared
// mapping, so a full disk is a clean write error and never a fault, and a
// returned key or document stays valid until the transaction ends. Mapped
// pages are trimmed back out of the resident set as reads accumulate, so a
// write set of any size runs in bounded memory; the kernel page cache, not the
// process, holds the working set.
//
// Any spill I/O failure poisons the spill: the failing operation and every
// later one report it. The file is created with O_EXCL under a name unique to
// the process, removed when closed unless Keep was called, and any left by a
// crash are removed by RemoveStale after the database file lock is held.

const (
	// Suffix is appended to a catalog path to form a spill filename.
	Suffix = ".txspill-"

	// EntryBytes is the fixed encoded size of one spill entry:
	//	hash u64 | data region u64 | data offset u64 | doc len u64 |
	//	doc capacity u64 | conflict revision u64 | key len u32 | flags u32 |
	//	image crc32c u32 | reserved u32
	// The image checksum covers the key, the document and the entry's
	// lengths and flags, so a committed stage detects a damaged record or a
	// damaged entry without a pass over the file.
	EntryBytes = 64
	// EntryBase is the entry count of entry region 0; region k holds
	// EntryBase<<k entries.
	EntryBase = 16384
	// SlotBytes is the size of one hash-table slot (hash u64 | ordinal u64).
	SlotBytes = 16
	// MinSlots is the initial hash table size.
	MinSlots = 1 << 16
	// DataMin and DataMax bound one data region; a record larger than
	// DataMax gets a region of its own size.
	DataMin = 1 << 20
	DataMax = 1 << 30
	// Align aligns every region's file offset and length to the largest page
	// size of a supported platform.
	Align = 64 << 10

	// FlagRemove marks a tombstone entry.
	FlagRemove = 1
	// FlagExisted records whether the key existed before the transaction.
	FlagExisted = 2

	// HeapBytesPerKey estimates the heap cost of one key in the heap set
	// beyond its key and document bytes: the pending map entry, the mutation
	// struct, and the order slot.
	HeapBytesPerKey = 128

	maxInt   = int(^uint(0) >> 1)
	maxInt64 = 1<<63 - 1
)

// TrimBytes bounds the mapped bytes a write set may fault in between trims of
// the resident set. Random accesses are charged a whole page each. Tests may
// lower it.
var TrimBytes uint64 = 64 << 20

// Threshold is the estimated heap bytes at which a table's write set moves to
// disk. Tests may lower it.
var Threshold = 64 << 20

// PageBytes is the resident cost charged for one random access.
var PageBytes = uint64(os.Getpagesize())

// WriteHook, when non-nil, replaces every spill pwrite.
var WriteHook func(file *os.File, b []byte, off int64) (int, error)

var spillSequence atomic.Uint64

type freeBucket struct {
	size uint64
	offs []uint64
}

// Spill is one transaction's scratch file. Its tables' spilled write sets
// allocate regions from it.
type Spill struct {
	path    string
	file    *os.File
	end     uint64
	free    []freeBucket
	regions []Mapping
	touched uint64
	// dirty holds freed ranges that could not be punched: they hold stale
	// bytes and are cleared before reuse as a hash table.
	dirty flatmap.Set[uint64]
	err   error
	// keep is set once the file is a committed stage: closing it then
	// leaves the file for apply or recovery to remove.
	keep bool
	// sets tracks write sets allocated on this spill so close returns any
	// unflushed append buffers to the shared pools.
	sets []*Set
}

// SpillPath returns a unique spill file path beside catalog.
func SpillPath(catalog string) string {
	return catalog + Suffix + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatUint(spillSequence.Add(1), 10)
}

// Open creates a new exclusive spill file beside catalog. The first Align
// bytes are reserved for a caller-owned header page.
func Open(catalog string) (*Spill, error) {
	path := SpillPath(catalog)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("vibedb: create transaction spill file: %w", err)
	}
	return &Spill{path: path, file: file, end: Align}, nil
}

// OpenExisting wraps an already-open spill file positioned for reading/writing.
// The caller retains ownership of path unless Keep is left false and Close is called.
func OpenExisting(path string, file *os.File, end uint64) *Spill {
	return &Spill{path: path, file: file, end: end}
}

// Path returns the spill file's path.
func (s *Spill) Path() string { return s.path }

// File returns the underlying *os.File.
func (s *Spill) File() *os.File { return s.file }

// End returns the current logical file length.
func (s *Spill) End() uint64 { return s.end }

// SetEnd updates the tracked logical file length (used during stage recovery).
func (s *Spill) SetEnd(end uint64) { s.end = end }

// Keep prevents Close from removing the backing file.
func (s *Spill) Keep(keep bool) { s.keep = keep }

// Err returns the poisoning error, if any.
func (s *Spill) Err() error { return s.err }

// RemoveStale deletes spill files a crashed process left beside catalog.
// The caller holds the database file lock, so no live transaction can own one.
func RemoveStale(catalog string) error {
	dir, base := filepath.Split(catalog)
	if dir == "" {
		dir = "."
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	prefix := base + Suffix
	var errs error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		if _, err := strconv.ParseUint(strings.ReplaceAll(entry.Name()[len(prefix):], "-", ""), 10, 64); err != nil {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !os.IsNotExist(err) {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// Close retires every mapping, returns staging buffers to the shared pools,
// closes the file, and removes it unless Keep(true) was called.
func (s *Spill) Close() error {
	if s == nil || s.file == nil {
		return nil
	}
	for _, set := range s.sets {
		set.ReleaseBuffers()
	}
	s.sets = nil
	for _, region := range s.regions {
		retireSpillRegion(region.Mem)
	}
	s.regions = nil
	err := s.file.Close()
	if !s.keep {
		if removeErr := os.Remove(s.path); removeErr != nil && !os.IsNotExist(removeErr) {
			err = errors.Join(err, removeErr)
		}
	}
	s.file = nil
	return err
}

// Fail records err as the first poisoning error on s and returns it.
func (s *Spill) Fail(err error) error {
	if s.err == nil {
		s.err = fmt.Errorf("vibedb: transaction spill: %w", err)
	}
	return s.err
}

// WriteAt writes all of b at off using WriteHook if set, or file.WriteAt.
func (s *Spill) WriteAt(b []byte, off uint64) error {
	if s.err != nil {
		return s.err
	}
	for len(b) > 0 {
		var n int
		var err error
		if WriteHook != nil {
			n, err = WriteHook(s.file, b, int64(off))
		} else {
			n, err = s.file.WriteAt(b, int64(off))
		}
		if err != nil {
			return s.Fail(err)
		}
		if n <= 0 {
			return s.Fail(io.ErrShortWrite)
		}
		b, off = b[n:], off+uint64(n)
	}
	return nil
}

// Region allocates and maps size bytes (a multiple of Align) read-only,
// reusing a freed range of the same size when one exists.
func (s *Spill) Region(size uint64) (uint64, []byte, error) {
	return s.mapRange(size, false)
}

// TableRegion allocates size bytes of zeros mapped writable, for a hash table.
// Its blocks are allocated up front, so writing through the mapping can never
// meet a full disk.
func (s *Spill) TableRegion(size uint64) (uint64, []byte, error) {
	return s.mapRange(size, true)
}

func (s *Spill) mapRange(size uint64, writable bool) (uint64, []byte, error) {
	if s.err != nil {
		return 0, nil, s.err
	}
	if size == 0 || size%Align != 0 || size > uint64(maxInt) {
		return 0, nil, s.Fail(fmt.Errorf("region of %d bytes", size))
	}
	var off uint64
	reused := false
	for i := range s.free {
		if s.free[i].size == size && len(s.free[i].offs) > 0 {
			// A freed range was punched when it was released (ReleaseTable),
			// so it reads as zeros unless the file system cannot punch.
			last := len(s.free[i].offs) - 1
			off = s.free[i].offs[last]
			s.free[i].offs = s.free[i].offs[:last]
			reused = true
			break
		}
	}
	if !reused {
		off = s.end
		end, carry := bits.Add64(off, size, 0)
		if carry != 0 || end > uint64(maxInt64) {
			return 0, nil, s.Fail(errors.New("file offset overflow"))
		}
		if err := s.file.Truncate(int64(end)); err != nil {
			return 0, nil, s.Fail(err)
		}
		s.end = end
	}
	if writable {
		if err := s.allocate(off, size); err != nil {
			s.Release(off, size)
			return 0, nil, err
		}
	}
	mem, err := mapSpillRegion(s.file, off, int(size), writable)
	if err != nil {
		s.Release(off, size)
		return 0, nil, s.Fail(err)
	}
	if writable && s.dirty.Has(off) {
		clear(mem)
	}
	s.dirty.Delete(off)
	s.regions = append(s.regions, Mapping{Off: off, Mem: mem, Writable: writable})
	return off, mem, nil
}

// allocate gives [off, off+size) real blocks holding zeros. Where the file
// system cannot allocate a range directly, zeros are written in large
// chunks; either way a later write through a mapping overwrites allocated
// blocks.
func (s *Spill) allocate(off, size uint64) error {
	if allocateSpill(s.file, off, size) == nil {
		return nil
	}
	for pos := uint64(0); pos < size; pos += uint64(len(spillZeros)) {
		if err := s.WriteAt(spillZeros[:min(uint64(len(spillZeros)), size-pos)], off+pos); err != nil {
			return err
		}
	}
	return nil
}

// MapExisting maps an existing range of a stage file read back for recovery.
func (s *Spill) MapExisting(off, size uint64) ([]byte, error) {
	mem, err := mapSpillRegion(s.file, off, int(size), false)
	if err != nil {
		return nil, s.Fail(err)
	}
	s.regions = append(s.regions, Mapping{Off: off, Mem: mem})
	return mem, nil
}

// Unmap retires one region's mapping and returns its file range for reuse.
// Only regions the write set never exposes to callers (hash tables, sort
// runs) are released before the transaction ends.
func (s *Spill) Unmap(off uint64, mem []byte) {
	for i, region := range s.regions {
		if len(region.Mem) != 0 && len(mem) != 0 && &region.Mem[0] == &mem[0] {
			s.regions[i] = s.regions[len(s.regions)-1]
			s.regions = s.regions[:len(s.regions)-1]
			break
		}
	}
	retireSpillRegion(mem)
	s.Release(off, uint64(len(mem)))
}

// ReleaseTable retires a hash table. Its dirty pages are scratch: they are
// discarded rather than written back, and its blocks are deallocated so the
// range reads as zeros when it is reused. It reports whether the file system
// deallocated the range.
func (s *Spill) ReleaseTable(off uint64, mem []byte) bool {
	discardSpillPages(mem)
	if PunchSpill(s.file, off, uint64(len(mem))) != nil {
		// Without hole punching the next user clears the range itself.
		s.unmapDirty(off, mem)
		return false
	}
	s.Unmap(off, mem)
	return true
}

func (s *Spill) unmapDirty(off uint64, mem []byte) {
	s.Unmap(off, mem)
	s.dirty.Add(off)
}

// Release returns [off, off+size) to the free list for reuse.
func (s *Spill) Release(off, size uint64) {
	for i := range s.free {
		if s.free[i].size == size {
			s.free[i].offs = append(s.free[i].offs, off)
			return
		}
	}
	s.free = append(s.free, freeBucket{size: size, offs: []uint64{off}})
}

// Touch accounts mapped bytes read and trims the resident set once enough
// have accumulated. Trimming never invalidates a mapping or a view, and
// never evicts the pages from the page cache.
func (s *Spill) Touch(n uint64) {
	s.touched += n
	if s.touched < TrimBytes || s.err != nil {
		return
	}
	s.touched = 0
	for _, region := range s.regions {
		if err := trimSpillRegion(s.file, region); err != nil {
			// The region may be unmapped: no later write or commit
			// may trust the spill.
			s.Fail(fmt.Errorf("trim spill region: %w", err))
			return
		}
	}
}

// AlignSize rounds n up to the next multiple of Align.
func AlignSize(n uint64) uint64 {
	return (n + Align - 1) &^ (Align - 1)
}
