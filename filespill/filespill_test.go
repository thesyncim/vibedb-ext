package filespill

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

var testMagic = [4]byte{'T', 'S', 'P', 1}

func TestWriteStreamOpenAndDecode(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(Options{Dir: dir, Limit: 1 << 20})
	run, err := m.WriteStream("run-*", 4096, testMagic, 100, func(dst []byte, i int) []byte {
		dst = binary.AppendUvarint(dst, uint64(i))
		dst = binary.AppendVarint(dst, int64(-i))
		dst = AppendString(dst, fmt.Sprintf("val-%03d", i))
		dst = AppendBytes(dst, []byte{byte(i), byte(i ^ 0x55)})
		return dst
	})
	if err != nil {
		t.Fatalf("WriteStream: %v", err)
	}
	if m.Runs() != 1 || m.LiveBytes() != run.Size || m.SpilledBytes() != run.Size {
		t.Fatalf("stats mismatch: runs=%d live=%d spilled=%d size=%d", m.Runs(), m.LiveBytes(), m.SpilledBytes(), run.Size)
	}

	f, fr, err := OpenRunFile(run.Path, testMagic, 4096)
	if err != nil {
		t.Fatalf("OpenRunFile: %v", err)
	}
	defer f.Close()

	for i := range 100 {
		frame, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("ReadFrame(%d): %v", i, err)
		}
		dec := NewDecoder(frame)
		u, err := dec.ReadUvarint()
		if err != nil || u != uint64(i) {
			t.Fatalf("uvarint[%d] = (%d, %v)", i, u, err)
		}
		v, err := dec.ReadVarint()
		if err != nil || v != int64(-i) {
			t.Fatalf("varint[%d] = (%d, %v)", i, v, err)
		}
		s, err := dec.ReadString()
		if err != nil || s != fmt.Sprintf("val-%03d", i) {
			t.Fatalf("string[%d] = (%q, %v)", i, s, err)
		}
		b, err := dec.ReadBytes()
		if err != nil || !bytes.Equal(b, []byte{byte(i), byte(i ^ 0x55)}) {
			t.Fatalf("bytes[%d] = (%x, %v)", i, b, err)
		}
		if dec.Remaining() != 0 {
			t.Fatalf("remaining[%d] = %d", i, dec.Remaining())
		}
	}
	if _, err := fr.ReadFrame(); !errors.Is(err, io.EOF) {
		t.Fatalf("EOF err = %v", err)
	}

	files, err := m.Cleanup()
	if err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if files.Len() != 0 || m.LiveBytes() != 0 {
		t.Fatalf("post-Cleanup len=%d live=%d", files.Len(), m.LiveBytes())
	}
	if _, err := os.Stat(run.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("run file still exists: %v", err)
	}
}

