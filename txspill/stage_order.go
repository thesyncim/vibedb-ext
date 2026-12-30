package txspill

import (
	"container/heap"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
)

// Sorted apply order of a spilled table.
//
// When every new key was written in ascending order, first-write order is
// already key order and nothing is sorted. Otherwise entries are sorted
// externally: runs of up to StageSortRunRecords (16-byte key prefix, entry
// ordinal, data region) are sorted in one reused buffer and written to the
// spill file, then merged in one k-way pass into an array of u64 ordinals,
// the order region. The runs are released after the merge.

const (
	// StageSortRecordBytes is one run record:
	//	key prefix u64 | key prefix u64 | entry ordinal u64 | data region u64
	StageSortRecordBytes = 32
	// StageSortRun is the record count of one in-memory run (32 MiB).
	StageSortRun = 1 << 20
	// StageOrderChunk is the ordinal count buffered per order write.
	StageOrderChunk = 1 << 17
)

// StageSortedIngest selects sorted ingest for eligible tables; benchmarks turn
// it off to measure the chunk path.
var StageSortedIngest = true

// StageSortRunRecords is StageSortRun; tests lower it to force merges.
var StageSortRunRecords = StageSortRun

// SortRecord caches a 16-byte big-endian key prefix beside its entry ordinal
// and data region.
type SortRecord struct {
	P0, P1, Ord, Region uint64
}

// KeyPrefix packs the first 16 bytes of key big-endian, zero padded, so
// comparing prefixes orders keys except when they tie.
func KeyPrefix(key string) (uint64, uint64) {
	var b [16]byte
	copy(b[:], key)
	return binary.BigEndian.Uint64(b[:8]), binary.BigEndian.Uint64(b[8:])
}

type sortScratch struct {
	set  *Set
	recs []SortRecord
	buf  []byte
}

func (s *sortScratch) compare(a, b *SortRecord) int {
	switch {
	case a.P0 != b.P0:
		if a.P0 < b.P0 {
			return -1
		}
		return 1
	case a.P1 != b.P1:
		if a.P1 < b.P1 {
			return -1
		}
		return 1
	}
	return strings.Compare(s.set.KeyOf(s.set.Entry(a.Ord)), s.set.KeyOf(s.set.Entry(b.Ord)))
}

// OrderResult describes the sorted apply order produced by OrderSet.
type OrderResult struct {
	Order   Region
	Ordered bool
	Punch   bool
}

// OrderSet builds the sorted ordinal region for set inside sp and updates
// set's per-data-region watermarks. If set is already ascending or has fewer
// than two entries, Ordered is false and no region is allocated.
func OrderSet(sp *Spill, set *Set, punch bool) (OrderResult, error) {
	res := OrderResult{Punch: punch}
	if set.ascending || set.count < 2 {
		return res, nil
	}
	orderBytes := AlignSize(set.count * 8)
	orderOff, orderMem, err := sp.Region(orderBytes)
	if err != nil {
		return res, err
	}
	res.Order = Region{Off: orderOff, Mem: orderMem}
	res.Ordered = true
	sc := &sortScratch{set: set}
	runLen := uint64(StageSortRunRecords)
	sc.recs = make([]SortRecord, 0, min(set.count, runLen))
	last := make([]uint64, len(set.data))
	var runs []Region
	var runCounts []uint64
	for first := uint64(0); first < set.count; first += runLen {
		end := min(first+runLen, set.count)
		sc.recs = sc.recs[:0]
		for i := first; i < end; i++ {
			e := set.Entry(i)
			p0, p1 := KeyPrefix(set.KeyOf(e))
			sc.recs = append(sc.recs, SortRecord{p0, p1, i, e.Region})
		}
		slices.SortFunc(sc.recs, func(a, b SortRecord) int { return sc.compare(&a, &b) })
		if first == 0 && end == set.count {
			// One run: write the order directly without allocating the 4 MiB run buffer.
			w := orderWriter{sp: sp, order: res.Order, last: last, maxRows: set.count}
			for i := range sc.recs {
				if err := w.add(&sc.recs[i]); err != nil {
					return res, err
				}
			}
			if err := w.flush(); err != nil {
				return res, err
			}
			set.dataLast = last
			return res, nil
		}
		if sc.buf == nil {
			sc.buf = make([]byte, 0, min(int(runLen), StageOrderChunk)*StageSortRecordBytes)
		}
		size := AlignSize(uint64(len(sc.recs)) * StageSortRecordBytes)
		off, mem, err := sp.Region(size)
		if err != nil {
			return res, err
		}
		at := off
		sc.buf = sc.buf[:0]
		for i := range sc.recs {
			r := &sc.recs[i]
			sc.buf = binary.LittleEndian.AppendUint64(sc.buf, r.P0)
			sc.buf = binary.LittleEndian.AppendUint64(sc.buf, r.P1)
			sc.buf = binary.LittleEndian.AppendUint64(sc.buf, r.Ord)
			sc.buf = binary.LittleEndian.AppendUint64(sc.buf, r.Region)
			if len(sc.buf) == cap(sc.buf) || i == len(sc.recs)-1 {
				if err := sp.WriteAt(sc.buf, at); err != nil {
					return res, err
				}
				at += uint64(len(sc.buf))
				sc.buf = sc.buf[:0]
			}
		}
		runs = append(runs, Region{Off: off, Mem: mem})
		runCounts = append(runCounts, uint64(len(sc.recs)))
	}
	sc.recs = nil
	m := &runMerge{sc: sc}
	for i := range runs {
		c := runCursor{mem: runs[i].Mem, n: runCounts[i]}
		c.load()
		m.cursors = append(m.cursors, c)
	}
	heap.Init(m)
	w := orderWriter{sp: sp, order: res.Order, last: last, maxRows: set.count}
	for m.Len() != 0 {
		c := &m.cursors[0]
		rec := c.cur
		if err := w.add(&rec); err != nil {
			return res, err
		}
		sp.Touch(StageSortRecordBytes)
		c.at++
		if c.at == c.n {
			heap.Pop(m)
		} else {
			c.load()
			heap.Fix(m, 0)
		}
	}
	if err := w.flush(); err != nil {
		return res, err
	}
	for _, run := range runs {
		if res.Punch {
			if err := PunchSpill(sp.File(), run.Off, uint64(len(run.Mem))); err != nil {
				res.Punch = false
			}
		}
		sp.Unmap(run.Off, run.Mem)
	}
	set.dataLast = last
	return res, nil
}

