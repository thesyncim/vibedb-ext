package slab

import (
	"bytes"
	"fmt"
	"testing"
)

func TestByteSlabArenaAndOrderedSlab(t *testing.T) {
	var a ByteSlabArena
	defer a.Release()
	s1 := a.AppendBytes([]byte("hello"))
	s2 := a.AppendString("world")
	js := a.AppendJSONString("a\"b\nc")
	if string(s1) != "hello" || s2 != "world" || string(js) != `"a\"b\nc"` {
		t.Fatalf("unexpected arena outputs: %q %q %q", s1, s2, js)
	}
	if a.Len() == 0 || a.Cap() < a.Len() {
		t.Fatalf("invalid len/cap: %d/%d", a.Len(), a.Cap())
	}
	// Large slab path (> 256 KiB)
	big := make([]byte, byteSlabMaxBytes+128)
	big[0], big[len(big)-1] = 0x11, 0x22
	got := a.AppendBytes(big)
	if !bytes.Equal(got, big) || a.LargeSlabsLen() != 1 {
		t.Fatalf("large slab mismatch: largeSlabs=%d", a.LargeSlabsLen())
	}
	a.ScrubAndReset()
	if a.Len() != 0 {
		t.Fatalf("expected Len()==0 after reset, got %d", a.Len())
	}

	// OrderedSlab roundtrip & comparison
	scalars := []Scalar{
		NewNullScalar(),
		NewBoolScalar(false),
		NewBoolScalar(true),
		NewIntScalar(-42),
		NewIntScalar(99),
		NewStringScalar("alpha"),
		NewStringScalar("beta"),
	}
	var encoded [][]byte
	for _, sc := range scalars {
		b := AppendSlabScalar(nil, sc)
		dec, end := DecodeSlabScalar(b, 0)
		if end != len(b) || dec.Kind() != sc.Kind() {
			t.Fatalf("roundtrip mismatch for %+v", sc)
		}
		if SkipSlabScalar(b, 0) != len(b) {
			t.Fatalf("skip mismatch for %+v", sc)
		}
		encoded = append(encoded, b)
	}
	for i := 0; i < len(encoded)-1; i++ {
		c, _, _ := CompareSlabScalar(encoded[i], 0, encoded[i+1], 0, AscNullsFirst)
		if c >= 0 {
			t.Fatalf("expected encoded[%d] < encoded[%d], got %d", i, i+1, c)
		}
	}
}

func TestPageLogSpillAndRead(t *testing.T) {
	budget := &ScratchBudget{dir: t.TempDir(), limit: 1 << 20}
	log := &PageLog{budget: budget, keep: true}
	defer func() { _ = log.Close() }()
	docs := [][]byte{[]byte(`{"id":1}`), []byte(`{"id":2}`), []byte(`{"id":3}`)}
	for _, d := range docs {
		if err := log.Append(d, len(docs)); err != nil {
			t.Fatal(err)
		}
	}
	if err := log.Flush(); err != nil {
		t.Fatal(err)
	}
	var r PageLogReader
	for i, want := range docs {
		got, err := r.Next(log)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("doc %d got=%q err=%v want=%q", i, got, err, want)
		}
	}
}

func ExampleByteSlabArena() {
	var a ByteSlabArena
	defer a.Release()
	fmt.Println(string(a.AppendJSONString("hi")))
	// Output: "hi"
}