func TestQuotaBackpressureAndHostileUnlink(t *testing.T) {
	dir := t.TempDir()
	// Strict quota rejects WriteStream before exceeding limit.
	m := NewManager(Options{Dir: dir, Limit: 16})
	_, err := m.WriteStream("quota-*", 1024, testMagic, 10, func(dst []byte, i int) []byte {
		return AppendString(dst, "0123456789abcdef")
	})
	var budgetErr *BudgetError
	if !errors.As(err, &budgetErr) {
		t.Fatalf("err = %v, want *BudgetError", err)
	}
	files, cleanupErr := m.Cleanup()
	if cleanupErr != nil {
		t.Fatalf("Cleanup: %v", cleanupErr)
	}

	// Leftover files carried into NewManager are stat'd and charged.
	leftover := filepath.Join(dir, "leftover.run")
	if err := os.WriteFile(leftover, make([]byte, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	files.AddString(leftover)
	files.AddString(filepath.Join(dir, "gone.run"))
	m2 := NewManager(Options{Dir: dir, Files: files, Limit: 64})
	if m2.LiveBytes() != 32 || m2.Files().Len() != 1 {
		t.Fatalf("leftover accounting: live=%d len=%d", m2.LiveBytes(), m2.Files().Len())
	}

	// Hostile unlink preserves tracking on Cleanup failure.
	failErr := errors.New("unlink denied")
	m3 := NewManager(Options{
		Dir: dir, Files: m2.Files(), Limit: 64,
		RemoveFile: func(string) error { return failErr },
	})
	if _, err := m3.Cleanup(); !errors.Is(err, failErr) {
		t.Fatalf("hostile Cleanup err = %v, want %v", err, failErr)
	}
	if m3.Files().Len() != 1 {
		t.Fatalf("hostile Cleanup dropped tracked leftover")
	}
	_ = os.Remove(leftover)
}

func TestCancellation(t *testing.T) {
	var flag CancelFlag
	m := NewManager(Options{Dir: t.TempDir(), Limit: 1 << 20, Cancel: &flag})
	flag.Cancel()
	if _, err := m.Create("c-*"); !errors.Is(err, ErrCanceled) {
		t.Fatalf("canceled Create err = %v, want ErrCanceled", err)
	}
	if err := flag.Checkpoint(0); !errors.Is(err, ErrCanceled) {
		t.Fatalf("canceled Checkpoint err = %v, want ErrCanceled", err)
	}
}

func TestCorruptFramesAndDecoderValidation(t *testing.T) {
	dir := t.TempDir()
	short := filepath.Join(dir, "short.run")
	if err := os.WriteFile(short, []byte{1, 2}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenRunFile(short, testMagic, 0); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("short header err = %v", err)
	}

	badMagic := filepath.Join(dir, "badmagic.run")
	if err := os.WriteFile(badMagic, []byte("NOPE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := OpenRunFile(badMagic, testMagic, 0); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("bad magic err = %v", err)
	}

	badLen := filepath.Join(dir, "badlen.run")
	var data [8]byte
	copy(data[:4], testMagic[:])
	binary.LittleEndian.PutUint32(data[4:], 999)
	if err := os.WriteFile(badLen, data[:], 0o600); err != nil {
		t.Fatal(err)
	}
	f, fr, err := OpenRunFile(badLen, testMagic, 0)
	if err != nil {
		t.Fatalf("OpenRunFile(badlen): %v", err)
	}
	defer f.Close()
	if _, err := fr.ReadFrame(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("oversized frame err = %v", err)
	}

	// Decoder validation.
	dec := NewDecoder([]byte{0x02, 0x7f})
	if _, err := dec.ReadNonNegInt("count"); !errors.Is(err, ErrCorrupt) {
		// Varint 0x02 decodes to +1; force negative via 0x01.
		dec = NewDecoder([]byte{0x01})
		if _, err := dec.ReadNonNegInt("count"); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("negative ReadNonNegInt err = %v", err)
		}
	}
	if err := ExpectCount(2, 3, "items"); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("ExpectCount err = %v", err)
	}
	dec = NewDecoder([]byte{0x05, 'a', 'b'})
	if _, err := dec.ReadBytes(); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("truncated ReadBytes err = %v", err)
	}
}

func TestReduceRunsAndTakeSpan(t *testing.T) {
	var removed []int
	runs := []int{1, 2, 3, 4, 5, 6, 7}
	nextID := 100
	reduced, err := ReduceRuns(runs, 3, nil,
		func(r int) error {
			removed = append(removed, r)
			return nil
		},
		func(batch []int) (int, error) {
			nextID++
			return nextID, nil
		},
	)
	if err != nil {
		t.Fatalf("ReduceRuns: %v", err)
	}
	if len(reduced) != 3 || reduced[0] != 101 || reduced[1] != 102 || reduced[2] != 7 {
		t.Fatalf("reduced = %v, want [101 102 7]", reduced)
	}
	if len(removed) != 6 {
		t.Fatalf("removed = %v, want 6 inputs", removed)
	}

	var tail []int
	a := TakeSpan(&tail, 3, 8)
	b := TakeSpan(&tail, 4, 8)
	if len(a) != 3 || len(b) != 4 || cap(a) != 3 || cap(b) != 4 {
		t.Fatalf("TakeSpan lens/caps = (%d/%d, %d/%d)", len(a), cap(a), len(b), cap(b))
	}
}
