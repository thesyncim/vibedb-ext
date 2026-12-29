package filespill_test

import (
	"fmt"
	"os"

	"github.com/thesyncim/vibedb-ext/filespill"
)

func Example() {
	dir, err := os.MkdirTemp("", "filespill-example-*")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	magic := [4]byte{'E', 'X', 'M', 1}
	m := filespill.NewManager(filespill.Options{Dir: dir, Limit: 1 << 20})
	run, err := m.WriteStream("ex-*", 4096, magic, 2, func(dst []byte, i int) []byte {
		return filespill.AppendString(dst, fmt.Sprintf("row-%d", i))
	})
	if err != nil {
		panic(err)
	}
	defer m.Cleanup()

	f, fr, err := filespill.OpenRunFile(run.Path, magic, 4096)
	if err != nil {
		panic(err)
	}
	defer f.Close()

	frame, _ := fr.ReadFrame()
	dec := filespill.NewDecoder(frame)
	s, _ := dec.ReadString()
	fmt.Println(s)
	// Output:
	// row-0
}
