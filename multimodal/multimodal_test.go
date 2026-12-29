//go:build !noext

package multimodal

import (
	"fmt"
	"math"
	"math/rand"
	"slices"
	"testing"

	vgraph "github.com/thesyncim/vibegraph"
	"github.com/thesyncim/vibetin/pgfts"
	"github.com/thesyncim/vibevec/hnsw"
	"github.com/thesyncim/vibevec/hybrid"
)

// roaringFilterFixture implements hybrid.RoaringFilter over a sorted uint32 slice
// and matching bitset with zero heap allocations on Count/Contains/AppendIDsInto.
type roaringFilterFixture struct {
	ids   []uint32
	words []uint64
}

func newRoaringFilterFixture(n int, pred func(id int) bool) roaringFilterFixture {
	var f roaringFilterFixture
	f.words = make([]uint64, (n+63)>>6)
	for i := range n {
		if pred(i) {
			f.ids = append(f.ids, uint32(i))
			f.words[i>>6] |= uint64(1) << uint(i&63)
		}
	}
	return f
}

func (r *roaringFilterFixture) Count() uint64 { return uint64(len(r.ids)) }

func (r *roaringFilterFixture) Contains(id uint32) bool {
	wi := int(id >> 6)
	if wi >= len(r.words) {
		return false
	}
	return r.words[wi]&(uint64(1)<<uint(id&63)) != 0
}

func (r *roaringFilterFixture) AppendIDsInto(dst []uint32) []uint32 {
	return append(dst, r.ids...)
}

type mmFixture struct {
	n     int
	dim   int
	vecs  []float32
	query []float32
	rbq   *hnsw.RaBitQExStore
	ivf   *hnsw.IVFRaBitQEx
	bm25  *pgfts.BP128Index
	tsq   pgfts.TSQuery
	graph *vgraph.Reader
	adj   map[uint32][]uint32
	masks map[string]roaringFilterFixture
	exec  MultiModalExecutor
}

func buildMMFixture(tb testing.TB, n, dim int) *mmFixture {
	tb.Helper()
	rng := rand.New(rand.NewSource(42))

	vecs := make([]float32, n*dim)
	docIDs := make([]uint64, n)
	for i := range n {
		docIDs[i] = uint64(i)
		var normSq float64
		for d := range dim {
			v := float32(rng.NormFloat64())
			vecs[i*dim+d] = v
			normSq += float64(v * v)
		}
		inv := float32(1.0 / math.Sqrt(normSq))
		for d := range dim {
			vecs[i*dim+d] *= inv
		}
	}
	qVec := make([]float32, dim)
	var qNorm float64
	for d := range dim {
		v := float32(rng.NormFloat64())
		qVec[d] = v
		qNorm += float64(v * v)
	}
	invQ := float32(1.0 / math.Sqrt(qNorm))
	for d := range dim {
		qVec[d] *= invQ
	}

	rbq, err := hnsw.NewRaBitQExStore(dim, 4, hnsw.MetricL2, 12345, nil)
	if err != nil {
		tb.Fatal(err)
	}
	rbq.Reserve(n)
	var addSc hnsw.RaBitQExScratch
	for i := range n {
		if _, err := rbq.Add(vecs[i*dim:(i+1)*dim], &addSc); err != nil {
			tb.Fatal(err)
		}
	}

	kLists := 16
	ivf, err := hnsw.BuildIVFRaBitQEx(vecs, docIDs, dim, 4, kLists, 6, hnsw.MetricL2, 12345)
	if err != nil {
		tb.Fatal(err)
	}

	fb := pgfts.NewBP128Builder(pgfts.ConfigSimple)
	for i := range n {
		switch {
		case i%20 == 0:
			fb.AddDocBytes([]byte("quantum vector database planner"))
		case i%5 == 0:
			fb.AddDocBytes([]byte("vector index roaring bsi"))
		case i%3 == 0:
			fb.AddDocBytes([]byte("database graph traversal"))
		default:
			fb.AddDocBytes([]byte("storage engine stripe cache"))
		}
	}
	bm25 := fb.Build()
	var tsq pgfts.TSQuery
	if err := pgfts.ParseTSQueryInto(&tsq, "vector & database"); err != nil {
		tb.Fatal(err)
	}

	gb := vgraph.NewBuilder(1)
	adj := make(map[uint32][]uint32, n)
	for i := range n {
		_, err := gb.AddNode(vgraph.NodeMeta{
			KeyHash: uint64(i) + 1,
			ID:      uint32(i),
			Kind:    1,
			Tree:    vgraph.TreeLink{Parent: vgraph.InvalidNodeID, SubtreeEnd: uint32(i)},
		})
		if err != nil {
			tb.Fatal(err)
		}
	}
	for i := range n {
		for step := 1; step <= 2; step++ {
			dst := uint32((i + step*7) % n)
			if err := gb.AddEdge(uint32(i), vgraph.CSREdge{Target: dst, Span: vgraph.InvalidSpanID, Type: 1, Conf: 200}); err != nil {
				tb.Fatal(err)
			}
			adj[uint32(i)] = append(adj[uint32(i)], dst)
			adj[dst] = append(adj[dst], uint32(i))
		}
	}
	graphBytes, err := gb.SealBytes()
	if err != nil {
		tb.Fatal(err)
	}
	graph, err := vgraph.OpenBytes(graphBytes)
	if err != nil {
		tb.Fatal(err)
	}

	regimes := []struct {
		name string
		hi   int64
	}{
		{"0.1%", 0},
		{"1%", 9},
		{"5%", 49},
		{"50%", 499},
		{"95%", 949},
	}
	masks := make(map[string]roaringFilterFixture, len(regimes))
	for _, r := range regimes {
		hi := r.hi
		masks[r.name] = newRoaringFilterFixture(n, func(i int) bool {
			return int64((i*1000)/n) <= hi
		})
	}

	exec := MultiModalExecutor{
		RaBitQ: rbq,
		IVF:    ivf,
		BM25:   bm25,
		Graph:  graph,
		Fusion: &hybrid.FilteredFusionEngine{
			RaBitQ: rbq,
			BM25:   bm25,
		},
		Params: DefaultMultiModalCostParams(),
	}

	return &mmFixture{
		n: n, dim: dim, vecs: vecs, query: qVec,
		rbq: rbq, ivf: ivf, bm25: bm25, tsq: tsq,
		graph: graph, adj: adj, masks: masks, exec: exec,
	}
}

