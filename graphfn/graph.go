package graphfn

import (
	"context"
	"errors"
	"fmt"
	"strconv"
)

// Route describes a single shortest-path or weighted-route query over a graph.
type Route struct {
	Src, Dst              uint32
	Edges                 bool
	Weight, Filter, Value string
}

var (
	// ErrUnknownGraph reports that a graph name is absent from the bound catalog.
	ErrUnknownGraph = errors.New("unknown graph")
	// ErrGraphType reports an invalid graph argument or missing graph binding.
	ErrGraphType = errors.New("graph type error")
	// ErrGraphNumericRange reports a node ID outside uint32.
	ErrGraphNumericRange = errors.New("graph node ID outside uint32")
)

// Reader is implemented by graph distance readers. Providers must be safe for
// concurrent reads and keep the same generation for the entire query.
type Reader interface {
	NodeCount() uint32
	Distance(context.Context, uint32, uint32) (uint32, bool, error)
}

// Catalog resolves a literal graph name within the current session.
type Catalog interface {
	LookupGraph(context.Context, string) (Reader, error)
}

// LiveRouteReader is the optional extension implemented by live table graphs.
type LiveRouteReader interface {
	Reader
	RouteEdge(int) int64
	Route(context.Context, Route) ([]uint32, int64, bool, error)
}

// NamedGraph grants access to one immutable graph by name and as the default.
type NamedGraph struct {
	Name string
	Reader
}

func (g NamedGraph) LookupGraph(_ context.Context, name string) (Reader, error) {
	if name == g.Name {
		return g.Reader, nil
	}
	return nil, nil
}

// Binding borrows a graph reader, optional catalog, and statement context.
type Binding struct {
	Reader  Reader
	Catalog Catalog
	Context context.Context
}

// Resolve selects either the default reader or the named graph from b.
func (b *Binding) Resolve(funcName, graphName string, named bool) (Reader, error) {
	if b == nil || b.Context == nil {
		return nil, fmt.Errorf("%w: %s requires a bound graph", ErrGraphType, funcName)
	}
	reader := b.Reader
	if named {
		reader = nil
		var err error
		if b.Catalog != nil {
			reader, err = b.Catalog.LookupGraph(b.Context, graphName)
		}
		if err == nil && reader == nil {
			if cat, ok := b.Reader.(Catalog); ok {
				reader, err = cat.LookupGraph(b.Context, graphName)
			}
		}
		if err != nil {
			return nil, err
		}
		if reader == nil {
			return nil, fmt.Errorf("%w: %w %q", ErrGraphType, ErrUnknownGraph, graphName)
		}
	}
	if reader == nil {
		return nil, fmt.Errorf("%w: %s requires a bound graph", ErrGraphType, funcName)
	}
	return reader, nil
}

// NodeCount evaluates graph_node_count against reader, preferring
// NodeCountContext when implemented.
func NodeCount(ctx context.Context, reader Reader) (uint32, error) {
	if reader == nil {
		return 0, fmt.Errorf("%w: graph_node_count requires a bound graph", ErrGraphType)
	}
	if live, ok := reader.(interface {
		NodeCountContext(context.Context) (uint32, error)
	}); ok {
		return live.NodeCountContext(ctx)
	}
	return reader.NodeCount(), nil
}

// AppendRouteJSON evaluates graph_path, graph_edges, or graph_cost and appends
// the JSON array (for path/edges) to dst.
func AppendRouteJSON(
	ctx context.Context,
	reader Reader,
	mode string,
	q Route,
	dst []byte,
	reserve func(int64) error,
) (out []byte, cost int64, found bool, err error) {
	live, ok := reader.(LiveRouteReader)
	if !ok {
		return dst, 0, false, fmt.Errorf("%w: %s requires a live table graph", ErrGraphType, mode)
	}
	path, cost, found, err := live.Route(ctx, q)
	if err != nil || !found {
		return dst, 0, found, err
	}
	if mode == "graph_cost" {
		return dst, cost, true, nil
	}
	width := int64(11)
	if mode == "graph_edges" {
		width = 21
	}
	if reserve != nil {
		if err := reserve(width*int64(len(path)) + 1); err != nil {
			return dst, 0, false, err
		}
	}
	dst = append(dst, '[')
	if mode == "graph_edges" {
		for i := 1; i < len(path); i++ {
			if i > 1 {
				dst = append(dst, ',')
			}
			dst = strconv.AppendInt(dst, live.RouteEdge(i), 10)
		}
	} else {
		for i, id := range path {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = strconv.AppendUint(dst, uint64(id), 10)
		}
	}
	dst = append(dst, ']')
	return dst, cost, true, nil
}
