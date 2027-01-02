package plan

import (
	ext "github.com/thesyncim/vibedb-ext"
	jit "github.com/thesyncim/vibeexpr"
)

// Integer add, subtract, negate and multiply wrap modulo 2^64. Their affine
// subset can be reassociated exactly, even with repeated nodes or overflow.
// Never reassociate floating-point nodes or a product of two varying values.
type affine struct {
	bias   int64
	weight [jit.MaxCols]int64
}

func lowerAffine(p *jit.Program) *affine {
	if p.Sink != jit.SinkProjectI64 {
		return nil
	}
	var forms [jit.MaxOps]affine
	var variable [jit.MaxOps]bool
	for i, n := range p.Nodes {
		dst := &forms[i]
		switch n.Op {
		case jit.OpColRef:
			dst.weight[n.Col] = 1
			variable[i] = true
		case jit.OpConstI64:
			dst.bias = n.Imm
		case jit.OpAdd, jit.OpSub:
			a, b := &forms[n.A], &forms[n.B]
			sign := int64(1)
			if n.Op == jit.OpSub {
				sign = -1
			}
			dst.bias = a.bias + sign*b.bias
			for j := range p.NumCols {
				dst.weight[j] = a.weight[j] + sign*b.weight[j]
			}
			variable[i] = variable[n.A] || variable[n.B]
		case jit.OpNeg, jit.OpMul:
			x, k := n.A, int64(-1)
			if n.Op == jit.OpMul {
				if !variable[n.B] {
					k = forms[n.B].bias
				} else if !variable[n.A] {
					x, k = n.B, forms[n.A].bias
				} else {
					return nil
				}
			}
			dst.bias = k * forms[x].bias
			for j := range p.NumCols {
				dst.weight[j] = k * forms[x].weight[j]
			}
			variable[i] = variable[x]
		default:
			return nil
		}
	}
	result := forms[p.ValueNode]
	return &result
}

// Fold broadcast operands once per batch. Ignore zero coefficients only
// after the caller has propagated strict NULLs from every argument.
func (a *affine) project(cols []ext.BatchColumn, dst []int64) bool {
	bias := a.bias
	var x, y []int64
	var k, l int64
	for i := range cols {
		c := &cols[i]
		w := a.weight[i]
		switch {
		case w == 0:
			continue
		case c.Broadcast:
			bias += w * c.Int64[0]
		case x == nil:
			x, k = c.Int64[:len(dst)], w
		case y == nil:
			y, l = c.Int64[:len(dst)], w
		default:
			return false
		}
	}
	switch {
	case x == nil:
		for i := range dst {
			dst[i] = bias
		}
	case y == nil:
		for i, v := range x {
			dst[i] = k*v + bias
		}
	default:
		for i, v := range x {
			dst[i] = k*v + l*y[i] + bias
		}
	}
	return true
}
