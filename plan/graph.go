package plan

import (
	"context"
	"errors"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/graphfn"
	vg "github.com/thesyncim/vibegraph"
)

// CommonFollowers counts distinct sources shared by two incoming rows.
func CommonFollowers(graph string) (*Program, error) { return Parse("in.count:" + graph) }

// ShareFollower stops at the first shared source.
func ShareFollower(graph string) (*Program, error) { return Parse("in.any:" + graph) }

// IncomingReader is the session's authorized view, including transaction-local
// writes. A Program never retains the reader or the statement context.
type IncomingReader interface {
	CommonIncoming(ctx context.Context, a, b uint32, first bool) (int64, error)
}

// EvalGraph resolves the graph in the executing session on every invocation.
func (p *Program) EvalGraph(binding *graphfn.Binding, name string, dst []byte, args []ext.Arg) ([]byte, ext.Kind, bool, error) {
	if p.graph == "" || len(args) != 2 {
		return dst, ext.KindNull, false, ErrInput
	}
	if args[0].IsNull() || args[1].IsNull() {
		return dst, ext.KindNull, true, nil
	}
	if args[0].Kind != ext.KindInt64 || args[1].Kind != ext.KindInt64 {
		return dst, ext.KindNull, false, ErrInput
	}
	x, y := args[0].Int64, args[1].Int64
	if uint64(x) > 1<<32-1 || uint64(y) > 1<<32-1 {
		return dst, ext.KindNull, false, graphfn.ErrGraphNumericRange
	}
	r, err := binding.Resolve(name, p.graph, true)
	if err != nil {
		return dst, ext.KindNull, false, err
	}
	live, ok := r.(IncomingReader)
	if !ok {
		return dst, ext.KindNull, false, graphfn.ErrGraphType
	}
	v, err := live.CommonIncoming(binding.Context, uint32(x), uint32(y), p.result == ext.KindBool)
	if err != nil {
		return dst, ext.KindNull, false, err
	}
	return p.appendCount(dst, v)
}

var ErrGraphClosed = errors.New("plan: missing or closed graph reader")

// BindGraph borrows an immutable, sealed VibeGraph reader. IDs are ordinals
// in this reader's generation. SQL catalog plans instead use EvalGraph.
func (p Program) BindGraph(r *vg.Reader) (*Program, error) {
	if p.graph == "" || r == nil || !r.Pin() {
		return nil, ErrGraphClosed
	}
	defer r.Unpin()
	// Incoming adjacency is ordered by original source in sealed images.
	// Verify once so an arbitrary reader can never cause a silent undercount.
	for i := range r.NodeCount() {
		row := r.RawInEdges(i)
		for j := range row {
			if row[j].Target >= r.NodeCount() || j > 0 && row[j].Target < row[j-1].Target {
				return nil, ErrInput
			}
		}
	}
	p.reader = r
	return &p, nil
}

func (p *Program) appendCount(dst []byte, v int64) ([]byte, ext.Kind, bool, error) {
	if p.result == ext.KindBool {
		return ext.AppendBool(dst, v != 0), p.result, false, nil
	}
	return ext.AppendInt64(dst, v), p.result, false, nil
}

func (p *Program) evalSealed(dst []byte, args []ext.Arg) ([]byte, ext.Kind, bool, error) {
	r := p.reader
	if r == nil || !r.Pin() {
		return dst, ext.KindNull, false, ErrGraphClosed
	}
	defer r.Unpin()
	x, y, n := args[0].Int64, args[1].Int64, uint64(r.NodeCount())
	if uint64(x) >= n || uint64(y) >= n {
		return dst, ext.KindNull, false, ErrInput
	}
	return p.appendCount(dst, CommonSorted(r.RawInEdges(uint32(x)), r.RawInEdges(uint32(y)), p.result == ext.KindBool))
}

// SelectInto appends matching row indexes to dst for a bound ShareFollower
// plan. NULL pairs are skipped. No boolean vector or neighbor set is built.
// Reserve room for rows indexes to keep even an all-match batch allocation free.
func (p *Program) SelectInto(dst []int, rows int, cols []ext.BatchColumn) ([]int, error) {
	if p.result != ext.KindBool || len(cols) != 2 || !cols[0].ValidFor(ext.KindInt64, rows) || !cols[1].ValidFor(ext.KindInt64, rows) {
		return dst, ErrInput
	}
	return p.scanGraph(rows, cols, nil, dst)
}

// The same merge drives a projection and a selection vector. A single pin
// protects every adjacency view for the full batch.
func (p *Program) scanGraph(rows int, cols []ext.BatchColumn, out *ext.BatchOutput, dst []int) ([]int, error) {
	r := p.reader
	if r == nil || !r.Pin() {
		return dst, ErrGraphClosed
	}
	defer r.Unpin()
	a, b := &cols[0], &cols[1]
	n := uint64(r.NodeCount())
	first := p.result == ext.KindBool
	start := len(dst)
	for i := range rows {
		l, h := i, i
		if a.Broadcast {
			l = 0
		}
		if b.Broadcast {
			h = 0
		}
		if a.IsNull(l) || b.IsNull(h) {
			if out != nil {
				out.Nulls[i] = true
			}
			continue
		}
		x, y := a.Int64[l], b.Int64[h]
		if uint64(x) >= n || uint64(y) >= n {
			return dst[:start], ErrInput
		}
		v := CommonSorted(r.RawInEdges(uint32(x)), r.RawInEdges(uint32(y)), first)
		switch {
		case out == nil:
			if v != 0 {
				dst = append(dst, i)
			}
		case first:
			out.Bool[i] = v != 0
		default:
			out.Int64[i] = v
		}
	}
	return dst, nil
}

func target[T uint32 | vg.CSREdge](v T) uint32 {
	if e, ok := any(v).(vg.CSREdge); ok {
		return e.Target
	}
	return any(v).(uint32)
}

// CommonSorted merges ordered incoming rows without building an intermediate
// set. Parallel edges contribute once. With first, the answer is zero or one.
func CommonSorted[T uint32 | vg.CSREdge](a, b []T, first bool) int64 {
	var count int64
	var prev uint32
	for i, j := 0, 0; i < len(a) && j < len(b); {
		x, y := target(a[i]), target(b[j])
		switch {
		case x < y:
			i++
		case y < x:
			j++
		default:
			if first {
				return 1
			}
			if count == 0 || x != prev {
				count++
				prev = x
			}
			i++
			j++
		}
	}
	return count
}
