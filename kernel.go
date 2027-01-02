package ext

import (
	"errors"
	"math"
)

// Kernel is a single schema shared by SQL, scalar calls and direct column
// execution. EvalBatch must implement the same NULL behavior as EvalInto.
type Kernel interface {
	ScalarFunc
	BatchFunc
	Arity() int
	InputKind(i int) Kind
	ReturnKind() Kind
	Strict() bool
}

// AddKernel exports both entry points. Registration happens before publishing
// the descriptor to a registry.
func (e *Extension) AddKernel(name string, k Kernel, volatility Volatility) {
	n := k.Arity()
	e.ScalarFuncs = append(e.ScalarFuncs, ScalarFuncDef{Name: name, MinArgs: n, MaxArgs: n, ReturnKind: k.ReturnKind(), Strict: k.Strict(), Volatility: volatility, Func: k})
	e.BatchFuncs = append(e.BatchFuncs, BatchFuncDef{Name: name, MinArgs: n, MaxArgs: n, ReturnKind: k.ReturnKind(), Func: k})
}

// ValidFor checks a borrowed column before slicing it. Broadcast columns
// carry one value and optionally one NULL flag. Empty batches need no data.
func (c *BatchColumn) ValidFor(kind Kind, n int) bool {
	if n < 0 || c.Kind != kind {
		return false
	}
	if n == 0 {
		return true
	}
	if c.Broadcast {
		n = 1
	}
	if len(c.Nulls) != 0 && len(c.Nulls) < n {
		return false
	}
	switch kind {
	case KindInt64:
		return len(c.Int64) >= n
	case KindFloat64:
		return len(c.Float64) >= n
	case KindBool:
		return len(c.Bool) >= n
	case KindVector32:
		return c.Dims > 0 && len(c.Float32)/c.Dims >= n
	case KindVector64:
		return c.Dims > 0 && len(c.Float64)/c.Dims >= n
	case KindText, KindBytes, KindUUID:
		if c.Broadcast && len(c.Offsets) == 0 {
			return true
		}
		if len(c.Offsets) <= n {
			return false
		}
		var prev int32
		for _, v := range c.Offsets[:n+1] {
			if v < prev || int(v) > len(c.Bytes) {
				return false
			}
			prev = v
		}
		return true
	}
	return false
}

var errKernelInput = errors.New("invalid extension kernel input")

type strictKernel struct {
	inputs []Kind
	result Kind
	scalar func([]byte, []Arg) ([]byte, error)
	batch  func(int, []BatchColumn, *BatchOutput) error
}

func (k *strictKernel) Arity() int { return len(k.inputs) }
func (k *strictKernel) InputKind(i int) Kind {
	if i < 0 || i >= len(k.inputs) {
		return KindNull
	}
	return k.inputs[i]
}
func (k *strictKernel) ReturnKind() Kind { return k.result }
func (k *strictKernel) Strict() bool     { return true }

