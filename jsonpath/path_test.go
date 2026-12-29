package jsonpath

import (
	"fmt"
	"testing"
)

func TestCompilePath(t *testing.T) {
	p, err := CompilePath("price")
	if err != nil || !p.Single() || !p.TopLevel() || p.Name() != "price" || p.IndexPath() != "/price" || p.JoinSlot() != JoinPathOuter {
		t.Fatalf("single path mismatch: %+v err=%v", p, err)
	}
	p2, err := CompilePath("user.address.city")
	if err != nil || p2.Single() || p2.TopLevel() || p2.IndexPath() != "/user/address/city" {
		t.Fatalf("nested path mismatch: %+v err=%v", p2, err)
	}
	p3, err := CompilePath("/a~1b/c~0d")
	if err != nil || p3.IndexPath() != "/a~1b/c~0d" {
		t.Fatalf("escaped pointer mismatch: %+v err=%v", p3, err)
	}
	if got := string(AppendEscapedPointerSegment(nil, "a/b~c")); got != "a~1b~0c" {
		t.Fatalf("escaped segment = %q", got)
	}
	if _, err := CompilePath("/bad~2"); err == nil {
		t.Fatal("expected error for invalid escape")
	}
}

func FuzzCompilePath(f *testing.F) {
	f.Add("price")
	f.Add("/a~1b/c~0d")
	f.Add("a.b.c")
	f.Fuzz(func(t *testing.T, spec string) {
		p, err := CompilePath(spec)
		if err == nil {
			_ = p.IndexPath()
		}
	})
}

func ExampleCompilePath() {
	p, err := CompilePath("order.total")
	if err != nil {
		panic(err)
	}
	fmt.Println(p.IndexPath())
	// Output: /order/total
}
