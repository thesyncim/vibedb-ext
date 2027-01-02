package jsonpath

import (
	"fmt"
	"testing"
)

func TestSQLPathMatchSemantics(t *testing.T) {
	cases := []struct {
		name      string
		doc       string
		path      string
		wantMatch bool
		wantValid bool
	}{
		{"eq_null_is_null", `{"wait":null}`, `$.wait == null`, true, true},
		{"eq_null_is_num", `{"wait":1}`, `$.wait == null`, false, true},
		{"eq_null_absent", `{}`, `$.wait == null`, false, true},
		{"ne_null_is_null", `{"wait":null}`, `$.wait != null`, false, true},
		{"ne_null_is_num", `{"wait":1}`, `$.wait != null`, true, true},
		{"ne_null_absent", `{}`, `$.wait != null`, false, true},
		{"and_absent", `{"a":1}`, `$.a == 1 && $.b == null`, false, true},
		{"not_eq", `{"a":1}`, `!($.a == 2)`, true, true},
		{"arr_any", `{"a":[1,2,3]}`, `$.a[*] == 2`, true, true},
		{"arr_none", `{"a":[1,2,3]}`, `$.a[*] > 5`, false, true},
		{"exists_filter", `{"a":[1,2,3]}`, `exists($.a[*] ? (@ == 2))`, true, true},
		{"obj_arr", `{"a":[{"b":1},{"b":2}]}`, `$.a[*].b == 2`, true, true},
		{"starts_with", `{"s":"hello world"}`, `$.s starts with "hello"`, true, true},
		{"like_regex", `{"s":"hello world"}`, `$.s like_regex "world$"`, true, true},
		{"like_regex_i", `{"s":"Hello"}`, `$.s like_regex "^hello$" flag "i"`, true, true},
		{"root_null", `null`, `$ == null`, true, true},
		{"bare_missing", `{"a":1}`, `$.missing`, false, false},
		{"eq_str_null", `{"wait":null}`, `$.wait == "null"`, false, true},
		{"strict_missing", `{"a":1}`, `strict $.missing == null`, false, false},
		{"parens", `{"a":1}`, `($.a == 1)`, true, true},
		{"is_unk_missing", `{"a":1}`, `($.missing == null) is unknown`, false, true},
		{"bare_bool", `{"a":true}`, `$.a`, true, true},
		{"bare_num", `{"a":1}`, `$.a`, false, false},
		{"bare_arr_bool", `{"a":[true,false]}`, `$.a[*]`, false, false},
		{"nested_absent", `{}`, `$.a.b == 1`, false, true},
		{"lax_unwrap", `{"a":[{"x":1},{"x":2}]}`, `$.a.x == 2`, true, true},
		{"num_eq", `{"a":1}`, `$.a == 1.0`, true, true},
		{"num_str_eq", `{"a":1}`, `$.a == "1"`, false, false},
		{"size_arr", `{"a":[1,2]}`, `$.a.size() == 2`, true, true},
		{"type_str", `{"a":"hi"}`, `$.a.type() == "string"`, true, true},
		{"type_null", `{"a":null}`, `$.a.type() == "null"`, true, true},
		{"ex_a", `{"a":1}`, `exists($.a)`, true, true},
		{"ex_null", `{"a":null}`, `exists($.a)`, true, true},
		{"ex_missing", `{}`, `exists($.a)`, false, true},
		{"ex_pred", `{"a":[{"b":1},{"b":2}]}`, `exists($.a[*] ? (@.b == 2))`, true, true},
		{"null_eq_num", `{"a":null}`, `$.a == 1`, false, true},
		{"null_ne_num", `{"a":null}`, `$.a != 1`, true, true},
		{"num_eq_bool", `{"a":1}`, `$.a == true`, false, false},
		{"subscript_last", `{"a":[10,20,30]}`, `$.a[last] == 30`, true, true},
		{"subscript_range", `{"a":[10,20,30]}`, `$.a[1 to 2] == 20`, true, true},
		{"arith_add", `{"a":2,"b":3}`, `$.a + $.b == 5`, true, true},
		{"wild_member", `{"x":1,"y":2}`, `$.* == 2`, true, true},
		{"wild_recursive", `{"a":{"b":{"c":42}}}`, `$.** == 42`, true, true},
	}

	var p SQLPath
	var sc EvalScratch
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := CompileSQLPathInto(&p, []byte(tc.path)); err != nil {
				t.Fatalf("CompileSQLPathInto(%q): %v", tc.path, err)
			}
			gotMatch, gotValid, err := p.Match([]byte(tc.doc), &sc)
			if err != nil {
				t.Fatalf("Match(%q, %q) err: %v", tc.doc, tc.path, err)
			}
			if gotValid != tc.wantValid || gotMatch != tc.wantMatch {
				t.Fatalf("Match(%q, %q) = (%v, %v), want (%v, %v)",
					tc.doc, tc.path, gotMatch, gotValid, tc.wantMatch, tc.wantValid)
			}
		})
	}
}

func TestSQLPathMatchWarmZeroAlloc(t *testing.T) {
	var p SQLPath
	if err := CompileSQLPathInto(&p, []byte(`$.wait == null`)); err != nil {
		t.Fatal(err)
	}
	var sc EvalScratch
	doc := []byte(`{"wait":null,"other":123}`)
	if m, ok, err := p.Match(doc, &sc); err != nil || !ok || !m {
		t.Fatalf("warm setup = (%v, %v, %v)", m, ok, err)
	}
	allocs := testing.AllocsPerRun(200, func() {
		m, ok, err := p.Match(doc, &sc)
		if err != nil || !ok || !m {
			t.Fatalf("unexpected (%v, %v, %v)", m, ok, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("warm Match allocs = %.2f, want 0", allocs)
	}
}

func ExampleCompileSQLPath() {
	p, err := CompileSQLPath([]byte(`$.wait == null`))
	if err != nil {
		panic(err)
	}
	var sc EvalScratch
	matched, valid, err := p.Match([]byte(`{"wait":null}`), &sc)
	if err != nil {
		panic(err)
	}
	fmt.Println(matched, valid)
	// Output: true true
}
