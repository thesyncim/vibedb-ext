package plan

import (
	"reflect"

	jit "github.com/thesyncim/vibeexpr"
)

// Number allows distinct Go domain types with the database's native layout.
type Number interface{ ~int64 | ~float64 }

// Value is a typed expression handle, valid only during one build callback.
type Value[T Number] struct {
	b  *jit.Builder
	id int32
}

func floating[T Number]() bool { return reflect.TypeFor[T]().Kind() == reflect.Float64 }

// Unary and Binary run build once. Each operand belongs to this build, so
// crossing builds or mixing different logical types cannot silently alias slots.
func Unary[T Number](build func(Value[T]) Value[T]) (*Program, error) {
	if build == nil {
		return nil, ErrInvalid
	}
	var b jit.Builder
	b.Reset(1)
	return finish(&b, build(input[T](&b, 0)))
}

func Binary[T Number](build func(Value[T], Value[T]) Value[T]) (*Program, error) {
	if build == nil {
		return nil, ErrInvalid
	}
	var b jit.Builder
	b.Reset(2)
	return finish(&b, build(input[T](&b, 0), input[T](&b, 1)))
}

func input[T Number](b *jit.Builder, i uint8) Value[T] {
	if floating[T]() {
		return Value[T]{b, b.F64Col(i)}
	}
	return Value[T]{b, b.Col(i)}
}

func finish[T Number](b *jit.Builder, v Value[T]) (*Program, error) {
	if v.b != b {
		return nil, ErrInvalid
	}
	sink := jit.SinkProjectI64
	if floating[T]() {
		sink = jit.SinkProjectF64
	}
	p, err := b.Program(sink, -1, v.id)
	if err != nil {
		return nil, err
	}
	return Project(p)
}

func (v Value[T]) Const(k T) Value[T] {
	if v.b == nil {
		return v
	}
	if floating[T]() {
		return Value[T]{v.b, v.b.ConstF64(float64(k))}
	}
	return Value[T]{v.b, v.b.ConstI64(int64(k))}
}

func (v Value[T]) binary(y Value[T], integer, real jit.Op) Value[T] {
	if v.b == nil || v.b != y.b {
		return Value[T]{}
	}
	if floating[T]() {
		integer = real
	}
	return Value[T]{v.b, v.b.Binary(integer, v.id, y.id)}
}

func (v Value[T]) Add(y Value[T]) Value[T] { return v.binary(y, jit.OpAdd, jit.OpF64Add) }
func (v Value[T]) Sub(y Value[T]) Value[T] { return v.binary(y, jit.OpSub, jit.OpF64Sub) }
func (v Value[T]) Mul(y Value[T]) Value[T] { return v.binary(y, jit.OpMul, jit.OpF64Mul) }
func (v Value[T]) Min(y Value[T]) Value[T] { return v.binary(y, jit.OpMin2, jit.OpF64Min2) }
func (v Value[T]) Max(y Value[T]) Value[T] { return v.binary(y, jit.OpMax2, jit.OpF64Max2) }

// Condition is a boolean node in the current expression DAG.
type Condition[T Number] struct {
	b  *jit.Builder
	id int32
}

func (v Value[T]) Less(y Value[T]) Condition[T] {
	return Condition[T](v.binary(y, jit.OpLt, jit.OpF64Lt))
}

func (v Value[T]) AtLeast(y Value[T]) Condition[T] {
	return Condition[T](v.binary(y, jit.OpGe, jit.OpF64Ge))
}

// Choose emits one branchless select. Both arms are pure projections.
func (c Condition[T]) Choose(yes, no Value[T]) Value[T] {
	if c.b == nil || yes.b != c.b || no.b != c.b {
		return Value[T]{}
	}
	op := jit.OpSelect
	if floating[T]() {
		op = jit.OpF64Select
	}
	return Value[T]{c.b, c.b.Ternary(op, c.id, yes.id, no.id)}
}