func (f *mmFixture) close() {
	if f.graph != nil {
		_ = f.graph.Close()
	}
}

func TestMultiModalSelectivityMeasurement(t *testing.T) {
	f := buildMMFixture(t, 4096, 32)
	defer f.close()

	cases := []struct {
		name  string
		wantS float64
	}{
		{"0.1%", 0.001},
		{"1%", 0.01},
		{"5%", 0.05},
		{"50%", 0.50},
		{"95%", 0.95},
	}
	for _, tc := range cases {
		mv := f.masks[tc.name]
		cnt, sel := MeasureRoaringSelectivity(&mv, uint64(f.n))
		if cnt != mv.Count() {
			t.Fatalf("%s count mismatch: got=%d want=%d", tc.name, cnt, mv.Count())
		}
		if math.Abs(sel-tc.wantS) > 0.002 {
			t.Fatalf("%s selectivity %.4f too far from %.4f", tc.name, sel, tc.wantS)
		}
	}

	if cnt, sel := MeasureRoaringSelectivity(nil, 100); cnt != 100 || sel != 1.0 {
		t.Fatalf("nil mask got (%d, %.2f), want (100, 1.00)", cnt, sel)
	}
	if cnt, sel := MeasureRoaringSelectivity(nil, 0); cnt != 0 || sel != 0 {
		t.Fatalf("zero rows got (%d, %.2f), want (0, 0)", cnt, sel)
	}

	df, fsel := MeasureBP128TermSelectivity(f.bm25, []byte("vector"))
	if df == 0 || fsel <= 0 {
		t.Fatalf("expected non-zero BP128 TermDF for 'vector', got df=%d sel=%.4f", df, fsel)
	}
	if df, fsel := MeasureBP128TermSelectivity(nil, []byte("vector")); df != 0 || fsel != 0 {
		t.Fatalf("nil bm25 got (%d, %.2f), want (0, 0)", df, fsel)
	}
}

