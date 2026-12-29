package pinnedjoin

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
)

func typeHasPointer(t reflect.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map, reflect.Chan, reflect.Func, reflect.Interface, reflect.String, reflect.UnsafePointer:
		return true
	case reflect.Array:
		return typeHasPointer(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			if typeHasPointer(t.Field(i).Type) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func TestPinnedDimStructsPointerFree(t *testing.T) {
	metaType := reflect.TypeOf(pinnedDimKeyMeta{})
	if got := metaType.Size(); got != 24 {
		t.Fatalf("sizeof(pinnedDimKeyMeta) = %d, want 24", got)
	}
	if typeHasPointer(metaType) {
		t.Fatal("pinnedDimKeyMeta contains a Go pointer")
	}
	if typeHasPointer(reflect.TypeOf(joinBloomBlock{})) {
		t.Fatal("joinBloomBlock contains a Go pointer")
	}
	elemTypes := []struct {
		name string
		typ  reflect.Type
	}{
		{"buckets", reflect.TypeOf(int32(0))},
		{"next", reflect.TypeOf(int32(0))},
		{"rows", reflect.TypeOf(uint64(0))},
		{"intKeys", reflect.TypeOf(int64(0))},
		{"keyMeta", metaType},
		{"keyBytes", reflect.TypeOf(byte(0))},
		{"bloom.blocks", reflect.TypeOf(joinBloomBlock{})},
	}
	for _, tc := range elemTypes {
		if typeHasPointer(tc.typ) {
			t.Fatalf("PinnedDimTable.%s element type %s contains a Go pointer", tc.name, tc.typ)
		}
	}
}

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
	var sc PinnedDimProbeScratch
	probeKeys := []int64{30, 31, 60}
	if matched := tbl.ProbeInt64Batch(probeKeys, &sc); matched != 2 {
		t.Fatalf("ProbeInt64Batch matched = %d, want 2", matched)
	}
	if !sc.OutFound()[0] || sc.OutRows()[0] != 11 || sc.OutFound()[1] || !sc.OutFound()[2] || sc.OutRows()[2] != 21 {
		t.Fatalf("unexpected scratch results: found=%v rows=%v", sc.OutFound()[:3], sc.OutRows()[:3])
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
