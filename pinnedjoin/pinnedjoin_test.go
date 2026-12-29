package pinnedjoin

import (
	"fmt"
	"sync"
	"testing"
)

func TestPinnedDimJoinCacheInt64AndScalars(t *testing.T) {
	cache := NewPinnedDimJoinCache(8)
	key := PinnedDimCacheKey{TableID: 1, VisibleGen: 10, KeyColMask: 1}
	keys := make([]int64, 128)
	rows := make([]uint64, 128)
	for i := range keys {
		keys[i] = int64(i * 3)
		rows[i] = uint64(i + 1)
	}
	tbl, hit, err := cache.GetOrBuildInt64(key, keys, rows)
	if err != nil || hit || tbl == nil || !tbl.BloomActive() || tbl.Len() != 128 {
		t.Fatalf("build mismatch: hit=%v err=%v tbl=%v", hit, err, tbl)
	}
	if got, ok := tbl.ProbeInt64(30); !ok || got != 11 {
		t.Fatalf("ProbeInt64(30) = (%d, %v), want (11, true)", got, ok)
	}
	if _, ok := tbl.ProbeInt64(31); ok {
		t.Fatal("expected miss for 31")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range keys {
				if got, ok := tbl.ProbeInt64(keys[i]); !ok || got != rows[i] {
					t.Errorf("concurrent probe failed for %d", keys[i])
				}
			}
		}()
	}
	wg.Wait()

	cache.InvalidateTable(1)
	if cache.Lookup(key) != nil {
		t.Fatal("expected cache miss after InvalidateTable")
	}

	skey := PinnedDimCacheKey{TableID: 2, VisibleGen: 1, KeyColMask: 1}
	scells := []Scalar{NewStringScalar("a"), NewStringScalar("b"), NewBoolScalar(true)}
	stbl, _, err := cache.GetOrBuildScalars(skey, scells, []uint64{10, 20, 30})
	if err != nil || stbl == nil {
		t.Fatalf("GetOrBuildScalars failed: %v", err)
	}
	if got, ok := stbl.ProbeScalar(NewStringScalar("b")); !ok || got != 20 {
		t.Fatalf("ProbeScalar(b) = (%d, %v), want (20, true)", got, ok)
	}
}

func ExamplePinnedDimJoinCache() {
	cache := NewPinnedDimJoinCache(4)
	tbl, _, err := cache.GetOrBuildInt64(
		PinnedDimCacheKey{TableID: 1, VisibleGen: 1, KeyColMask: 1},
		[]int64{10, 20}, []uint64{1, 2},
	)
	if err != nil {
		panic(err)
	}
	row, ok := tbl.ProbeInt64(20)
	fmt.Println(row, ok)
	// Output: 2 true
}