// orderWriter appends sorted ordinals to the order region and tracks, per
// data region, one past the last sorted position whose row lives there.
type orderWriter struct {
	sp      *Spill
	order   Region
	last    []uint64
	buf     []byte
	pos     uint64
	maxRows uint64
}

func (w *orderWriter) add(r *SortRecord) error {
	if w.buf == nil {
		chunk := uint64(StageOrderChunk)
		if w.maxRows > 0 && w.maxRows < chunk {
			chunk = w.maxRows
		}
		w.buf = make([]byte, 0, chunk*8)
	}
	w.buf = binary.LittleEndian.AppendUint64(w.buf, r.Ord)
	w.pos++
	if r.Region >= uint64(len(w.last)) {
		return fmt.Errorf("%w: entry %d names data region %d", ErrStagedCommitCorrupt, r.Ord, r.Region)
	}
	w.last[r.Region] = w.pos
	if len(w.buf) == cap(w.buf) {
		return w.flush()
	}
	return nil
}

func (w *orderWriter) flush() error {
	if len(w.buf) == 0 {
		return nil
	}
	off := w.order.Off + (w.pos-uint64(len(w.buf)/8))*8
	if err := w.sp.WriteAt(w.buf, off); err != nil {
		return err
	}
	w.buf = w.buf[:0]
	return nil
}

type runCursor struct {
	mem   []byte
	n, at uint64
	cur   SortRecord
}

func (c *runCursor) load() {
	b := c.mem[c.at*StageSortRecordBytes:]
	c.cur = SortRecord{
		P0:     binary.LittleEndian.Uint64(b[0:]),
		P1:     binary.LittleEndian.Uint64(b[8:]),
		Ord:    binary.LittleEndian.Uint64(b[16:]),
		Region: binary.LittleEndian.Uint64(b[24:]),
	}
}

type runMerge struct {
	sc      *sortScratch
	cursors []runCursor
}

func (m *runMerge) Len() int { return len(m.cursors) }
func (m *runMerge) Less(i, j int) bool {
	return m.sc.compare(&m.cursors[i].cur, &m.cursors[j].cur) < 0
}
func (m *runMerge) Swap(i, j int) { m.cursors[i], m.cursors[j] = m.cursors[j], m.cursors[i] }
func (m *runMerge) Push(x any)    { m.cursors = append(m.cursors, x.(runCursor)) }
func (m *runMerge) Pop() any {
	c := m.cursors[len(m.cursors)-1]
	m.cursors = m.cursors[:len(m.cursors)-1]
	return c
}

// OrderAt returns the entry ordinal at sorted position p.
func OrderAt(order Region, ordered bool, p uint64) uint64 {
	if !ordered {
		return p
	}
	return binary.LittleEndian.Uint64(order.Mem[p*8:])
}

// StageSource feeds one spilled table's committed rows in sorted order,
// stopping after Limit bytes so callers can fence progress.
type StageSource struct {
	Set     *Set
	Order   Region
	Ordered bool
	Limit   uint64

	pos, mark  uint64
	bytes      uint64
	markBytes  uint64
	saved      uint64
	savedBytes uint64
}

// Pos returns the next sorted position to yield.
func (src *StageSource) Pos() uint64 { return src.pos }

// SetPos jumps to sorted position p.
func (src *StageSource) SetPos(p uint64) { src.pos = p }

// ResetBytes clears the per-chunk byte counter before resuming reads.
func (src *StageSource) ResetBytes() { src.bytes = 0 }

// Next returns the next committed row in sorted order.
func (src *StageSource) Next() (key, value []byte, remove, ok bool, err error) {
	set := src.Set
	for src.pos < set.count {
		if src.bytes >= src.Limit {
			src.mark, src.markBytes = src.pos, src.bytes
			return nil, nil, false, false, nil
		}
		at := src.pos
		key, doc, remove, existed, err := set.StageEntry(OrderAt(src.Order, src.Ordered, at))
		if err != nil {
			return nil, nil, false, false, err
		}
		src.mark, src.markBytes = at, src.bytes
		src.pos++
		src.bytes += uint64(len(key) + len(doc))
		if remove && !existed {
			continue
		}
		return key, doc, remove, true, nil
	}
	src.mark, src.markBytes = src.pos, src.bytes
	return nil, nil, false, false, nil
}

// Mark saves the position of the row the last Next returned.
func (src *StageSource) Mark() { src.saved, src.savedBytes = src.mark, src.markBytes }

// Rewind makes the next Next return the row that Next returned before Mark.
func (src *StageSource) Rewind() error {
	src.pos, src.bytes = src.saved, src.savedBytes
	return nil
}
