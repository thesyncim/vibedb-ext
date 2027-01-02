package main

import (
	"testing"

	ext "github.com/thesyncim/vibedb-ext"
)

// Score every embedding first, then apply the identical graph predicate.
func (s *search) exhaustive(scores []float64) (id int64, score float64, err error) {
	for i := range scores {
		pos := i * dimensions
		scores[i] = ext.InnerProductF32(s.query[:], s.embeddings[pos:pos+dimensions])
	}
	s.selected, err = s.filter.SelectInto(s.selected[:0], len(scores), s.pairs[:])
	if err != nil {
		return 0, 0, err
	}
	for _, i := range s.selected {
		if id == 0 || scores[i] > score {
			id, score = s.pairs[1].Int64[i], scores[i]
		}
	}
	return id, score, nil
}

func TestShortlist(t *testing.T) {
	s, err := setup()
	if err != nil {
		t.Fatal(err)
	}
	defer s.reader.Close()
	want, score, err := s.exhaustive(make([]float64, candidates))
	if err != nil {
		t.Fatal(err)
	}
	id, got, err := s.best()
	if err != nil || len(s.selected) != candidates/64 || id != want || got != score {
		t.Fatal(id, want, got, score, err)
	}
	for i, row := range s.selected {
		if row != (i+1)*64-1 {
			t.Fatal(i, row)
		}
	}
}

func BenchmarkSearch(b *testing.B) {
	s, err := setup()
	if err != nil {
		b.Fatal(err)
	}
	defer s.reader.Close()
	scores := make([]float64, candidates)
	b.Run("score_all", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := s.exhaustive(scores); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("graph_first", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := s.best(); err != nil {
				b.Fatal(err)
			}
		}
	})
}
