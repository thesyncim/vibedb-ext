package ext

import (
	"bytes"
	"math"
	"testing"

	"github.com/thesyncim/vibekit/bufpoison"
	"github.com/thesyncim/vibemem"
)

func TestColBERTMaxSimHook(t *testing.T) {
	if nocolbertBuild {
		SetColBERTMaxSimFunc(nil)
		m := NewManager()
		if err := m.CreateExtension("vector", CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		_, _, _, err := m.EvalScalar("colbert_maxsim", nil, []Arg{
			TextArg([]byte("[[1,0]]")),
			TextArg([]byte("[[1,0]]")),
		})
		requireSQLState(t, err, SQLStateInvalidParamValue, ErrInvalidArgument)
		return
	}
	t.Cleanup(func() { SetColBERTMaxSimFunc(nil) })

	m := NewManager()
	if err := m.CreateExtension("vector", CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	args := []Arg{
		TextArg([]byte("[[1,0],[0,1]]")),
		TextArg([]byte("[[1,0],[0.5,0.5]]")),
	}
	out, kind, isNull, err := m.EvalScalar("colbert_maxsim", nil, args)
	if err != nil || isNull || kind != KindFloat64 {
		t.Fatalf("default colbert_maxsim: kind=%v isNull=%v err=%v", kind, isNull, err)
	}
	// q0=[1,0] max dot = 1.0; q1=[0,1] max dot = 0.5 -> total = 1.5.
	if got := DecodeFloat64(out); math.Abs(got-1.5) > 1e-6 {
		t.Fatalf("default colbert_maxsim = %v, want 1.5", got)
	}

	called := false
	SetColBERTMaxSimFunc(func(query, doc []float32, dim int) float32 {
		called = true
		if dim != 2 || len(query) != 4 || len(doc) != 4 {
			t.Errorf("unexpected hook input: dim=%d len(q)=%d len(d)=%d", dim, len(query), len(doc))
		}
		return 42.25
	})
	out, _, _, err = m.EvalScalar("colbert_maxsim", out[:0], args)
	if err != nil || !called || DecodeFloat64(out) != 42.25 {
		t.Fatalf("hook colbert_maxsim: called=%v val=%v err=%v", called, DecodeFloat64(out), err)
	}

	// Restoring nil falls back to the built-in scalar kernel.
	SetColBERTMaxSimFunc(nil)
	out, _, _, err = m.EvalScalar("colbert_maxsim", out[:0], args)
	if err != nil || math.Abs(DecodeFloat64(out)-1.5) > 1e-6 {
		t.Fatalf("restored colbert_maxsim = %v err=%v, want 1.5", DecodeFloat64(out), err)
	}
}

func TestStatStatementsFactoryHook(t *testing.T) {
	t.Cleanup(func() { SetStatStatementsFactory(nil) })

	factoryCalls := 0
	SetStatStatementsFactory(func() StatStatementsProvider {
		factoryCalls++
		p := &mockStatProvider{}
		p.record("db1", "bob", "SELECT $1", 1_000_000, 3)
		return p
	})

	m := NewManager()
	if err := m.CreateExtension("pg_stat_statements", CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if factoryCalls != 1 {
		t.Fatalf("factoryCalls = %d, want 1", factoryCalls)
	}
	rows, err := m.StatStatementRows(StatSnapshotOptions{})
	if err != nil || len(rows) != 1 || rows[0].DBName != "db1" || rows[0].Rows != 3 {
		t.Fatalf("StatStatementRows = %+v err=%v", rows, err)
	}

	// Explicit provider prevents factory invocation.
	explicit := &mockStatProvider{}
	m2 := NewManager()
	m2.SetStatStatementsProvider(explicit)
	if err := m2.CreateExtension("pg_stat_statements", CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if factoryCalls != 1 {
		t.Fatalf("factory should not run when provider is bound: calls=%d", factoryCalls)
	}
}

func TestOffHeapAllocatorBridge(t *testing.T) {
	alloc := NewOffHeapAllocator(vibemem.WithRedzoneCanary(true))
	defer alloc.Close()

	m := NewManager()
	if _, err := m.AcquireScratch(64); err == nil {
		t.Fatal("expected error acquiring scratch without bound allocator")
	}
	m.SetAllocator(alloc)
	if m.Allocator() != alloc {
		t.Fatal("Allocator mismatch")
	}

	clone := m.Clone()
	if clone.Allocator() != alloc {
		t.Fatal("cloned Manager did not preserve bound allocator")
	}

	lease, err := clone.AcquireScratch(128)
	if err != nil {
		t.Fatalf("AcquireScratch: %v", err)
	}
	defer lease.Release()
	copy(lease.Bytes(), []byte("vibedb-ext"))
	if !bytes.HasPrefix(lease.Bytes(), []byte("vibedb-ext")) {
		t.Fatalf("unexpected scratch contents: %q", lease.Bytes()[:10])
	}
}

func TestReuseBytesPoisoning(t *testing.T) {
	buf := []byte("secret-bytes-123")
	out := reuseBytes(buf, 64)
	if len(out) != 0 || cap(out) != len(buf) {
		t.Fatalf("len=%d cap=%d, want 0/%d", len(out), cap(out), len(buf))
	}
	if bufpoison.Enabled {
		for i, b := range out[:cap(out)] {
			if b != bufpoison.Pattern {
				t.Fatalf("byte[%d] = %#x, want poison %#x", i, b, bufpoison.Pattern)
			}
		}
	}
	if got := reuseBytes(make([]byte, 0, 128), 64); got != nil {
		t.Fatalf("oversized buffer was not dropped: cap=%d", cap(got))
	}
}