func (k *strictKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != len(k.inputs) {
		return dst, KindNull, false, errKernelInput
	}
	for i, typ := range k.inputs {
		if args[i].IsNull() {
			return dst, k.result, true, nil
		}
		if args[i].Kind != typ && !(typ == KindVector32 && (args[i].Kind == KindText || args[i].Kind == KindBytes)) {
			return dst, KindNull, false, errKernelInput
		}
	}
	buf, err := k.scalar(dst, args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return buf, k.result, false, nil
}

func (k *strictKernel) EvalBatch(n int, cols []BatchColumn, out *BatchOutput) error {
	if n < 0 || out == nil || len(cols) != len(k.inputs) {
		return errKernelInput
	}
	for i, typ := range k.inputs {
		if !cols[i].ValidFor(typ, n) {
			return errKernelInput
		}
	}
	return k.batch(n, cols, out)
}

// Int64Kernel keeps logical Go domains distinct while borrowing the SQL
// BIGINT columns in place. The callback must be pure and concurrency-safe.
func Int64Kernel[I, O ~int64](fn func(I) O) Kernel {
	return &strictKernel{[]Kind{KindInt64}, KindInt64,
		func(dst []byte, a []Arg) ([]byte, error) { return AppendInt64(dst, int64(fn(I(a[0].Int64)))), nil },
		func(n int, in []BatchColumn, out *BatchOutput) error {
			v := out.ResetInt64(n)
			c := &in[0]
			for i := range n {
				j := c.index(i)
				if c.IsNull(j) {
					out.Nulls[i] = true
					continue
				}
				v[i] = int64(fn(I(c.Int64[j])))
			}
			return nil
		}}
}

// Int64PairKernel zips two BIGINT columns without boxing either input.
func Int64PairKernel[A, B, O ~int64](fn func(A, B) O) Kernel {
	return &strictKernel{[]Kind{KindInt64, KindInt64}, KindInt64,
		func(dst []byte, a []Arg) ([]byte, error) {
			return AppendInt64(dst, int64(fn(A(a[0].Int64), B(a[1].Int64)))), nil
		},
		func(n int, in []BatchColumn, out *BatchOutput) error {
			v := out.ResetInt64(n)
			a, b := &in[0], &in[1]
			for i := range n {
				l, r := a.index(i), b.index(i)
				if a.IsNull(l) || b.IsNull(r) {
					out.Nulls[i] = true
					continue
				}
				v[i] = int64(fn(A(a.Int64[l]), B(b.Int64[r])))
			}
			return nil
		}}
}

func (c *BatchColumn) index(i int) int {
	if c.Broadcast {
		return 0
	}
	return i
}

// Float64Kernel maps one DOUBLE PRECISION column.
func Float64Kernel[I, O ~float64](fn func(I) O) Kernel {
	return &strictKernel{[]Kind{KindFloat64}, KindFloat64,
		func(dst []byte, a []Arg) ([]byte, error) { return AppendFloat64(dst, float64(fn(I(a[0].Float)))), nil },
		func(n int, in []BatchColumn, out *BatchOutput) error {
			v := out.ResetFloat64(n)
			c := &in[0]
			for i := range n {
				j := c.index(i)
				if c.IsNull(j) {
					out.Nulls[i] = true
					continue
				}
				v[i] = float64(fn(I(c.Float64[j])))
			}
			return nil
		}}
}

// TextKernel appends a result directly into the caller's scalar or column
// arena. The callback may only append to dst and must not retain either slice.
func TextKernel(fn func(dst, input []byte) ([]byte, error)) Kernel {
	return &strictKernel{[]Kind{KindText}, KindText,
		func(dst []byte, a []Arg) ([]byte, error) { return fn(dst, a[0].Bytes) },
		func(n int, in []BatchColumn, out *BatchOutput) error {
			c := &in[0]
			out.ResetBytes(KindText, n, len(c.Bytes))
			for i := range n {
				if c.IsNull(c.index(i)) {
					out.Nulls[i] = true
				} else {
					b, err := fn(out.Bytes, c.BytesAt(i))
					if err != nil {
						return err
					}
					if len(b) < len(out.Bytes) || len(b) > math.MaxInt32 {
						return errKernelInput
					}
					out.Bytes = b
				}
				out.Offsets[i+1] = int32(len(out.Bytes))
			}
			return nil
		}}
}

// TextPredicate tests borrowed text without constructing Go strings.
func TextPredicate(fn func([]byte) bool) Kernel {
	return &strictKernel{[]Kind{KindText}, KindBool,
		func(dst []byte, a []Arg) ([]byte, error) { return AppendBool(dst, fn(a[0].Bytes)), nil },
		func(n int, in []BatchColumn, out *BatchOutput) error {
			c := &in[0]
			v := out.ResetBool(n)
			for i := range n {
				if c.IsNull(c.index(i)) {
					out.Nulls[i] = true
					continue
				}
				v[i] = fn(c.BytesAt(i))
			}
			return nil
		}}
}

// VectorPairKernel supplies contiguous equal-width vectors. A broadcast
// query vector uses stride zero. Scalar SQL literals use the DB vector parser.
func VectorPairKernel(fn func(a, b []float32) float64) Kernel {
	return &strictKernel{[]Kind{KindVector32, KindVector32}, KindFloat64,
		func(dst []byte, a []Arg) ([]byte, error) {
			v, err := EvalVectorPairF32(a[0], a[1], fn)
			if err != nil {
				return dst, err
			}
			return AppendFloat64(dst, v), nil
		},
		func(n int, in []BatchColumn, out *BatchOutput) error {
			a, b := &in[0], &in[1]
			d := a.Dims
			if d != b.Dims {
				return errDimMismatch(d, b.Dims)
			}
			v := out.ResetFloat64(n)
			for i := range n {
				l, r := a.index(i), b.index(i)
				if a.IsNull(l) || b.IsNull(r) {
					out.Nulls[i] = true
					continue
				}
				x, y := l*d, r*d
				v[i] = fn(a.Float32[x:x+d:x+d], b.Float32[y:y+d:y+d])
			}
			return nil
		}}
}

// EvalVectorPairF32 borrows dense vectors or decodes text into the same
// bounded scratch used by built-in vector functions.
func EvalVectorPairF32(a, b Arg, fn func([]float32, []float32) float64) (float64, error) {
	if a.Kind == KindVector32 && b.Kind == KindVector32 && a.F32 != nil && b.F32 != nil {
		if len(a.F32) != len(b.F32) {
			return 0, errDimMismatch(len(a.F32), len(b.F32))
		}
		return fn(a.F32, b.F32), nil
	}
	sc := vectorScratchPool.Get()
	defer vectorScratchPool.Put(sc)
	va, err := argToF32(sc.f32a[:0], a)
	if err != nil {
		return 0, err
	}
	if a.Kind != KindVector32 || a.F32 == nil {
		sc.f32a = va
	}
	vb, err := argToF32(sc.f32b[:0], b)
	if err != nil {
		return 0, err
	}
	if b.Kind != KindVector32 || b.F32 == nil {
		sc.f32b = vb
	}
	if len(va) != len(vb) {
		return 0, errDimMismatch(len(va), len(vb))
	}
	return fn(va, vb), nil
}
