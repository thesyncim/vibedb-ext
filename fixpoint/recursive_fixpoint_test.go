package fixpoint

import (
	"errors"
	"math"
	"sync"
	"testing"
)

type fnProgram struct {
	anchor func(*RecursiveAppender) error
	step   func(RecursiveDelta, *RecursiveAppender) error
}

func (p fnProgram) Anchor(emit *RecursiveAppender) error {
	if p.anchor == nil {
		return nil
	}
	return p.anchor(emit)
}

func (p fnProgram) Step(delta RecursiveDelta, emit *RecursiveAppender) error {
	if p.step == nil {
		return nil
	}
	return p.step(delta, emit)
}

func TestNormalizeRecursiveFixpointOptions(t *testing.T) {
	cfg, err := NormalizeRecursiveFixpointOptions(RecursiveFixpointOptions{
		Columns: 2,
		Union:   RecursiveUnionDistinct,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Columns != 2 || cfg.Union != RecursiveUnionDistinct ||
		cfg.MaxIterations != DefaultRecursiveIterations ||
		cfg.MaxRows != DefaultRecursiveRows ||
		cfg.MaxBytes != DefaultRecursiveBytes {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}

	// Explicit unbounded values are permitted while at least one limit remains finite.
	cfg, err = NormalizeRecursiveFixpointOptions(RecursiveFixpointOptions{
		Columns:       1,
		MaxIterations: -1,
		MaxRows:       50,
		MaxBytes:      -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxIterations != -1 || cfg.MaxRows != 50 || cfg.MaxBytes != -1 {
		t.Fatalf("unexpected unbounded config: %+v", cfg)
	}

	cases := []struct {
		name string
		opts RecursiveFixpointOptions
	}{
		{"zero_columns", RecursiveFixpointOptions{Columns: 0}},
		{"invalid_union", RecursiveFixpointOptions{Columns: 1, Union: RecursiveUnionMode(99)}},
		{"all_unbounded", RecursiveFixpointOptions{Columns: 1, MaxIterations: -1, MaxRows: -1, MaxBytes: -1}},
		{"bad_iterations", RecursiveFixpointOptions{Columns: 1, MaxIterations: -2}},
		{"bad_rows", RecursiveFixpointOptions{Columns: 1, MaxRows: -2}},
		{"bad_bytes", RecursiveFixpointOptions{Columns: 1, MaxBytes: -2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NormalizeRecursiveFixpointOptions(tc.opts); !errors.Is(err, ErrRecursiveConfig) {
				t.Fatalf("err = %v, want %v", err, ErrRecursiveConfig)
			}
		})
	}
}

func TestRecursiveFixpointRunStopAfterAndBudgets(t *testing.T) {
	var fp RecursiveFixpoint
	defer fp.Release()

	prog := fnProgram{
		anchor: func(emit *RecursiveAppender) error {
			return emit.AppendRow([]Cell{IntCell(1)})
		},
		step: func(delta RecursiveDelta, emit *RecursiveAppender) error {
			for r := range delta.Rows() {
				v, _ := parseInt64Text(delta.Cell(r, 0).Raw())
				if err := emit.AppendRow([]Cell{IntCell(v + 1)}); err != nil {
					return err
				}
			}
			return nil
		},
	}

	res, err := fp.RunStopAfter(prog, RecursiveFixpointOptions{
		Columns:       1,
		Union:         RecursiveUnionAll,
		MaxIterations: 1000,
		MaxRows:       1000,
		MaxBytes:      1 << 20,
	}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows() != 5 {
		t.Fatalf("RunStopAfter rows = %d, want 5", res.Rows())
	}

	// Iteration budget error.
	if _, err := fp.Run(prog, RecursiveFixpointOptions{
		Columns:       1,
		MaxIterations: 3,
		MaxRows:       1000,
		MaxBytes:      1 << 20,
	}); !errors.Is(err, ErrRecursiveDepth) {
		t.Fatalf("depth err = %v, want %v", err, ErrRecursiveDepth)
	}

	// Row budget error.
	if _, err := fp.Run(prog, RecursiveFixpointOptions{
		Columns:       1,
		MaxIterations: 100,
		MaxRows:       4,
		MaxBytes:      1 << 20,
	}); !errors.Is(err, ErrRecursiveRows) {
		t.Fatalf("row err = %v, want %v", err, ErrRecursiveRows)
	}

	// Arity mismatch error.
	badArity := fnProgram{
		anchor: func(emit *RecursiveAppender) error {
			return emit.AppendRow([]Cell{IntCell(1), IntCell(2)})
		},
	}
	if _, err := fp.Run(badArity, RecursiveFixpointOptions{Columns: 1}); !errors.Is(err, ErrRecursiveArity) {
		t.Fatalf("arity err = %v, want %v", err, ErrRecursiveArity)
	}
}

func TestRecursiveFixpointDistinctMissingVsNullAndLifecycle(t *testing.T) {
	var fp RecursiveFixpoint
	defer fp.Release()

	prog := fnProgram{
		anchor: func(emit *RecursiveAppender) error {
			if err := emit.AppendRow([]Cell{NullCell()}); err != nil {
				return err
			}
			if err := emit.AppendRow([]Cell{MissingCell()}); err != nil {
				return err
			}
			return emit.AppendRow([]Cell{NullCell()})
		},
	}
	res, err := fp.Run(prog, RecursiveFixpointOptions{
		Columns:       1,
		Union:         RecursiveUnionDistinct,
		MaxIterations: 5,
		MaxRows:       10,
		MaxBytes:      1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows() != 1 {
		t.Fatalf("rows = %d, want 1 (null and missing share SQL NULL identity)", res.Rows())
	}
	if res.Missing(0, 0) {
		t.Fatal("first-emitted explicit null must not gain missing flag")
	}

	// Emitting missing first preserves its missing flag on the winning row.
	missingFirst := fnProgram{
		anchor: func(emit *RecursiveAppender) error {
			if err := emit.AppendRow([]Cell{MissingCell()}); err != nil {
				return err
			}
			return emit.AppendRow([]Cell{NullCell()})
		},
	}
	resMissing, err := fp.Run(missingFirst, RecursiveFixpointOptions{
		Columns:       1,
		Union:         RecursiveUnionDistinct,
		MaxIterations: 5,
		MaxRows:       10,
		MaxBytes:      1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resMissing.Rows() != 1 || !resMissing.Missing(0, 0) {
		t.Fatalf("missing-first rows=%d missing=%v, want 1,true", resMissing.Rows(), resMissing.Missing(0, 0))
	}

	retained := fp.RetainedBytes()
	if retained <= 0 {
		t.Fatalf("RetainedBytes = %d, want > 0", retained)
	}
	fp.SetMaxBytes(1234)
	if fp.MaxBytes() != 1234 {
		t.Fatalf("MaxBytes = %d, want 1234", fp.MaxBytes())
	}
	cellsCap := fp.ResultCellsCap()
	fp.Reset()
	if fp.ResultCellsCap() < cellsCap {
		t.Fatalf("Reset dropped cells capacity: %d < %d", fp.ResultCellsCap(), cellsCap)
	}
}

func TestRecursiveFixpointCancelAndConcurrentInstances(t *testing.T) {
	var cancel CancelFlag
	cancel.Cancel()
	var fp RecursiveFixpoint
	defer fp.Release()
	if _, err := fp.Run(counterProg{limit: 5}, RecursiveFixpointOptions{
		Columns: 1,
		Cancel:  &cancel,
	}); !errors.Is(err, ErrCanceled) {
		t.Fatalf("cancel err = %v, want %v", err, ErrCanceled)
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var local RecursiveFixpoint
			defer local.Release()
			limit := int64(10 + id)
			res, err := local.Run(counterProg{limit: limit, dups: true}, RecursiveFixpointOptions{
				Columns:       1,
				Union:         RecursiveUnionDistinct,
				MaxIterations: 50,
				MaxRows:       100,
				MaxBytes:      1 << 20,
			})
			if err != nil {
				t.Errorf("goroutine %d: %v", id, err)
				return
			}
			if int64(res.Rows()) != limit {
				t.Errorf("goroutine %d: rows = %d, want %d", id, res.Rows(), limit)
			}
		}(g)
	}
	wg.Wait()
}

func TestRecursiveFixpointByteBudgetError(t *testing.T) {
	var fp RecursiveFixpoint
	defer fp.Release()
	if _, err := fp.Run(fnProgram{
		anchor: func(emit *RecursiveAppender) error {
			return emit.AppendRow([]Cell{StringCell("0123456789abcdefghijklmnopqrstuvwxyz")})
		},
	}, RecursiveFixpointOptions{
		Columns:       1,
		MaxIterations: 1,
		MaxRows:       10,
		MaxBytes:      16,
	}); !errors.Is(err, ErrRecursiveBytes) {
		t.Fatalf("byte budget err = %v, want %v", err, ErrRecursiveBytes)
	}

	// Ensure MaxBytes getter handles nil receiver safely.
	var nilFP *RecursiveFixpoint
	if nilFP.MaxBytes() != 0 || nilFP.RetainedBytes() != 0 {
		t.Fatal("nil receiver returned non-zero bytes")
	}
	nilFP.SetMaxBytes(math.MaxInt64)
	nilFP.Reset()
	nilFP.Release()
}
