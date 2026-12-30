package txspill

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/thesyncim/vibemem/memlife"
)

func TestSpillLifecycleAndRemoveStale(t *testing.T) {
	if !Supported {
		t.Skip("spill not supported on this platform")
	}
	dir := t.TempDir()
	catalog := filepath.Join(dir, "db.vdb")

	// Create stale files and an unrelated file that must survive.
	stale1 := catalog + Suffix + "123-1"
	stale2 := catalog + Suffix + "456-99"
	keep := catalog + Suffix + "notanumber"
	for _, p := range []string{stale1, stale2, keep} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveStale(catalog); err != nil {
		t.Fatalf("RemoveStale: %v", err)
	}
	for _, p := range []string{stale1, stale2} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("expected stale file %s removed, got err=%v", p, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("expected non-matching file %s preserved: %v", keep, err)
	}

	sp, err := Open(catalog)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	path := sp.Path()
	if sp.End() != Align {
		t.Fatalf("End=%d, want %d", sp.End(), Align)
	}
	if err := sp.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected spill file removed on Close, got err=%v", err)
	}

	// Keep(true) retains the file after Close.
	sp2, err := Open(catalog)
	if err != nil {
		t.Fatalf("Open2: %v", err)
	}
	p2 := sp2.Path()
	sp2.Keep(true)
	if err := sp2.Close(); err != nil {
		t.Fatalf("Close2: %v", err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("expected kept file to remain: %v", err)
	}
	_ = os.Remove(p2)
}

