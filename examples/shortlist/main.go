// Run with go run ./examples/shortlist.
package main

import (
	"fmt"
	"log"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/plan"
	vg "github.com/thesyncim/vibegraph"
)

const (
	candidates = 1 << 14
	dimensions = 256
)

// One query row is broadcast against all candidates. Workspace is owned by
// one search worker. The immutable reader can be shared across workers.
type search struct {
	reader     *vg.Reader
	filter     *plan.Program
	pairs      [2]ext.BatchColumn
	selected   []int
	embeddings []float32
	query      [dimensions]float32
}

func (s *search) best() (id int64, score float64, err error) {
	s.selected, err = s.filter.SelectInto(s.selected[:0], len(s.pairs[1].Int64), s.pairs[:])
	if err != nil {
		return 0, 0, err
	}
	// A selection vector lets downstream kernels visit just the survivors.
	// Neither an embedding gather nor a dense score array is necessary.
	for _, row := range s.selected {
		pos := row * dimensions
		v := ext.InnerProductF32(s.query[:], s.embeddings[pos:pos+dimensions])
		if id == 0 || v > score {
			id, score = s.pairs[1].Int64[row], v
		}
	}
	return id, score, nil
}

func setup() (*search, error) {
	s := &search{selected: make([]int, 0, candidates), embeddings: make([]float32, candidates*dimensions)}
	s.pairs[0] = ext.BatchColumn{Kind: ext.KindInt64, Int64: []int64{0}, Broadcast: true}
	s.pairs[1] = ext.BatchColumn{Kind: ext.KindInt64, Int64: make([]int64, candidates)}
	// 64 audiences follow disjoint groups of creators. The query account and
	// every 64th creator have audience zero in common.
	b := vg.NewBuilder(1)
	for range candidates + 1 + 64 {
		if _, err := b.AddNode(vg.NodeMeta{}); err != nil {
			return nil, err
		}
	}
	for id := 0; id <= candidates; id++ {
		src := uint32(candidates + 1 + id%64)
		if err := b.AddEdge(src, vg.CSREdge{Target: uint32(id), Span: vg.InvalidSpanID}); err != nil {
			return nil, err
		}
	}
	// Deterministic embeddings keep the example and its reference reproducible.
	for j := range s.query {
		s.query[j] = float32(j%7+1) / dimensions
	}
	for i := range candidates {
		s.pairs[1].Int64[i] = int64(i + 1)
		for j := range dimensions {
			s.embeddings[i*dimensions+j] = float32(((i+37)*(j+53))%10007) / 10007
		}
	}
	image, err := b.SealBytes()
	if err != nil {
		return nil, err
	}
	p, err := plan.ShareFollower("creators")
	if err != nil {
		return nil, err
	}
	s.reader, err = vg.OpenBytes(image)
	if err != nil {
		return nil, err
	}
	s.filter, err = p.BindGraph(s.reader)
	if err != nil {
		s.reader.Close()
		return nil, err
	}
	return s, nil
}

func main() {
	s, err := setup()
	if err != nil {
		log.Fatal(err)
	}
	defer s.reader.Close()
	id, score, err := s.best()
	if err != nil {
		log.Print(err)
		return
	}
	fmt.Printf("%d creators → %d graph matches → %d vector scores\n", candidates, len(s.selected), len(s.selected))
	fmt.Printf("Top creator %d   score %.6f   skipped %.2f%% of dot products\n", id, score, 100*(1-float64(len(s.selected))/candidates))
}
