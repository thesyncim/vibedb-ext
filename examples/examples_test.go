package examples_test

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"testing"

	ext "github.com/thesyncim/vibedb-ext"
	"github.com/thesyncim/vibedb-ext/examples"
)

func install(t testing.TB) *ext.Manager {
	t.Helper()
	r := ext.NewRegistry()
	policy := func(k, act []byte) (bool, error) { return string(k) == "reader" && string(act) == "read", nil }
	descriptors := []*ext.Extension{examples.PIIGuard(), examples.Pricing(), examples.Ranking(), examples.Events(policy)}
	for _, e := range descriptors {
		r.MustRegister(e)
	}
	m := ext.NewManagerFromRegistry(r)
	for _, e := range descriptors {
		if err := m.CreateExtension(e.Name, ext.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestScalars(t *testing.T) {
	m := install(t)
	text := func(s string) ext.Arg { return ext.TextArg([]byte(s)) }
	for _, test := range []struct {
		name string
		args []ext.Arg
		want string
	}{
		{"redact_pii", []ext.Arg{text("anna@example.net 4111111111111111")}, "a***@example.net ************1111"},
		{"redact_pii_mode", []ext.Arg{text("anna@example.net 4111111111111111"), text("audit")}, "pii_count=2"},
		{"extract_domain", []ext.Arg{text("a@Demo.org")}, "demo.org"},
		{"enrich_event", []ext.Arg{text(`{"id":7}`), text("prod")}, `{"id":7,"env":"prod","tier":"critical","sla_ms":50}`},
		{"enrich_event", []ext.Arg{text("{}"), text("a\"b")}, `{"env":"a\"b","tier":"standard","sla_ms":250}`},
	} {
		got, kind, null, err := m.EvalScalar(test.name, []byte{'!'}, test.args)
		if err != nil || null || kind != ext.KindText || string(got) != "!"+test.want {
			t.Fatal(test.name, string(got), err)
		}
	}
	if _, _, _, err := m.EvalScalar("enrich_event", nil, []ext.Arg{text(`{"env":"x"}`), text("prod")}); err == nil {
		t.Fatal("overrode a routing field")
	}
	for _, op := range []string{"read", "write"} {
		v, _, _, err := m.EvalScalar("authorize_tenant", nil, []ext.Arg{text("reader"), text(op)})
		if err != nil || ext.DecodeBool(v) != (op == "read") {
			t.Fatal(op, v, err)
		}
	}
	for _, test := range []struct {
		name string
		args []ext.Arg
		want float64
	}{
		{"ewma_anomaly_score", []ext.Arg{ext.Int64Arg(210), ext.Int64Arg(200), ext.Int64Arg(5)}, 2},
		{"normalize_sim", []ext.Arg{ext.Float64Arg(0)}, 0.5},
		{"cosine_sim", []ext.Arg{text("[1,0]"), text("[3,4]")}, 0.6},
		{"l2_sq", []ext.Arg{text("[0,0]"), text("[3,4]")}, 25},
		{"hybrid_rank", []ext.Arg{text("[1,0]"), text("[1,0]"), ext.Int64Arg(0), ext.Int64Arg(1), ext.Int64Arg(30)}, 0.95},
	} {
		got, _, _, err := m.EvalScalar(test.name, nil, test.args)
		if err != nil || math.Abs(ext.DecodeFloat64(got)-test.want) > 1e-6 {
			t.Fatal(test.name, ext.DecodeFloat64(got), err)
		}
	}
}

func TestStreaming(t *testing.T) {
	m := install(t)
	for _, tc := range []struct{ name, doc, first string }{
		{"explode_tags", `{"tags":["a\"b","second"]}`, "a\"b"},
		{"extract_pii_tokens", "a@demo.org 4111111111111111", "email"},
	} {
		def, ok := m.LookupTable(tc.name)
		if !ok {
			t.Fatal(tc.name)
		}
		count := 0
		err := def.Func.Scan([]ext.Arg{ext.TextArg([]byte(tc.doc))}, func(row []ext.Arg) bool {
			count++
			if string(row[0].Bytes) != tc.first {
				t.Fatal(row)
			}
			return false
		})
		if count != 1 || err != nil {
			t.Fatal(count, err)
		}
	}
	var s, u examples.SLA
	s.Add(20, 25)
	u.Add(30, 25)
	s.Merge(u)
	if s.Percent() != 50 {
		t.Fatal(s)
	}
	var a, b examples.WeightedRisk
	a.Add(10, math.MaxInt64)
	b.Add(30, math.MaxInt64)
	a.Merge(b)
	if a.Value() != 20 {
		t.Fatal(a)
	}
}

func TestKernelBatches(t *testing.T) {
	m := install(t)
	var out ext.BatchOutput
	v := []ext.BatchColumn{{Kind: ext.KindVector32, Dims: 2, Float32: []float32{1, 2, 3, 4}}, {Kind: ext.KindVector32, Dims: 2, Float32: []float32{1, 1}, Broadcast: true}}
	if err := m.EvalBatch("dot_product", 2, v, &out); err != nil || !slices.Equal(out.Float64, []float64{3, 7}) {
		t.Fatal(out, err)
	}
	v[0].Dims = math.MaxInt
	if err := m.EvalBatch("dot_product", 2, v, &out); err == nil {
		t.Fatal("accepted invalid stride")
	}
	in := []ext.BatchColumn{{Kind: ext.KindText, Bytes: []byte("a@x.org"), Offsets: []int32{0, 7, 7}, Nulls: []bool{false, true}}}
	if err := m.EvalBatch("redact_pii", 2, in, &out); err != nil || !out.Nulls[1] || !bytes.Equal(out.Bytes, []byte("a***@x.org")) {
		t.Fatal(out, err)
	}
	in[0].Offsets[2] = -1
	if err := m.EvalBatch("luhn_valid", 2, in, &out); err == nil {
		t.Fatal("accepted descending offsets")
	}
	for _, name := range []string{"risk_score_bps", "tiered_fee_cents", "amount_anomaly_z", "recency_decay"} {
		def, _ := m.LookupBatch(name)
		args := make([]ext.Arg, def.MinArgs)
		cols := make([]ext.BatchColumn, def.MinArgs)
		for i := range cols {
			if def.Func.(ext.Kernel).InputKind(i) == ext.KindInt64 {
				args[i] = ext.Int64Arg(42)
				cols[i] = ext.BatchColumn{Kind: ext.KindInt64, Int64: []int64{42}, Broadcast: true}
			} else {
				args[i] = ext.Float64Arg(42)
				cols[i] = ext.BatchColumn{Kind: ext.KindFloat64, Float64: []float64{42}, Broadcast: true}
			}
		}
		if err := m.EvalBatch(name, 4, cols, &out); err != nil {
			t.Fatal(err)
		}
		got, k, _, err := m.EvalScalar(name, nil, args)
		if err != nil || k == ext.KindInt64 && out.Int64[3] != ext.DecodeInt64(got) || k == ext.KindFloat64 && out.Float64[3] != ext.DecodeFloat64(got) {
			t.Fatal(name, out, err)
		}
	}
}

func ExamplePIIGuard() {
	r := ext.NewRegistry()
	r.MustRegister(examples.PIIGuard())
	m := ext.NewManagerFromRegistry(r)
	if err := m.CreateExtension("pii-guard", ext.CreateOptions{}); err != nil {
		panic(err)
	}
	out, _, _, err := m.EvalScalar("redact_pii", nil, []ext.Arg{ext.TextArg([]byte("ava@example.org"))})
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	// Output: a***@example.org
}