func TestSpillWriteHookPoisoning(t *testing.T) {
	if !Supported {
		t.Skip("spill not supported on this platform")
	}
	dir := t.TempDir()
	sp, err := Open(filepath.Join(dir, "db.vdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()

	origHook := WriteHook
	defer func() { WriteHook = origHook }()

	inject := errors.New("simulated ENOSPC")
	calls := 0
	WriteHook = func(file *os.File, b []byte, off int64) (int, error) {
		calls++
		if calls >= 2 {
			return 0, inject
		}
		return file.WriteAt(b, off)
	}

	if err := sp.WriteAt([]byte("ok"), Align); err != nil {
		t.Fatalf("first write failed: %v", err)
	}
	err = sp.WriteAt([]byte("boom"), Align+2)
	if !errors.Is(err, inject) {
		t.Fatalf("second write err=%v, want %v", err, inject)
	}
	if !errors.Is(sp.Err(), inject) {
		t.Fatalf("sp.Err()=%v, want %v", sp.Err(), inject)
	}
	// Later writes and region allocations stay poisoned.
	if err := sp.WriteAt([]byte("later"), Align+10); !errors.Is(err, inject) {
		t.Fatalf("poisoned write err=%v, want %v", err, inject)
	}
	if _, _, err := sp.Region(Align); !errors.Is(err, inject) {
		t.Fatalf("poisoned Region err=%v, want %v", err, inject)
	}
}

func TestSpillSetMatchesModel(t *testing.T) {
	if !Supported {
		t.Skip("spill not supported on this platform")
	}
	origTrim := TrimBytes
	TrimBytes = 4096 // force trimming during test
	defer func() { TrimBytes = origTrim }()

	dir := t.TempDir()
	sp, err := Open(filepath.Join(dir, "db.vdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()

	set, err := sp.NewSet()
	if err != nil {
		t.Fatal(err)
	}

	type modelEntry struct {
		bytes   []byte
		remove  bool
		existed bool
		rev     uint64
	}
	model := make(map[string]modelEntry)
	var order []string
	rng := rand.New(rand.NewSource(42))

	// First insert strictly ascending keys to exercise binary-search mode.
	for i := 0; i < 40; i++ {
		k := fmt.Sprintf("k%04d", i)
		doc := []byte(fmt.Sprintf(`{"n":%d}`, i))
		prev, existed, err := set.Put(k, doc, false, i%2 == 0, uint64(i))
		if err != nil {
			t.Fatalf("ascending Put %s: %v", k, err)
		}
		if existed || len(prev.Bytes) != 0 {
			t.Fatalf("expected new key %s", k)
		}
		model[k] = modelEntry{bytes: append([]byte(nil), doc...), existed: i%2 == 0, rev: uint64(i)}
		order = append(order, k)
	}
	if !set.Ascending() {
		t.Fatal("expected set to stay ascending after strictly increasing inserts")
	}
	for i := 0; i < 40; i += 3 {
		k := fmt.Sprintf("k%04d", i)
		m, ok := set.Get(k)
		if !ok || !bytes.Equal(m.Bytes, model[k].bytes) {
			t.Fatalf("ascending Get(%s) mismatch: ok=%v got=%q want=%q", k, ok, m.Bytes, model[k].bytes)
		}
	}

	// Out-of-order insert breaks ascending and switches to hash table.
	for step := 0; step < 300; step++ {
		idx := rng.Intn(120)
		k := fmt.Sprintf("k%04d", idx)
		docLen := rng.Intn(64)
		doc := bytes.Repeat([]byte{'a' + byte(rng.Intn(26))}, docLen)
		remove := rng.Intn(5) == 0
		existedFlag := rng.Intn(2) == 0
		rev := uint64(step + 100)

		old, inModel := model[k]
		if inModel {
			// Verify the live entry before Put overwrites an in-place slot.
			cur, curOK := set.Get(k)
			if !curOK || cur.Remove != old.remove || cur.Existed != old.existed || cur.ConflictRevision != old.rev {
				t.Fatalf("step %d pre-Put Get(%s) mismatch: ok=%v", step, k, curOK)
			}
			if !old.remove && !bytes.Equal(cur.Bytes, old.bytes) {
				t.Fatalf("step %d pre-Put bytes mismatch for %s", step, k)
			}
		}
		prev, had, err := set.Put(k, doc, remove, existedFlag, rev)
		if err != nil {
			t.Fatalf("step %d Put(%s): %v", step, k, err)
		}
		if had != inModel {
			t.Fatalf("step %d Put(%s) had=%v want=%v", step, k, had, inModel)
		}
		if inModel {
			if prev.Remove != old.remove || prev.Existed != old.existed || prev.ConflictRevision != old.rev {
				t.Fatalf("step %d prev meta mismatch for %s", step, k)
			}
			old.remove = remove
			if remove {
				old.bytes = nil
			} else {
				old.bytes = append([]byte(nil), doc...)
			}
			model[k] = old
		} else {
			me := modelEntry{remove: remove, existed: existedFlag, rev: rev}
			if !remove {
				me.bytes = append([]byte(nil), doc...)
			}
			model[k] = me
			order = append(order, k)
		}
	}
	if set.Ascending() {
		t.Fatal("expected set to transition out of ascending mode")
	}

	// Restore test on an existing key.
	restoreKey := order[0]
	saved, ok := set.Get(restoreKey)
	if !ok {
		t.Fatal("missing restore key")
	}
	savedCopy := Mutation{
		Bytes:            append([]byte(nil), saved.Bytes...),
		Remove:           saved.Remove,
		Existed:          saved.Existed,
		ConflictRevision: saved.ConflictRevision,
	}
	if _, _, err := set.Put(restoreKey, []byte("overwritten-temp-payload"), false, true, 9999); err != nil {
		t.Fatal(err)
	}
	if err := set.Restore(restoreKey, savedCopy); err != nil {
		t.Fatal(err)
	}

	// Verify StageEntry CRC checks and complete model equality.
	if err := set.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if int(set.Count()) != len(order) {
		t.Fatalf("Count=%d want=%d", set.Count(), len(order))
	}
	for i, k := range order {
		want := model[k]
		gotK, gotM := set.At(i)
		if gotK != k {
			t.Fatalf("At(%d) key=%q want=%q", i, gotK, k)
		}
		if gotM.Remove != want.remove || gotM.Existed != want.existed || gotM.ConflictRevision != want.rev {
			t.Fatalf("At(%d) meta mismatch", i)
		}
		if !want.remove && !bytes.Equal(gotM.Bytes, want.bytes) {
			t.Fatalf("At(%d) bytes mismatch", i)
		}
		sk, sdoc, srem, sex, err := set.StageEntry(uint64(i))
		if err != nil {
			t.Fatalf("StageEntry(%d): %v", i, err)
		}
		if string(sk) != k || srem != want.remove || sex != want.existed || (!want.remove && !bytes.Equal(sdoc, want.bytes)) {
			t.Fatalf("StageEntry(%d) data mismatch", i)
		}
	}

	// Truncate back to half and verify removed keys disappear and remaining stay intact.
	half := len(order) / 2
	if err := set.Truncate(uint64(half)); err != nil {
		t.Fatalf("Truncate: %v", err)
	}
	for i := half; i < len(order); i++ {
		if _, ok := set.Get(order[i]); ok {
			t.Fatalf("expected truncated key %s absent", order[i])
		}
	}
	for i := 0; i < half; i++ {
		m, ok := set.Get(order[i])
		if !ok || m.Remove != model[order[i]].remove {
			t.Fatalf("expected retained key %s present after truncate", order[i])
		}
	}

	// Verify StageEntry rejects bad region index.
	bad := set.Entry(0)
	bad.Region = uint64(len(set.DataRegions()) + 5)
	if err := set.WriteEntry(0, bad); err != nil {
		t.Fatal(err)
	}
	if _, _, _, _, err := set.StageEntry(0); !errors.Is(err, ErrStagedCommitCorrupt) {
		t.Fatalf("expected ErrStagedCommitCorrupt for bad region, got %v", err)
	}
}

func TestSpillAddressPoolDrain(t *testing.T) {
	if !Supported {
		t.Skip("spill not supported on this platform")
	}
	// Drain any previously pooled ranges to establish a clean baseline.
	if err := DrainSpillAddressPool(); err != nil {
		t.Fatalf("initial DrainSpillAddressPool: %v", err)
	}
	before := memlife.LiveBytes(memlife.TagSpill)

	dir := t.TempDir()
	sp, err := Open(filepath.Join(dir, "db.vdb"))
	if err != nil {
		t.Fatal(err)
	}
	off, mem, err := sp.Region(Align)
	if err != nil {
		t.Fatal(err)
	}
	if len(mem) != Align {
		t.Fatalf("len(mem)=%d want=%d", len(mem), Align)
	}
	sp.Unmap(off, mem)
	if err := sp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := DrainSpillAddressPool(); err != nil {
		t.Fatalf("DrainSpillAddressPool: %v", err)
	}
	after := memlife.LiveBytes(memlife.TagSpill)
	if after != before {
		t.Fatalf("memlife TagSpill live=%d want=%d", after, before)
	}
}

func TestWriteSetHeapAndSpill(t *testing.T) {
	var w WriteSet
	w.Reserve(4)
	w.InsertValue("b", Mutation{Bytes: []byte("vb"), Existed: false, ConflictRevision: 1})
	w.InsertBytes([]byte("a"), Mutation{Bytes: []byte("va"), Existed: true, ConflictRevision: 2})
	w.Insert("c", &Mutation{Bytes: []byte("vc"), Existed: true, Remove: true, ConflictRevision: 3})

	if w.Count() != 3 || w.Len() != 3 {
		t.Fatalf("Count=%d Len=%d want 3", w.Count(), w.Len())
	}
	if d := w.LenDelta(); d != 0 { // +1 (b) + 0 (a) - 1 (c)
		t.Fatalf("LenDelta=%d want 0", d)
	}
	perm := w.AppendSortedPerm(nil)
	if len(perm) != 3 || string(w.Key(int(perm[0]))) != "a" || string(w.Key(int(perm[1]))) != "b" || string(w.Key(int(perm[2]))) != "c" {
		t.Fatalf("unexpected sorted perm: %v", perm)
	}
	if pos, ok := w.Position("b"); !ok || pos != 0 {
		t.Fatalf("Position(b)=(%d,%v) want (0,true)", pos, ok)
	}
	if _, m, ok := w.GetAt("a"); !ok || !bytes.Equal(m.Bytes, []byte("va")) {
		t.Fatalf("GetAt(a) mismatch")
	}
	if !w.Has("c") || !w.HasBytes([]byte("b")) || w.Has("missing") {
		t.Fatal("Has/HasBytes mismatch")
	}
	if m, ok := w.Entry("b"); !ok || !bytes.Equal(m.Document(), []byte("vb")) {
		t.Fatal("Entry(b) mismatch")
	}

	clone := w.CloneHeap()
	mb, _ := w.Entry("b")
	mb.Bytes[0] = 'X'
	cm, _ := clone.Get("b")
	if string(cm.Bytes) != "vb" {
		t.Fatalf("clone aliased source bytes: %q", cm.Bytes)
	}

	if err := w.Truncate(1); err != nil {
		t.Fatal(err)
	}
	if w.Count() != 1 || w.Has("a") || w.Has("c") {
		t.Fatalf("Truncate(1) failed: count=%d", w.Count())
	}
	w.Reset(true)
	if w.Count() != 0 {
		t.Fatal("Reset failed")
	}

	// AppendBulk test.
	keyArena := []byte("k1k2k3")
	keyOffs := []uint32{0, 2, 4, 6}
	docArena := []byte("d1d22d333")
	docOffs := []uint32{0, 2, 5, 9}
	w.AppendBulk(keyArena, keyOffs, docArena, docOffs, 3, 7)
	if w.Count() != 3 {
		t.Fatalf("AppendBulk count=%d want 3", w.Count())
	}
	k, m := w.At(2)
	if k != "k3" || string(m.Bytes) != "d333" || m.ConflictRevision != 7 {
		t.Fatalf("AppendBulk At(2) got (%q, %q, %d)", k, m.Bytes, m.ConflictRevision)
	}
	if !raceEnabled {
		allocs := testing.AllocsPerRun(100, func() {
			if !w.HasBytes([]byte("k2")) {
				t.Fatal("missing k2")
			}
		})
		if allocs != 0 {
			t.Fatalf("HasBytes allocs=%v, want 0", allocs)
		}
	}
	w.Reset(false)
}

func TestOrderSetMultiRunAndStageSource(t *testing.T) {
	if !Supported {
		t.Skip("spill not supported on this platform")
	}
	origRun := StageSortRunRecords
	StageSortRunRecords = 7 // force multi-run merge
	defer func() { StageSortRunRecords = origRun }()

	dir := t.TempDir()
	sp, err := Open(filepath.Join(dir, "db.vdb"))
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()

	set, err := sp.NewSet()
	if err != nil {
		t.Fatal(err)
	}

	// Include keys longer than 16 bytes that tie on the first 16 bytes.
	prefix := "same-16-byte-pre"
	keys := []string{
		prefix + "z",
		"alpha",
		prefix + "a",
		"zeta",
		prefix + "m",
		"beta",
		"gamma",
		"delta",
		"epsilon",
		"skip-me",
		"omega",
		"iota",
		"kappa",
		"lambda",
		"mu",
		"nu",
	}
	for i, k := range keys {
		remove := k == "skip-me"
		existed := !remove
		if _, _, err := set.Put(k, []byte("doc-"+k), remove, existed, uint64(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := set.Flush(); err != nil {
		t.Fatal(err)
	}

	res, err := OrderSet(sp, set, true)
	if err != nil {
		t.Fatalf("OrderSet: %v", err)
	}
	if !res.Ordered {
		t.Fatal("expected Ordered=true for unsorted keys")
	}
	want := slices.Clone(keys)
	slices.Sort(want)
	want = slices.DeleteFunc(want, func(s string) bool { return s == "skip-me" })

	src := &StageSource{Set: set, Order: res.Order, Ordered: res.Ordered, Limit: 1 << 20}
	var got []string
	markedOnce := false
	for {
		k, _, _, ok, err := src.Next()
		if err != nil {
			t.Fatalf("StageSource.Next: %v", err)
		}
		if !ok {
			break
		}
		if len(got) == 3 && !markedOnce {
			markedOnce = true
			src.Mark()
			if err := src.Rewind(); err != nil {
				t.Fatal(err)
			}
			continue
		}
		got = append(got, string(k))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("StageSource keys=%v want=%v", got, want)
	}
	if OrderAt(res.Order, false, 5) != 5 {
		t.Fatal("OrderAt unordered mismatch")
	}
}

func TestIngestSorterInMemoryAndMerge(t *testing.T) {
	var s IngestSorter
	defer s.Close()

	// Empty sorter.
	s.Reset(0)
	if !s.Empty() {
		t.Fatal("expected empty")
	}
	if err := s.Finish(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := s.Next(); err != nil || ok {
		t.Fatalf("empty Next=(%v,%v)", ok, err)
	}

	// Lower run limit to force multiple spilled runs.
	orig := IngestSortRunLimit
	IngestSortRunLimit = 128
	defer func() { IngestSortRunLimit = orig }()

	s.Reset(0)
	inputs := []struct{ k, v string }{
		{"", "empty"},
		{"a", "1"},
		{"ab", "2"},
		{"12345678", "exact8"},
		{"12345678b", "long-b"},
		{"12345678a", "long-a"},
		{"dup", "v1"},
		{"dup", "v2"},
		{"z", "last"},
	}
	for i := 0; i < 60; i++ {
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], uint32(60-i))
		inputs = append(inputs, struct{ k, v string }{"k-" + string(buf[:]), fmt.Sprintf("p%d", i)})
	}
	for _, in := range inputs {
		if err := s.Add([]byte(in.k), []byte(in.v)); err != nil {
			t.Fatal(err)
		}
	}
	if s.Empty() {
		t.Fatal("expected non-empty")
	}
	if err := s.Finish(); err != nil {
		t.Fatal(err)
	}
	var gotKeys []string
	for {
		k, _, ok, err := s.Next()
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if !ok {
			break
		}
		gotKeys = append(gotKeys, string(k))
	}
	if len(gotKeys) != len(inputs) {
		t.Fatalf("got %d records want %d", len(gotKeys), len(inputs))
	}
	if !slices.IsSorted(gotKeys) {
		t.Fatalf("keys not sorted: %v", gotKeys[:min(10, len(gotKeys))])
	}

	// Spill limit error wraps ErrTransactionTooLarge.
	s.Reset(64)
	var limitErr error
	for i := 0; i < 50 && limitErr == nil; i++ {
		limitErr = s.Add([]byte(fmt.Sprintf("key-%04d", i)), bytes.Repeat([]byte("x"), 32))
	}
	if !errors.Is(limitErr, ErrTransactionTooLarge) {
		t.Fatalf("expected ErrTransactionTooLarge, got %v", limitErr)
	}
}

func TestIngestSpoolFIFOAndLimit(t *testing.T) {
	orig := IngestSpoolLimit
	IngestSpoolLimit = 64
	defer func() { IngestSpoolLimit = orig }()

	var sp IngestSpool
	defer sp.Close()

	sp.Reset(0)
	if _, _, err := sp.Next(); err == nil {
		t.Fatal("expected error reading before Rewind")
	}
	want := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		p1 := fmt.Sprintf("rec-%02d-", i)
		p2 := string(bytes.Repeat([]byte{'A' + byte(i%26)}, i%17))
		want = append(want, p1+p2)
		if err := sp.Add([]byte(p1), []byte(p2)); err != nil {
			t.Fatalf("Add(%d): %v", i, err)
		}
	}
	if sp.Len() != int64(len(want)) {
		t.Fatalf("Len=%d want=%d", sp.Len(), len(want))
	}
	if err := sp.Rewind(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for {
		rec, ok, err := sp.Next()
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if !ok {
			break
		}
		got = append(got, string(rec))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("spool mismatch: got %d want %d", len(got), len(want))
	}

	// Spill limit enforcement.
	sp.Reset(32)
	var limitErr error
	for i := 0; i < 20 && limitErr == nil; i++ {
		limitErr = sp.Add(bytes.Repeat([]byte("z"), 20))
	}
	if !errors.Is(limitErr, ErrTransactionTooLarge) {
		t.Fatalf("expected ErrTransactionTooLarge, got %v", limitErr)
	}
}
