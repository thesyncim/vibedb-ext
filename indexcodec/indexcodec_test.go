package indexcodec

import (
	"slices"
	"testing"

	"github.com/thesyncim/vibejson"
	"github.com/thesyncim/vibevec/hnsw"
	"github.com/thesyncim/vibevec/sparsevec"
)

func TestHNSWOptionParsersAndHeuristics(t *testing.T) {
	metricCases := []struct {
		in   string
		want hnsw.Metric
		norm string
	}{
		{"", hnsw.MetricCosine, "cosine"},
		{"COS", hnsw.MetricCosine, "cosine"},
		{"vector_cosine_ops", hnsw.MetricCosine, "cosine"},
		{"L2", hnsw.MetricL2, "l2"},
		{"vector_l2_ops", hnsw.MetricL2, "l2"},
		{"inner_product", hnsw.MetricInnerProduct, "ip"},
		{"vector_ip_ops", hnsw.MetricInnerProduct, "ip"},
	}
	for _, tc := range metricCases {
		got, norm, err := ParseHNSWMetricName(tc.in)
		if err != nil || got != tc.want || norm != tc.norm {
			t.Fatalf("ParseHNSWMetricName(%q) = (%v,%q,%v), want (%v,%q,nil)", tc.in, got, norm, err, tc.want, tc.norm)
		}
	}
	if _, _, err := ParseHNSWMetricName("manhattan"); err == nil {
		t.Fatal("expected error for unsupported metric")
	}

	quantCases := []struct {
		in   string
		q    hnsw.Quantization
		bits int
		vvr1 bool
		norm string
	}{
		{"", hnsw.QuantSQ8, 0, false, "sq8"},
		{"SQ4", hnsw.QuantSQ4, 0, false, "sq4"},
		{"float32", hnsw.QuantNone, 0, false, "f32"},
		{"rbq2", hnsw.QuantSQ4, 2, false, "rabitq2"},
		{"RaBitQ", hnsw.QuantSQ4, 4, false, "rabitq4"},
		{"vvr2", hnsw.QuantSQ4, 2, true, "vamana2"},
		{"vamana4", hnsw.QuantSQ4, 4, true, "vamana4"},
	}
	for _, tc := range quantCases {
		q, bits, vvr1, norm, err := ParseHNSWQuantOptions(tc.in)
		if err != nil || q != tc.q || bits != tc.bits || vvr1 != tc.vvr1 || norm != tc.norm {
			t.Fatalf("ParseHNSWQuantOptions(%q) = (%v,%d,%v,%q,%v)", tc.in, q, bits, vvr1, norm, err)
		}
	}
	if _, _, _, _, err := ParseHNSWQuantOptions("pq8"); err == nil {
		t.Fatal("expected error for unsupported quantization")
	}

	if got := HNSWRBQLists(10); got != 1 {
		t.Fatalf("HNSWRBQLists(10) = %d, want 1", got)
	}
	if got := HNSWRBQLists(10000); got != 100 {
		t.Fatalf("HNSWRBQLists(10000) = %d, want 100", got)
	}
	if got := HNSWRBQLists(1000000); got != 256 {
		t.Fatalf("HNSWRBQLists(1000000) = %d, want 256", got)
	}
	if got := HNSWRBQNProbe(1, 32, 10); got != 1 {
		t.Fatalf("HNSWRBQNProbe(1,...) = %d, want 1", got)
	}
	if got := HNSWRBQNProbe(64, 16, 10); got != 8 {
		t.Fatalf("HNSWRBQNProbe(64,16,10) = %d, want 8", got)
	}
	if CmpHNSWSearchResult(hnsw.SearchResult{ID: 2, Distance: 1}, hnsw.SearchResult{ID: 1, Distance: 2}) >= 0 {
		t.Fatal("expected smaller distance to sort first")
	}
	if CmpHNSWSearchResult(hnsw.SearchResult{ID: 1, Distance: 1}, hnsw.SearchResult{ID: 2, Distance: 1}) >= 0 {
		t.Fatal("expected smaller ID tie-break to sort first")
	}

	if allocs := testing.AllocsPerRun(100, func() {
		_, _, _ = ParseHNSWMetricName("cosine")
		_, _, _, _, _ = ParseHNSWQuantOptions("vamana4")
	}); allocs != 0 {
		t.Fatalf("option parsers allocated %.2f times/run, want 0", allocs)
	}
}

