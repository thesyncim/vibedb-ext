// Package filespill provides bounded temporary-file run management, quota-
// enforced streaming writers, length-prefixed binary framing, fail-closed
// record decoding, and generic multi-pass run reduction.
package filespill

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sync/atomic"

	"github.com/thesyncim/vibekit/bytemap"
)

var (
	// ErrCorrupt reports truncated or malformed spill stream headers/records.
	ErrCorrupt = errors.New("filespill: corrupt spill stream")
	// ErrCanceled reports cooperative cancellation via CancelFlag.
	ErrCanceled = errors.New("filespill: canceled")
	// ErrFrameTooLarge reports a record whose payload exceeds the 4 GiB frame limit.
	ErrFrameTooLarge = errors.New("filespill: record exceeds 4GiB frame limit")
)

// BudgetError reports exhaustion of the configured spill disk quota.
type BudgetError struct {
	Bytes int64
	Limit int64
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("filespill: spill budget exceeded (%d > %d bytes)", e.Bytes, e.Limit)
}

// CancelFlag supports cooperative, lock-free cancellation across spill work.
type CancelFlag struct {
	canceled atomic.Bool
}

// Cancel marks the flag as canceled.
func (f *CancelFlag) Cancel() {
	if f != nil {
		f.canceled.Store(true)
	}
}

// Canceled reports whether Cancel has been called.
func (f *CancelFlag) Canceled() bool {
	return f != nil && f.canceled.Load()
}

// Err returns ErrCanceled if f is canceled.
func (f *CancelFlag) Err() error {
	if f != nil && f.canceled.Load() {
		return ErrCanceled
	}
	return nil
}

// Checkpoint polls cancellation every 1,024 steps.
func (f *CancelFlag) Checkpoint(step int) error {
	if f != nil && step&1023 == 0 && f.canceled.Load() {
		return ErrCanceled
	}
	return nil
}

// Run identifies one finalized temporary spill run file on disk.
type Run struct {
	Path string
	Size int64
}

// Options configures a Manager.
type Options struct {
	// Dir is passed to os.CreateTemp. Empty uses the OS default temp dir.
	Dir string
	// Files optionally reuses a live-run tracking set across executions.
	// Any existing entries are stat'd and charged against Limit.
	Files *bytemap.Set
	// Limit bounds total live spill bytes on disk; negative disables the quota.
	Limit int64
	// Cancel optionally signals cooperative cancellation.
	Cancel *CancelFlag
	// RemoveFile overrides os.Remove when non-nil (for fault-injection tests).
	RemoveFile func(string) error
}

// Manager tracks temporary spill run files, enforces a bounded byte quota,
// and reuses writer buffers across runs. Not safe for concurrent use.
type Manager struct {
	output     *outputBuffers
	dir        string
	files      *bytemap.Set
	limit      int64
	live       int64
	cancel     *CancelFlag
	removeFile func(string) error
	runs       uint64
	size       int64
}

type outputBuffers struct {
	buf   *bufio.Writer
	quota QuotaWriter
}

// NewManager creates a Manager reusing opts.Files if provided. Any leftover
// paths in opts.Files are stat'd and charged against opts.Limit; missing paths
// are dropped, and unstatable paths conservatively saturate live bytes to Limit.
func NewManager(opts Options) *Manager {
	m := &Manager{
		dir:        opts.Dir,
		files:      opts.Files,
		limit:      opts.Limit,
		cancel:     opts.Cancel,
		removeFile: opts.RemoveFile,
	}
	if opts.Files != nil && opts.Files.Len() > 0 {
		var missing []string
		opts.Files.Iterate(func(key []byte) bool {
			path := string(key)
			info, err := os.Stat(path)
			switch {
			case err == nil:
				m.live = saturatedBytes(m.live, info.Size())
			case errors.Is(err, os.ErrNotExist):
				missing = append(missing, path)
			default:
				if m.limit >= 0 {
					m.live = m.limit
				}
			}
			return true
		})
		for _, path := range missing {
			opts.Files.DeleteString(path)
		}
	}
	return m
}

// LiveBytes returns the bytes currently charged against the quota.
func (m *Manager) LiveBytes() int64 { return m.live }

// Runs returns the cumulative number of finalized runs written by m.
func (m *Manager) Runs() uint64 { return m.runs }

// SpilledBytes returns the cumulative bytes written across finalized runs.
func (m *Manager) SpilledBytes() int64 { return m.size }

// Files returns the underlying live-run path set (may be nil if never spilled).
func (m *Manager) Files() *bytemap.Set { return m.files }

// QuotaWriter wraps an io.Writer with cooperative cancellation and a byte limit.
type QuotaWriter struct {
	dst       io.Writer
	remaining int64
	limit     int64
	cancel    *CancelFlag
}

// Write checks cancellation and quota before forwarding src to the wrapped writer.
func (w *QuotaWriter) Write(src []byte) (int, error) {
	if err := w.cancel.Err(); err != nil {
		return 0, err
	}
	if w.limit >= 0 && int64(len(src)) > w.remaining {
		return 0, &BudgetError{
			Bytes: saturatedBytes(w.limit, 1),
			Limit: w.limit,
		}
	}
	n, err := w.dst.Write(src)
	if w.limit >= 0 {
		w.remaining -= int64(n)
	}
	return n, err
}

// Writer returns an io.Writer targeting file with quota and cancellation checks
// when configured.
func (m *Manager) Writer(file *os.File) io.Writer {
	if m.limit < 0 && m.cancel == nil {
		return file
	}
	if m.output == nil {
		m.output = new(outputBuffers)
	}
	m.output.quota = QuotaWriter{
		dst:       file,
		remaining: max(m.limit-m.live, 0),
		limit:     m.limit,
		cancel:    m.cancel,
	}
	return &m.output.quota
}