func TestMultiModalPlannerRegimeSelection(t *testing.T) {
	params := DefaultMultiModalCostParams()
	const N = 100_000

	cases := []struct {
		name string
		spec MultiModalQuerySpec
		want MultiModalStrategy
	}{
		{
			name: "0.1%_vector_bsi",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 100,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
			},
			want: MMPlanBSIPreFilterRaBitQ,
		},
		{
			name: "1%_vector_bsi",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 1_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
			},
			want: MMPlanBSIPreFilterRaBitQ,
		},
		{
			name: "5%_vector_bsi",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 5_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
			},
			want: MMPlanBSIPreFilterRaBitQ,
		},
		{
			name: "50%_vector_ivf_bsi",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 50_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
			},
			want: MMPlanIVFRaBitQPostFilter,
		},
		{
			name: "95%_vector_ivf_bsi",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 95_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
			},
			want: MMPlanIVFRaBitQPostFilter,
		},
		{
			name: "hybrid_bp128_rabitq_fusion",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 5_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
				HasFTS: true, FTSTermCount: 2, FTSMinDF: 2_000, FTSUnionDF: 6_000,
			},
			want: MMPlanHybridBP128RaBitQFusion,
		},
		{
			name: "graph_first_small_frontier",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 5_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
				HasGraph: true, GraphSeedCount: 2, GraphMaxHops: 2, GraphAvgDegree: 3, GraphNodeCount: N,
			},
			want: MMPlanGraphFirstExpand,
		},
		{
			name: "graph_huge_frontier_loses_to_ivf",
			spec: MultiModalQuerySpec{
				CorpusRows: N, TopK: 10,
				HasRelFilter: true, RelExactCount: 95_000,
				HasVector: true, VectorDim: 64,
				HasIVF: true, IVFLists: 64, IVFNProbe: 8,
				HasGraph: true, GraphSeedCount: 5_000, GraphMaxHops: 3, GraphAvgDegree: 10, GraphNodeCount: N,
			},
			want: MMPlanIVFRaBitQPostFilter,
		},
	}

	for _, tc := range cases {
		got := PlanMultiModal(tc.spec, params)
		if got.Strategy != tc.want {
			t.Fatalf("%s: got %s, want %s (costs: bsi=%.1f ivf=%.1f hybrid=%.1f graph=%.1f)",
				tc.name, got.Strategy, tc.want, got.CostBSIPre, got.CostIVFPost, got.CostHybridFuse, got.CostGraphFirst)
		}
		if allocs := testing.AllocsPerRun(100, func() {
			_ = PlanMultiModal(tc.spec, params)
		}); allocs != 0 {
			t.Fatalf("%s: PlanMultiModal allocated %.2f times/run, want 0.00", tc.name, allocs)
		}
	}
}