func TestExtractVectorFromJSONAndParams(t *testing.T) {
	ptr, err := vibejson.CompilePointer("/emb")
	if err != nil {
		t.Fatal(err)
	}

	vec, _, ok, err := ExtractVectorFromJSON(ptr, []byte(`{"emb":[1,2,3.5]}`), nil, nil)
	if err != nil || !ok || !slices.Equal(vec, []float32{1, 2, 3.5}) {
		t.Fatalf("array extract got (%v,%v,%v)", vec, ok, err)
	}
	vec, _, ok, err = ExtractVectorFromJSON(ptr, []byte(`{"emb":"[4,5,6]"}`), vec, nil)
	if err != nil || !ok || !slices.Equal(vec, []float32{4, 5, 6}) {
		t.Fatalf("string extract got (%v,%v,%v)", vec, ok, err)
	}
	if _, _, ok, err = ExtractVectorFromJSON(ptr, []byte(`{"other":1}`), vec, nil); err != nil || ok {
		t.Fatalf("missing field got (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if _, _, ok, err = ExtractVectorFromJSON(ptr, []byte(`{"emb":null}`), vec, nil); err != nil || ok {
		t.Fatalf("null field got (ok=%v, err=%v), want (false, nil)", ok, err)
	}
	if _, _, _, err = ExtractVectorFromJSON(ptr, []byte(`{"emb":123}`), vec, nil); err == nil {
		t.Fatal("expected error for numeric vector column")
	}

	var buf [3]float32
	pVec, ok := ParseHNSWQueryVectorParam(buf[:0], "[1,2,3]")
	if !ok || !slices.Equal(pVec, []float32{1, 2, 3}) {
		t.Fatalf("string param parse failed: (%v,%v)", pVec, ok)
	}
	pVec, ok = ParseHNSWQueryVectorParam(buf[:0], []byte("[4,5,6]"))
	if !ok || !slices.Equal(pVec, []float32{4, 5, 6}) {
		t.Fatalf("bytes param parse failed: (%v,%v)", pVec, ok)
	}
	pVec, ok = ParseHNSWQueryVectorParam(buf[:0], []float32{7, 8, 9})
	if !ok || !slices.Equal(pVec, []float32{7, 8, 9}) {
		t.Fatalf("slice param parse failed: (%v,%v)", pVec, ok)
	}
	if _, ok := ParseHNSWQueryVectorParam(buf[:0], 42); ok {
		t.Fatal("expected unsupported param type to fail")
	}

	doc := []byte(`{"emb":[1,2,3]}`)
	dst := make([]float32, 0, 4)
	var strBuf []byte
	dst, strBuf, _, _ = ExtractVectorFromJSON(ptr, doc, dst, strBuf)
	if allocs := testing.AllocsPerRun(100, func() {
		var err error
		dst, strBuf, _, err = ExtractVectorFromJSON(ptr, doc, dst, strBuf)
		if err != nil {
			panic(err)
		}
	}); allocs != 0 {
		t.Fatalf("ExtractVectorFromJSON allocated %.2f times/run, want 0", allocs)
	}
}

func TestVVR1MapCodecRoundTripAndCorruption(t *testing.T) {
	in := []uint64{7, 17, 27, 1000000009}
	encoded := AppendVVR1Map(nil, in)
	got, err := DecodeVVR1Map(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, in) {
		t.Fatalf("round-trip mismatch: got=%v want=%v", got, in)
	}

	// Zero-alloc encode into caller buffer.
	dst := make([]byte, len(encoded))
	if allocs := testing.AllocsPerRun(100, func() {
		dst = AppendVVR1Map(dst, in)
	}); allocs != 0 {
		t.Fatalf("AppendVVR1Map allocated %.2f times/run, want 0", allocs)
	}

	// Corrupt CRC32C.
	badCRC := slices.Clone(encoded)
	badCRC[len(badCRC)-1] ^= 0xff
	if _, err := DecodeVVR1Map(badCRC); err == nil {
		t.Fatal("expected CRC32C error")
	}
	// Truncate.
	if _, err := DecodeVVR1Map(encoded[:10]); err == nil {
		t.Fatal("expected header/truncation error")
	}
	// Corrupt length.
	badLen := slices.Clone(encoded)
	badLen[8] = 99
	if _, err := DecodeVVR1Map(badLen); err == nil {
		t.Fatal("expected length error")
	}
}

func TestRangeExcludePartitionKeyAndMapCodec(t *testing.T) {
	p1, err := vibejson.CompilePointer("/tenant")
	if err != nil {
		t.Fatal(err)
	}
	p2, err := vibejson.CompilePointer("/room")
	if err != nil {
		t.Fatal(err)
	}
	ptrs := []vibejson.CompiledPointer{p1, p2}

	k1, ok, err := AppendExcludePartitionKey(nil, []byte(`{"tenant":"acme","room":101}`), ptrs)
	if err != nil || !ok || len(k1) == 0 {
		t.Fatalf("expected valid partition key, got (%x,%v,%v)", k1, ok, err)
	}
	k2, ok, err := AppendExcludePartitionKey(nil, []byte(`{"tenant":"acme","room":102}`), ptrs)
	if err != nil || !ok || slices.Equal(k1, k2) {
		t.Fatalf("expected distinct partition keys for different room")
	}
	if _, ok, err := AppendExcludePartitionKey(nil, []byte(`{"tenant":"acme","room":null}`), ptrs); err != nil || ok {
		t.Fatalf("expected NULL partition column to return ok=false, got (%v,%v)", ok, err)
	}

	// Sorted round-trip.
	sortedEntries := []RangeExcludeMapEntry{
		{DocID: 1, Key: []byte("k1"), PartKey: k1},
		{DocID: 3, Key: []byte("k3"), PartKey: k2},
	}
	rawSorted := AppendRangeExcludeMap(nil, 42, 3, sortedEntries)
	tGen, nextID, keys, parts, slots, keyMap, err := DecodeRangeExcludeMap(rawSorted)
	if err != nil {
		t.Fatal(err)
	}
	if tGen != 42 || nextID != 3 || string(keys.Get(1)) != "k1" || string(keys.Get(3)) != "k3" || len(keys.Get(2)) != 0 {
		t.Fatalf("unexpected sorted decode: tGen=%d nextID=%d", tGen, nextID)
	}
	if !slices.Equal(parts.Get(int(slots[1]-1)), k1) || !slices.Equal(parts.Get(int(slots[3]-1)), k2) {
		t.Fatal("partKey mismatch on sorted decode")
	}
	if id, ok := keyMap.Get([]byte("k3")); !ok || id != 3 {
		t.Fatalf("keyMap lookup k3 got (%d,%v), want (3,true)", id, ok)
	}

	// Unsorted round-trip.
	unsortedEntries := []RangeExcludeMapEntry{
		{DocID: 3, Key: []byte("k3"), PartKey: k2},
		{DocID: 1, Key: []byte("k1"), PartKey: k1},
	}
	rawUnsorted := AppendRangeExcludeMap(nil, 99, 4, unsortedEntries)
	tGen, nextID, keys, parts, slots, keyMap, err = DecodeRangeExcludeMap(rawUnsorted)
	if err != nil {
		t.Fatal(err)
	}
	if tGen != 99 || nextID != 4 || string(keys.Get(1)) != "k1" || string(keys.Get(3)) != "k3" || len(keys.Get(4)) != 0 {
		t.Fatalf("unexpected unsorted decode: tGen=%d nextID=%d", tGen, nextID)
	}
	if !slices.Equal(parts.Get(int(slots[1]-1)), k1) || !slices.Equal(parts.Get(int(slots[3]-1)), k2) {
		t.Fatal("partKey mismatch on unsorted decode")
	}
	if id, ok := keyMap.Get([]byte("k1")); !ok || id != 1 {
		t.Fatalf("keyMap lookup k1 got (%d,%v), want (1,true)", id, ok)
	}

	// Corruption checks.
	bad := slices.Clone(rawSorted)
	bad[len(bad)-1] ^= 0x01
	if _, _, _, _, _, _, err := DecodeRangeExcludeMap(bad); err == nil {
		t.Fatal("expected SHA256 corruption error")
	}
	if _, _, _, _, _, _, err := DecodeRangeExcludeMap(rawSorted[:16]); err == nil {
		t.Fatal("expected truncation error")
	}
}

func TestSparseVecConfig(t *testing.T) {
	if ParseSparseQuant("U8") != sparsevec.QuantU8 {
		t.Fatal("expected QuantU8")
	}
	if ParseSparseQuant("u16") != sparsevec.QuantU16 {
		t.Fatal("expected QuantU16")
	}
	cfg := NewSparseIndexConfig(SparseIndexMeta{Quantization: "u8"})
	if cfg.Dim != sparsevec.DefaultBGEM3Dim || cfg.Quantization != sparsevec.QuantU8 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
	if SentinelEqualityRange.Lower != 0 || SentinelEqualityRange.Upper != 1 {
		t.Fatalf("unexpected SentinelEqualityRange: %+v", SentinelEqualityRange)
	}
}