// RunWriter returns a reused buffered writer of at least size bytes wrapping
// m.Writer(f).
func (m *Manager) RunWriter(f *os.File, size int) *bufio.Writer {
	if m.output == nil {
		m.output = new(outputBuffers)
	}
	dst := m.Writer(f)
	if m.output.buf == nil {
		m.output.buf = bufio.NewWriterSize(dst, size)
	} else {
		m.output.buf.Reset(dst)
	}
	return m.output.buf
}

// Create creates and tracks a new temporary run file in m's directory.
func (m *Manager) Create(pattern string) (*os.File, error) {
	if err := m.cancel.Err(); err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(m.dir, pattern)
	if err == nil {
		if m.files == nil {
			m.files = bytemap.NewSet(8)
		}
		m.files.AddString(f.Name())
	}
	return f, err
}

// CreateRunWriter creates a run file, allocates/resets a buffered writer, and
// writes the 4-byte stream magic header.
func (m *Manager) CreateRunWriter(prefix string, bufSize int, magic [4]byte) (*os.File, *bufio.Writer, error) {
	f, err := m.Create(prefix)
	if err != nil {
		return nil, nil, err
	}
	w := m.RunWriter(f, bufSize)
	if _, err := w.Write(magic[:]); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	return f, w, nil
}

func (m *Manager) unlink(path string) error {
	if m.removeFile != nil {
		return m.removeFile(path)
	}
	return os.Remove(path)
}

// Finish closes f, checks the final file size against Limit, unlinks on quota
// rejection (retaining tracking if unlink fails), and returns the finalized Run.
func (m *Manager) Finish(f *os.File) (Run, error) {
	if err := m.cancel.Err(); err != nil {
		_ = f.Close()
		return Run{}, err
	}
	info, err := f.Stat()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return Run{}, err
	}
	if err := m.cancel.Err(); err != nil {
		return Run{}, err
	}
	run := Run{Path: f.Name(), Size: info.Size()}
	if m.limit >= 0 && run.Size > m.limit-m.live {
		budgetErr := &BudgetError{
			Bytes: saturatedBytes(m.live, run.Size),
			Limit: m.limit,
		}
		if removeErr := m.unlink(run.Path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			m.live = saturatedBytes(m.live, run.Size)
			return Run{}, errors.Join(budgetErr, removeErr)
		}
		if m.files != nil {
			m.files.DeleteString(run.Path)
		}
		return Run{}, budgetErr
	}
	m.runs++
	m.size = saturatedBytes(m.size, run.Size)
	m.live = saturatedBytes(m.live, run.Size)
	return run, nil
}

// Remove deletes run from disk, removes it from tracking, and credits its size
// back to the quota.
func (m *Manager) Remove(run Run) error {
	if err := m.unlink(run.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if m.files != nil {
		m.files.DeleteString(run.Path)
	}
	m.live = max(m.live-run.Size, 0)
	return nil
}

// Cleanup removes every tracked run file and returns the (cleared on success)
// tracking set for reuse by a subsequent execution.
func (m *Manager) Cleanup() (*bytemap.Set, error) {
	var cleanupErr error
	if m.files != nil && m.files.Len() > 0 {
		var removed []string
		m.files.Iterate(func(key []byte) bool {
			path := string(key)
			if err := m.unlink(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupErr = errors.Join(cleanupErr, err)
				return true
			}
			removed = append(removed, path)
			return true
		})
		if cleanupErr == nil {
			m.files.Reset()
		} else {
			for _, path := range removed {
				m.files.DeleteString(path)
			}
		}
	}
	if cleanupErr == nil {
		m.live = 0
	}
	return m.files, cleanupErr
}

// WriteStream creates a run file with magic, writes count length-prefixed
// records produced by encode(buf[:4], i), flushes, and finalizes the Run.
func (m *Manager) WriteStream(
	prefix string,
	bufSize int,
	magic [4]byte,
	count int,
	encode func(dst []byte, i int) []byte,
) (Run, error) {
	f, w, err := m.CreateRunWriter(prefix, bufSize, magic)
	if err != nil {
		return Run{}, err
	}
	buf := make([]byte, 4, 4096)
	for i := range count {
		if err := m.cancel.Checkpoint(i); err != nil {
			_ = f.Close()
			return Run{}, err
		}
		buf = encode(buf[:4], i)
		if err := WriteFrame(w, buf); err != nil {
			_ = f.Close()
			return Run{}, err
		}
	}
	if err := w.Flush(); err != nil {
		_ = f.Close()
		return Run{}, err
	}
	return m.Finish(f)
}

// ReduceRuns repeatedly merges batches of up to fanIn runs until at most fanIn
// remain. Singleton trailing batches pass through without rewriting.
func ReduceRuns[R any](
	runs []R,
	fanIn int,
	cancel *CancelFlag,
	remove func(R) error,
	merge func([]R) (R, error),
) ([]R, error) {
	if fanIn < 2 {
		return runs, fmt.Errorf("%w: fanIn %d must be >= 2", ErrCorrupt, fanIn)
	}
	for len(runs) > fanIn {
		next := runs[:0]
		for start := 0; start < len(runs); start += fanIn {
			if err := cancel.Err(); err != nil {
				return nil, err
			}
			batch := runs[start:min(start+fanIn, len(runs))]
			if len(batch) == 1 {
				next = append(next, batch[0])
				break
			}
			merged, err := merge(batch)
			if err != nil {
				return nil, err
			}
			for _, run := range batch {
				if err := remove(run); err != nil {
					return nil, err
				}
			}
			next = append(next, merged)
		}
		clear(runs[len(next):])
		runs = next
	}
	return runs, nil
}

func saturatedBytes(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
