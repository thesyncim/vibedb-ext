package plan

import (
	ext "github.com/thesyncim/vibedb-ext"
	jit "github.com/thesyncim/vibeexpr"
)

func (p *Program) eval(in *jit.EvalInput) error {
	var res jit.EvalResult
	if p.cache != nil {
		return p.cache.EvalVerified(p.ir, in, &res)
	}
	return jit.EvalInterpreted(&p.ir.Program, in, &res)
}

func (p *Program) EvalInto(dst []byte, args []ext.Arg) ([]byte, ext.Kind, bool, error) {
	if len(args) != p.Arity() || len(args) == 0 {
		return dst, ext.KindNull, false, ErrInput
	}
	if a := p.affine; a != nil {
		sum := a.bias
		for i := range args {
			if args[i].Kind == ext.KindNull {
				return dst, ext.KindNull, true, nil
			}
			if args[i].Kind != ext.KindInt64 {
				return dst, ext.KindNull, false, ErrInput
			}
			sum += a.weight[i] * args[i].Int64
		}
		return ext.AppendInt64(dst, sum), ext.KindInt64, false, nil
	}
	for i := range args {
		if args[i].IsNull() {
			return dst, ext.KindNull, true, nil
		}
		if args[i].Kind != p.InputKind(i) {
			return dst, ext.KindNull, false, ErrInput
		}
	}
	if p.graph != "" {
		return p.evalSealed(dst, args)
	}
	return p.evalOne(dst, args)
}

func (p *Program) evalOne(dst []byte, args []ext.Arg) ([]byte, ext.Kind, bool, error) {
	in := jit.EvalInput{RowCount: 1}
	var ints [jit.MaxCols]int64
	var floats [jit.MaxCols]float64
	for i := range args {
		a := &args[i]
		if a.Kind == ext.KindInt64 {
			ints[i] = a.Int64
			in.Cols[i] = ints[i : i+1]
		} else {
			floats[i] = a.Float
			in.F64Cols[i] = floats[i : i+1]
		}
	}
	var iv [1]int64
	var fv [1]float64
	if p.result == ext.KindInt64 {
		in.OutI64 = iv[:]
	} else {
		in.OutF64 = fv[:]
	}
	if err := p.eval(&in); err != nil {
		return dst, ext.KindNull, false, err
	}
	if p.result == ext.KindInt64 {
		return ext.AppendInt64(dst, iv[0]), p.result, false, nil
	}
	return ext.AppendFloat64(dst, fv[0]), p.result, false, nil
}

// EvalBatch borrows dense input columns directly. A NULL overlay is independent
// of their values because every supported projection is pure and strict.
func (p *Program) EvalBatch(rows int, cols []ext.BatchColumn, out *ext.BatchOutput) error {
	if rows < 0 || out == nil || len(cols) == 0 || len(cols) != p.Arity() {
		return ErrInput
	}
	broadcast := false
	for i := range cols {
		c := &cols[i]
		broadcast = broadcast || c.Broadcast
		if !c.ValidFor(p.InputKind(i), rows) {
			return ErrInput
		}
	}
	switch p.result {
	case ext.KindInt64:
		out.ResetInt64(rows)
	case ext.KindFloat64:
		out.ResetFloat64(rows)
	case ext.KindBool:
		out.ResetBool(rows)
	}
	if rows == 0 {
		return nil
	}
	if p.graph != "" {
		_, err := p.scanGraph(rows, cols, out, nil)
		return err
	}
	for j := range cols {
		c := &cols[j]
		if len(c.Nulls) == 0 {
			continue
		}
		if c.Broadcast {
			if c.Nulls[0] {
				for i := range rows {
					out.Nulls[i] = true
				}
				return nil
			}
			continue
		}
		for i, v := range c.Nulls[:rows] {
			if v {
				out.Nulls[i] = true
			}
		}
	}
	if p.affine != nil && p.affine.project(cols, out.Int64) {
		return nil
	}
	if broadcast {
		return p.broadcast(rows, cols, out)
	}
	return p.evalDense(rows, cols, out)
}

func (p *Program) evalDense(rows int, cols []ext.BatchColumn, out *ext.BatchOutput) error {
	in := jit.EvalInput{RowCount: rows}
	for i := range cols {
		c := &cols[i]
		if c.Kind == ext.KindInt64 {
			in.Cols[i] = c.Int64[:rows]
		} else {
			in.F64Cols[i] = c.Float64[:rows]
		}
	}
	if p.result == ext.KindInt64 {
		in.OutI64 = out.Int64
	} else {
		in.OutF64 = out.Float64
	}
	return p.eval(&in)
}

// Bound the stack independently of row count. The dense path never touches
// this scratch space.
func (p *Program) broadcast(rows int, cols []ext.BatchColumn, out *ext.BatchOutput) error {
	const size = 32
	var ints [jit.MaxCols][size]int64
	var floats [jit.MaxCols][size]float64
	var in jit.EvalInput
	for i := range cols {
		c := &cols[i]
		if !c.Broadcast {
			continue
		}
		if c.Kind == ext.KindInt64 {
			for j := range size {
				ints[i][j] = c.Int64[0]
			}
			in.Cols[i] = ints[i][:]
		} else {
			for j := range size {
				floats[i][j] = c.Float64[0]
			}
			in.F64Cols[i] = floats[i][:]
		}
	}
	for start := 0; start < rows; start += size {
		end := min(rows, start+size)
		in.RowCount = end - start
		for i := range cols {
			c := &cols[i]
			if c.Broadcast {
				continue
			}
			if c.Kind == ext.KindInt64 {
				in.Cols[i] = c.Int64[start:end]
			} else {
				in.F64Cols[i] = c.Float64[start:end]
			}
		}
		if p.result == ext.KindInt64 {
			in.OutI64 = out.Int64[start:end]
		} else {
			in.OutF64 = out.Float64[start:end]
		}
		if err := p.eval(&in); err != nil {
			return err
		}
	}
	return nil
}
