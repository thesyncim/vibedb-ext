// Package plan builds portable SQL functions using the same verified expression
// IR and column buffers as VibeDB. Programs are immutable and can be shared.
// A plan contains data only. Go callbacks run at construction, never at load.
package plan

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	ext "github.com/thesyncim/vibedb-ext"
	jit "github.com/thesyncim/vibeexpr"
	vg "github.com/thesyncim/vibegraph"
)

const maxSource = 8192

var (
	ErrInvalid = errors.New("plan: invalid definition")
	ErrInput   = errors.New("plan: incompatible input")
)

// Program owns its verified nodes. Cache and graph bindings are borrowed.
type Program struct {
	affine *affine
	source string
	ir     *jit.VerifiedProgram
	cache  *jit.CodeCache
	graph  string
	reader *vg.Reader
	result ext.Kind
}

// Project freezes a numeric projection. Borrowed builder nodes can be reused
// as soon as Project returns. All arguments participate in strict NULL handling.
func Project(p jit.Program) (*Program, error) {
	if p.ColRangeMask != 0 {
		return nil, ErrInvalid
	}
	data, err := jit.EncodeIRFrame(nil, &p)
	if err != nil {
		return nil, err
	}
	return Parse(base64.RawStdEncoding.EncodeToString(data))
}

// Parse verifies the complete SQL body before it can enter a catalog. User
// plans cannot name host addresses, provide optimizer assumptions, read
// side tables, consume runtime parameters, filter rows or change cardinality.
func Parse(source string) (*Program, error) {
	if len(source) == 0 || len(source) > maxSource {
		return nil, ErrInvalid
	}
	// The parser may have borrowed the source from a much larger SQL buffer.
	source = strings.Clone(source)
	if op, name, ok := strings.Cut(source, ":"); ok {
		if !ValidName(name) {
			return nil, ErrInvalid
		}
		p := &Program{source: source, graph: name}
		switch op {
		case "in.count":
			p.result = ext.KindInt64
		case "in.any":
			p.result = ext.KindBool
		default:
			return nil, ErrInvalid
		}
		return p, nil
	}
	raw, err := base64.RawStdEncoding.Strict().DecodeString(source)
	if err != nil || base64.RawStdEncoding.EncodedLen(len(raw)) != len(source) {
		return nil, ErrInvalid
	}
	v, err := jit.DecodeIRFrameAllInto(raw, make([]jit.Node, jit.MaxOps), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	q := &v.Program
	if q.NumCols < 1 || q.FilterNode != -1 || q.FloatMode != jit.FloatStrict || len(q.Aggs) > 0 || v.UsedCol != uint32(1<<q.NumCols-1) {
		return nil, ErrInvalid
	}
	p := &Program{source: source, ir: &v}
	switch q.Sink {
	case jit.SinkProjectI64:
		p.result = ext.KindInt64
	case jit.SinkProjectF64:
		p.result = ext.KindFloat64
	default:
		return nil, ErrInvalid
	}
	for _, n := range q.Nodes {
		switch n.Op {
		case jit.OpColRef:
			if v.F64ColMask&(1<<n.Col) != 0 {
				return nil, ErrInvalid
			}
		case jit.OpConstI64, jit.OpAdd, jit.OpSub, jit.OpMul, jit.OpNeg, jit.OpAbs,
			jit.OpMin2, jit.OpMax2, jit.OpDivConst, jit.OpModConst,
			jit.OpEq, jit.OpNe, jit.OpLt, jit.OpLe, jit.OpGt, jit.OpGe, jit.OpBetween,
			jit.OpAnd, jit.OpOr, jit.OpNot, jit.OpSelect, jit.OpI64ToF64,
			jit.OpF64ColRef, jit.OpF64Const, jit.OpF64Add, jit.OpF64Sub, jit.OpF64Mul, jit.OpF64Div,
			jit.OpF64Neg, jit.OpF64Abs, jit.OpF64Min2, jit.OpF64Max2, jit.OpF64Sqrt,
			jit.OpF64Eq, jit.OpF64Ne, jit.OpF64Lt, jit.OpF64Le, jit.OpF64Gt, jit.OpF64Ge,
			jit.OpF64Between, jit.OpF64Select:
		default:
			return nil, fmt.Errorf("%w: unsupported operation %v", ErrInvalid, n.Op)
		}
	}
	p.affine = lowerAffine(q)
	return p, nil
}

// Bind warms the shared database code cache. Without a cache the portable
// evaluator executes the same verified nodes. Close the cache after last use.
func (p Program) Bind(cache *jit.CodeCache) (*Program, error) {
	if p.ir == nil || cache == nil {
		return nil, ErrInvalid
	}
	if p.affine != nil && p.Arity() <= 2 {
		return &p, nil
	}
	cp, err := cache.Compile(&p.ir.Program)
	if err != nil {
		return nil, err
	}
	cp.Release()
	p.cache = cache
	return &p, nil
}

func (p *Program) Source() string       { return p.source }
func (p *Program) GraphName() string    { return p.graph }
func (p *Program) Strict() bool         { return true }
func (p *Program) ReturnKind() ext.Kind { return p.result }
func (p *Program) Arity() int {
	if p.ir != nil {
		return p.ir.Program.NumCols
	}
	if p.graph != "" {
		return 2
	}
	return 0
}
func (p *Program) InputKind(i int) ext.Kind {
	if i < 0 || i >= p.Arity() {
		return ext.KindNull
	}
	if p.ir != nil && p.ir.F64ColMask&(1<<i) != 0 {
		return ext.KindFloat64
	}
	return ext.KindInt64
}

// ValidName reports whether a plan name can be embedded as a bare identifier.
func ValidName(s string) bool {
	if len(s) == 0 || len(s) > 63 {
		return false
	}
	for i, c := range s {
		if c != '_' && (c < 'a' || c > 'z') && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// SQL emits a complete CREATE FUNCTION with a signature derived from the IR.
func (p *Program) SQL(name string, replace bool) (string, error) {
	if !ValidName(name) || p.Arity() == 0 {
		return "", ErrInvalid
	}
	types := [...]string{ext.KindInt64: "BIGINT", ext.KindFloat64: "DOUBLE PRECISION", ext.KindBool: "BOOLEAN"}
	var b strings.Builder
	b.WriteString("CREATE ")
	if replace {
		b.WriteString("OR REPLACE ")
	}
	b.WriteString("FUNCTION ")
	b.WriteString(name)
	b.WriteByte('(')
	for i := range p.Arity() {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(types[p.InputKind(i)])
	}
	b.WriteString(") RETURNS ")
	b.WriteString(types[p.result])
	b.WriteString(" LANGUAGE plan STRICT AS '")
	b.WriteString(p.source)
	b.WriteByte('\'')
	return b.String(), nil
}

// AddTo registers the scalar and vector entry points with one signature.
// Graph kernels installed this way must be bound to an immutable reader.
func (p *Program) AddTo(e *ext.Extension, name string) error {
	if e == nil || !ValidName(name) || p.Arity() == 0 || (p.graph != "" && p.reader == nil) {
		return ErrInvalid
	}
	vol := ext.VolatilityImmutable
	if p.graph != "" {
		vol = ext.VolatilityStable
	}
	e.AddKernel(name, p, vol)
	return nil
}
