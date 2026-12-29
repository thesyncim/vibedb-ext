package graphfn

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

type stubGraph struct {
	nodes uint32
	path  []uint32
	edges []int64
	cost  int64
}

func (g stubGraph) NodeCount() uint32 { return g.nodes }
func (g stubGraph) Distance(_ context.Context, src, dst uint32) (uint32, bool, error) {
	if src == dst {
		return 0, true, nil
	}
	return 2, true, nil
}
func (g stubGraph) RouteEdge(i int) int64 { return g.edges[i] }
func (g stubGraph) Route(_ context.Context, _ Route) ([]uint32, int64, bool, error) {
	return g.path, g.cost, len(g.path) > 0, nil
}

func TestGraphBindingAndRouteJSON(t *testing.T) {
	g := stubGraph{nodes: 4, path: []uint32{0, 1, 3}, edges: []int64{0, 10, 20}, cost: 7}
	b := &Binding{Reader: NamedGraph{Name: "social", Reader: g}, Context: context.Background()}

	r, err := b.Resolve("graph_node_count", "social", true)
	if err != nil {
		t.Fatal(err)
	}
	n, err := NodeCount(b.Context, r)
	if err != nil || n != 4 {
		t.Fatalf("node count = %d, %v", n, err)
	}
	if _, err := b.Resolve("graph_node_count", "missing", true); !errors.Is(err, ErrUnknownGraph) {
		t.Fatalf("want ErrUnknownGraph, got %v", err)
	}
	out, cost, found, err := AppendRouteJSON(b.Context, r, "graph_path", Route{Src: 0, Dst: 3}, nil, nil)
	if err != nil || !found || cost != 7 || string(out) != "[0,1,3]" {
		t.Fatalf("path = %q cost=%d found=%v err=%v", string(out), cost, found, err)
	}
	out, _, found, err = AppendRouteJSON(b.Context, r, "graph_edges", Route{Src: 0, Dst: 3, Edges: true}, nil, nil)
	if err != nil || !found || string(out) != "[10,20]" {
		t.Fatalf("edges = %q found=%v err=%v", string(out), found, err)
	}
}

func ExampleAppendRouteJSON() {
	g := stubGraph{nodes: 3, path: []uint32{0, 2}, edges: []int64{0, 9}, cost: 5}
	out, _, _, err := AppendRouteJSON(context.Background(), g, "graph_path", Route{Src: 0, Dst: 2}, nil, nil)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	// Output: [0,2]
}