func TestMultiModalEndToEndParityAcrossRegimes(t *testing.T) {
	f := buildMMFixture(t, 4096, 32)
	defer f.close()

	const topK = 10
	sc := NewMultiModalScratch()
	var rbqQ hnsw.RaBitQExQuery
	if err := f.rbq.PrepareQueryInto(&rbqQ, f.query); err != nil {
		t.Fatal(err)
	}
	refDists := f.rbq.BatchDistancesInto(nil, &rbqQ)

	for _, regime := range []string{"0.1%", "1%", "5%", "50%", "95%"} {
		mv := f.masks[regime]
		q := &MultiModalQuery{
			Dense:     f.query,
			IVFNProbe: f.ivf.Lists(),
			TopK:      topK,
			Filter:    hybrid.DocFilter{Roaring: &mv},
		}

		var ref []hybrid.Hit
		for id, d := range refDists {
			if mv.Contains(uint32(id)) {
				ref = mmInsertTopK(ref, topK, hybrid.Hit{DocID: uint64(id), Score: -d})
			}
		}

		gotPre, err := f.exec.ExecuteForcedInto(MMPlanBSIPreFilterRaBitQ, q, sc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotPre, ref) {
			t.Fatalf("regime %s BSIPreFilter (TopKSubsetInto) parity mismatch:\n  got=%v\n  ref=%v", regime, gotPre, ref)
		}

		qBit := &MultiModalQuery{
			Dense:  f.query,
			TopK:   topK,
			Filter: hybrid.DocFilter{DocBitset: mv.words},
		}
		gotBit, err := f.exec.ExecuteForcedInto(MMPlanBSIPreFilterRaBitQ, qBit, sc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotBit, ref) {
			t.Fatalf("regime %s BSIPreFilter (TopKBitsetInto) parity mismatch:\n  got=%v\n  ref=%v", regime, gotBit, ref)
		}

		var ivfSc hnsw.IVFRaBitQExScratch
		ivfRefRaw, err := f.ivf.SearchInto(f.query, f.ivf.Lists(), topK, func(docID uint64) bool {
			return mv.Contains(uint32(docID))
		}, &ivfSc, nil)
		if err != nil {
			t.Fatal(err)
		}
		ivfRef := make([]hybrid.Hit, len(ivfRefRaw))
		for i, r := range ivfRefRaw {
			ivfRef[i] = hybrid.Hit{DocID: r.ID, Score: -r.Distance}
		}

		gotIVF, err := f.exec.ExecuteForcedInto(MMPlanIVFRaBitQPostFilter, q, sc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(gotIVF, ivfRef) {
			t.Fatalf("regime %s IVFRaBitQEx parity mismatch:\n  got=%v\n  ref=%v", regime, gotIVF, ivfRef)
		}
	}

	mv5 := f.masks["5%"]
	qHybrid := &MultiModalQuery{
		Dense:     f.query,
		BM25Query: &f.tsq,
		TopK:      topK,
		Filter:    hybrid.DocFilter{Roaring: &mv5},
		Fusion:    hybrid.FusionRRF,
	}
	gotFuse, planFuse, err := f.exec.ExecuteInto(qHybrid, sc)
	if err != nil {
		t.Fatal(err)
	}
	if planFuse.Strategy != MMPlanHybridBP128RaBitQFusion {
		t.Fatalf("expected HybridBP128+RaBitQExFusion plan, got %s", planFuse.Strategy)
	}
	fSc := hybrid.NewFilteredFusionScratch()
	refFuse, err := f.exec.Fusion.SearchInto(&hybrid.FilteredFusionQuery{
		Dense:     f.query,
		BM25Query: &f.tsq,
		TopK:      topK,
		Filter:    hybrid.DocFilter{Roaring: &mv5},
		Fusion:    hybrid.FusionRRF,
	}, fSc)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(gotFuse, refFuse) {
		t.Fatalf("hybrid fusion parity mismatch:\n  got=%v\n  ref=%v", gotFuse, refFuse)
	}

	mv50 := f.masks["50%"]
	seeds := []uint32{5, 19}
	qGraph := &MultiModalQuery{
		Dense:        f.query,
		TopK:         topK,
		Filter:       hybrid.DocFilter{Roaring: &mv50},
		GraphSeeds:   seeds,
		GraphMaxHops: 2,
		GraphDir:     vgraph.DirBoth,
	}
	gotGraph, planGraph, err := f.exec.ExecuteInto(qGraph, sc)
	if err != nil {
		t.Fatal(err)
	}
	if planGraph.Strategy != MMPlanGraphFirstExpand {
		t.Fatalf("expected GraphFirstExpand plan, got %s", planGraph.Strategy)
	}

	visited := map[uint32]bool{}
	frontier := append([]uint32(nil), seeds...)
	for _, s := range seeds {
		visited[s] = true
	}
	for range 2 {
		var next []uint32
		for _, u := range frontier {
			for _, v := range f.adj[u] {
				if !visited[v] {
					visited[v] = true
					next = append(next, v)
				}
			}
		}
		frontier = next
	}
	var refGraph []hybrid.Hit
	for nid := range visited {
		if mv50.Contains(nid) {
			refGraph = mmInsertTopK(refGraph, topK, hybrid.Hit{DocID: uint64(nid), Score: -refDists[nid]})
		}
	}
	if !slices.Equal(gotGraph, refGraph) {
		t.Fatalf("graph-first parity mismatch:\n  got=%v\n  ref=%v", gotGraph, refGraph)
	}
}

func TestMultiModalWarmZeroAllocs(t *testing.T) {
	f := buildMMFixture(t, 2048, 32)
	defer f.close()

	sc := NewMultiModalScratch()
	mv5 := f.masks["5%"]
	mv95 := f.masks["95%"]

	qPre := &MultiModalQuery{
		Dense:  f.query,
		TopK:   10,
		Filter: hybrid.DocFilter{Roaring: &mv5},
	}
	qIVF := &MultiModalQuery{
		Dense:     f.query,
		IVFNProbe: 4,
		TopK:      10,
		Filter:    hybrid.DocFilter{Roaring: &mv95},
	}
	qFuse := &MultiModalQuery{
		Dense:     f.query,
		BM25Query: &f.tsq,
		TopK:      10,
		Filter:    hybrid.DocFilter{Roaring: &mv5},
		Fusion:    hybrid.FusionRRF,
	}
	qGraph := &MultiModalQuery{
		Dense:        f.query,
		TopK:         10,
		Filter:       hybrid.DocFilter{Roaring: &mv95},
		GraphSeeds:   []uint32{1, 13},
		GraphMaxHops: 2,
		GraphDir:     vgraph.DirBoth,
	}
	qPreBit := &MultiModalQuery{
		Dense:  f.query,
		TopK:   10,
		Filter: hybrid.DocFilter{DocBitset: mv5.words},
	}
	checks := []struct {
		name string
		fn   func()
	}{
		{"MeasureRoaringSelectivity", func() { _, _ = MeasureRoaringSelectivity(&mv5, uint64(f.n)) }},
		{"BSIPreFilter->TopKSubsetInto", func() {
			if _, err := f.exec.ExecuteForcedInto(MMPlanBSIPreFilterRaBitQ, qPre, sc); err != nil {
				panic(err)
			}
		}},
		{"BSIPreFilter->TopKBitsetInto", func() {
			if _, err := f.exec.ExecuteForcedInto(MMPlanBSIPreFilterRaBitQ, qPreBit, sc); err != nil {
				panic(err)
			}
		}},
		{"IVFRaBitQExPostFilter", func() {
			if _, err := f.exec.ExecuteForcedInto(MMPlanIVFRaBitQPostFilter, qIVF, sc); err != nil {
				panic(err)
			}
		}},
		{"HybridBP128+RaBitQExFusion", func() {
			if _, err := f.exec.ExecuteForcedInto(MMPlanHybridBP128RaBitQFusion, qFuse, sc); err != nil {
				panic(err)
			}
		}},
		{"GraphFirstExpand", func() {
			if _, err := f.exec.ExecuteForcedInto(MMPlanGraphFirstExpand, qGraph, sc); err != nil {
				panic(err)
			}
		}},
	}
	for _, tc := range checks {
		tc.fn() // warm
		allocs := testing.AllocsPerRun(50, tc.fn)
		if allocs != 0 {
			t.Fatalf("%s allocated %.2f times/run warm, want 0.00", tc.name, allocs)
		}
	}
}

func TestMultiModalPlannerVVR1AndZeroAllocs(t *testing.T) {
	const (
		n   = 512
		dim = 64
	)
	rng := rand.New(rand.NewSource(17))
	vecs := make([]float32, n*dim)
	for i := range vecs {
		vecs[i] = float32(rng.NormFloat64())
	}
	vvr, err := hnsw.BuildVamanaRaBitQ(hnsw.VamanaRaBitQConfig{
		Dim:       dim,
		Metric:    hnsw.MetricCosine,
		Bits:      4,
		MaxDegree: 24,
		LBuild:    48,
	}, vecs)
	if err != nil {
		t.Fatal(err)
	}
	docIDs := make([]uint64, n)
	for i := range n {
		docIDs[i] = uint64(i)*10 + 7
	}
	qVec := vecs[:dim]

	unfiltered := PlanMultiModal(MultiModalQuerySpec{
		CorpusRows:    100000,
		TopK:          10,
		HasVector:     true,
		VectorDim:     dim,
		HasVVR1:       true,
		VVR1MaxDegree: 24,
		VVR1Ef:        64,
	}, DefaultMultiModalCostParams())
	if unfiltered.Strategy != MMPlanVVR1Vamana {
		t.Fatalf("expected MMPlanVVR1Vamana for unfiltered 100k corpus, got %s", unfiltered.Strategy)
	}
	filtered := PlanMultiModal(MultiModalQuerySpec{
		CorpusRows:    100000,
		TopK:          10,
		HasRelFilter:  true,
		RelExactCount: 500,
		HasVector:     true,
		VectorDim:     dim,
		HasVVR1:       true,
		VVR1MaxDegree: 24,
		VVR1Ef:        64,
	}, DefaultMultiModalCostParams())
	if filtered.Strategy != MMPlanBSIPreFilterRaBitQ {
		t.Fatalf("expected MMPlanBSIPreFilterRaBitQ for selective filtered query, got %s", filtered.Strategy)
	}

	exec := MultiModalExecutor{
		VVR1:       vvr,
		VVR1DocIDs: docIDs,
		VVR1Ef:     64,
	}
	sc := NewMultiModalScratch()
	q := &MultiModalQuery{Dense: qVec, TopK: 10}
	hits, plan, err := exec.ExecuteInto(q, sc)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Strategy != MMPlanVVR1Vamana {
		t.Fatalf("ExecuteInto picked %s, want MMPlanVVR1Vamana", plan.Strategy)
	}
	if len(hits) != 10 {
		t.Fatalf("got %d hits, want 10", len(hits))
	}
	if hits[0].DocID != 7 {
		t.Fatalf("expected top hit DocID=7 (self), got %d", hits[0].DocID)
	}
	var directSc hnsw.VamanaRaBitQScratch
	dIDs, dDists, err := vvr.SearchInto(qVec, 10, 64, &directSc, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range hits {
		if hits[i].DocID != docIDs[dIDs[i]] || hits[i].Score != -dDists[i] {
			t.Fatalf("hit %d mismatch: got=%+v want=(%d,%v)", i, hits[i], docIDs[dIDs[i]], -dDists[i])
		}
	}

	execNoMap := MultiModalExecutor{VVR1: vvr, VVR1Ef: 64}
	for range 5 {
		if _, _, err := execNoMap.ExecuteInto(q, sc); err != nil {
			t.Fatal(err)
		}
	}
	if allocs := testing.AllocsPerRun(50, func() {
		if _, _, err := execNoMap.ExecuteInto(q, sc); err != nil {
			t.Fatal(err)
		}
	}); allocs != 0 {
		t.Fatalf("MMPlanVVR1Vamana warm allocs = %.2f, want 0", allocs)
	}
}

func TestMultiModalPoolAndEdgeCases(t *testing.T) {
	sc := AcquireMultiModalScratch()
	sc.Release()

	exec := MultiModalExecutor{}
	if _, _, err := exec.ExecuteInto(nil, sc); err == nil {
		t.Fatal("expected error for nil query")
	}
	if _, _, err := exec.ExecuteInto(&MultiModalQuery{TopK: 0}, sc); err == nil {
		t.Fatal("expected error for TopK=0")
	}
	if _, err := exec.ExecuteForcedInto(MultiModalStrategy(99), &MultiModalQuery{TopK: 1}, sc); err != ErrNoMultiModalEngine {
		t.Fatalf("expected ErrNoMultiModalEngine, got %v", err)
	}
	if s := MultiModalStrategy(99).String(); s != "Unknown" {
		t.Fatalf("unexpected strategy string %q", s)
	}
}

func BenchmarkMultiModalPlanOnly(b *testing.B) {
	params := DefaultMultiModalCostParams()
	spec := MultiModalQuerySpec{
		CorpusRows: 100_000, TopK: 10,
		HasRelFilter: true, RelExactCount: 5_000,
		HasVector: true, VectorDim: 64,
		HasIVF: true, IVFLists: 64, IVFNProbe: 8,
		HasFTS: true, FTSTermCount: 2, FTSMinDF: 2_000, FTSUnionDF: 6_000,
		HasGraph: true, GraphSeedCount: 4, GraphMaxHops: 2, GraphAvgDegree: 3, GraphNodeCount: 100_000,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		_ = PlanMultiModal(spec, params)
	}
}

func BenchmarkMultiModalSelectivityRegimes(b *testing.B) {
	f := buildMMFixture(b, 8192, 32)
	defer f.close()

	sc := NewMultiModalScratch()
	for _, regime := range []string{"0.1%", "1%", "5%", "50%", "95%"} {
		mv := f.masks[regime]
		q := &MultiModalQuery{
			Dense:     f.query,
			IVFNProbe: 4,
			TopK:      10,
			Filter:    hybrid.DocFilter{Roaring: &mv},
		}
		b.Run(fmt.Sprintf("BSIPreFilter/%s", regime), func(b *testing.B) {
			_, _ = f.exec.ExecuteForcedInto(MMPlanBSIPreFilterRaBitQ, q, sc)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := f.exec.ExecuteForcedInto(MMPlanBSIPreFilterRaBitQ, q, sc); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("IVFPostFilter/%s", regime), func(b *testing.B) {
			_, _ = f.exec.ExecuteForcedInto(MMPlanIVFRaBitQPostFilter, q, sc)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				if _, err := f.exec.ExecuteForcedInto(MMPlanIVFRaBitQPostFilter, q, sc); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
