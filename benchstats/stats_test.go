package benchstats

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type stubFileInfo struct {
	size int64
}

func (s stubFileInfo) Name() string       { return "stub" }
func (s stubFileInfo) Size() int64        { return s.size }
func (s stubFileInfo) Mode() fs.FileMode  { return 0o644 }
func (s stubFileInfo) ModTime() time.Time { return time.Time{} }
func (s stubFileInfo) IsDir() bool        { return false }
func (s stubFileInfo) Sys() any           { return nil }

func TestDiskBytesFallbackAndRegularFile(t *testing.T) {
	if got := DiskBytes(stubFileInfo{size: 1234}); got != 1234 {
		t.Fatalf("DiskBytes(stub) = %d, want 1234", got)
	}

	path := filepath.Join(t.TempDir(), "data.bin")
	payload := make([]byte, 8192)
	for i := range payload {
		payload[i] = byte(i)
	}
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got := DiskBytes(info)
	if got < int64(len(payload)) {
		t.Fatalf("DiskBytes(regular 8KiB file) = %d, want >= %d", got, len(payload))
	}
}

func TestDiskBytesSparseFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sparse.bin")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(1 << 20); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got := DiskBytes(info)
	if got < 0 || got > 1<<20 {
		t.Fatalf("DiskBytes(1MiB sparse file) = %d, want in [0, %d]", got, 1<<20)
	}
}

func TestProcessCPUNonNegativeAndMonotonic(t *testing.T) {
	before := ProcessCPU()
	if before < 0 {
		t.Fatalf("ProcessCPU() before = %v, want >= 0", before)
	}
	var sum uint64
	for i := range uint64(200_000) {
		sum += i * i
	}
	if sum == 0 {
		t.Fatal("unreachable")
	}
	after := ProcessCPU()
	if after < before {
		t.Fatalf("ProcessCPU() went backwards: before=%v after=%v", before, after)
	}
}
