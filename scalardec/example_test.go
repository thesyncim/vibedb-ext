package scalardec_test

import (
	"fmt"

	"github.com/thesyncim/vibedb-ext/scalardec"
)

func ExampleDecimal_Binary() {
	var d scalardec.Decimal
	budget := scalardec.NewBudget(1 << 20)
	out, start, err := d.Binary(scalardec.Add, []byte("0.1"), []byte("0.2"), 0, nil, budget)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out[start:]))
	// Output:
	// 3e-1
}
