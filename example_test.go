package ext_test

import (
	"fmt"
	"math"

	ext "github.com/thesyncim/vibedb-ext"
)

func ExampleManager_EvalScalar() {
	m := ext.NewManager()
	_ = m.CreateExtension("fuzzystrmatch", ext.CreateOptions{})

	out, kind, isNull, err := m.EvalScalar("levenshtein", nil, []ext.Arg{
		ext.TextArg([]byte("kitten")),
		ext.TextArg([]byte("sitting")),
	})
	if err != nil || isNull || kind != ext.KindInt64 {
		panic("unexpected result")
	}
	fmt.Println(ext.DecodeInt64(out))
	// Output: 3
}

func ExampleSimilarity() {
	score := ext.Similarity([]byte("postgres"), []byte("postgresql"))
	fmt.Printf("%.2f\n", score)
	// Output: 0.67
}

func ExampleParseDateRange() {
	r, err := ext.ParseDateRange([]byte("[2026-01-01,2026-01-10]"))
	if err != nil {
		panic(err)
	}
	day, _ := ext.ParseISODate([]byte("2026-01-05"))
	fmt.Printf("%s contains=%v\n", r.AppendCanonical(nil), r.ContainsDate(day))
	// Output: [2026-01-01,2026-01-11) contains=true
}

func ExampleAppendToChar() {
	out, err := ext.AppendToChar(nil, []byte("2026-12-28 14:05:09"), []byte("YYYY-MM-DD HH24:MI:SS"))
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	// Output: 2026-12-28 14:05:09
}

func ExampleL2DistanceF32() {
	d := ext.L2DistanceF32([]float32{0, 0}, []float32{3, 4})
	fmt.Println(math.Round(d*100) / 100)
	// Output: 5
}
