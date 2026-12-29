package benchcorpus_test

import (
	"fmt"

	"github.com/thesyncim/vibedb-ext/benchcorpus"
)

func ExampleCorpus() {
	docs := benchcorpus.Corpus(2, false)
	fmt.Println(docs[0].Key)
	fmt.Println(string(docs[0].JSON))
	// Output:
	// doc:00000000
	// {"id":0,"name":"user-0","country":"JE","score":16,"active":false,"profile":{"tier":"pro","region":"us-east-1","joined":"2018-08-04"},"tags":["alpha","delta"],"note":"nominal; retention policy applied and checkpoint acknowledged"}
}
