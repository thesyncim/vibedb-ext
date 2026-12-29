package benchalloc

import (
	"sync/atomic"
	"testing"
)

var benchSink []byte

func TestRunColdAndWarm(t *testing.T) {
	for _, warm := range []bool{false, true} {
		var calls atomic.Int64
		res := testing.Benchmark(func(b *testing.B) {
			Run(b, warm, func() {
				calls.Add(1)
				benchSink = make([]byte, 32)
			})
		})
		if res.N <= 0 {
			t.Fatalf("warm=%v: res.N = %d, want > 0", warm, res.N)
		}
		wantMin := int64(res.N)
		if warm {
			wantMin += 5
		}
		if got := calls.Load(); got < wantMin {
			t.Fatalf("warm=%v: calls = %d, want >= %d", warm, got, wantMin)
		}
		if warm {
			for _, metric := range []string{"net-threads/batch", "bytes/batch", "allocs/batch"} {
				if _, ok := res.Extra[metric]; !ok {
					t.Fatalf("warm=%v: missing extra metric %q in %v", warm, metric, res.Extra)
				}
			}
		}
	}
}

func TestConcurrentStreamsAndMetrics(t *testing.T) {
	const streams = 4
	var calls [streams]atomic.Int64
	res := testing.Benchmark(func(b *testing.B) {
		Concurrent(b, streams, func(id int) error {
			calls[id].Add(1)
			return nil
		})
	})
	if res.N <= 0 {
		t.Fatalf("res.N = %d, want > 0", res.N)
	}
	for id := range streams {
		if got := calls[id].Load(); got < int64(res.N)+5 {
			t.Fatalf("stream %d calls = %d, want >= %d", id, got, int64(res.N)+5)
		}
	}
	for _, metric := range []string{"net-threads/batch", "bytes/batch", "allocs/batch"} {
		if _, ok := res.Extra[metric]; !ok {
			t.Fatalf("missing extra metric %q in %v", metric, res.Extra)
		}
	}
}

func TestMeasureRecordsMetrics(t *testing.T) {
	var called atomic.Int64
	res := testing.Benchmark(func(b *testing.B) {
		measure(b, func() {
			called.Add(1)
			benchSink = make([]byte, 64)
		})
	})
	if called.Load() == 0 || res.N <= 0 {
		t.Fatalf("expected measure to invoke batch: calls=%d N=%d", called.Load(), res.N)
	}
	if res.Extra["bytes/batch"] < 64 {
		t.Fatalf("bytes/batch = %v, want >= 64", res.Extra["bytes/batch"])
	}
	if res.Extra["allocs/batch"] < 1 {
		t.Fatalf("allocs/batch = %v, want >= 1", res.Extra["allocs/batch"])
	}
}
