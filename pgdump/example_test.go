package pgdump_test

import (
	"fmt"
	"io"
	"strings"

	"github.com/thesyncim/vibedb-ext/pgdump"
)

func ExampleStreamReader() {
	dump := strings.Join([]string{
		"SET client_encoding = 'UTF8';",
		"COPY public.items (id, name) FROM stdin;",
		"1\twidget",
		`\.`,
		"CREATE INDEX items_name_idx ON public.items (name);",
	}, "\n") + "\n"

	sr := pgdump.NewStreamReader(strings.NewReader(dump))
	var scratch pgdump.CopyRowScratch
	for {
		kind, sqlText, hdr, err := sr.NextStatement()
		if err == io.EOF {
			break
		}
		if err != nil {
			panic(err)
		}
		switch kind {
		case pgdump.ChunkSQL:
			fmt.Printf("sql[%s]: %s\n", pgdump.ClassifyDumpStatement(sqlText), sqlText)
		case pgdump.ChunkCopy:
			fmt.Printf("copy: %s (%v)\n", hdr.Table, hdr.Columns)
			for {
				line, err := sr.ReadCopyLine()
				if err != nil {
					panic(err)
				}
				if pgdump.IsCopyTerminator(line) {
					break
				}
				if err := pgdump.DecodeCopyRow(line, &scratch); err != nil {
					panic(err)
				}
				fmt.Printf("row: id=%s name=%s\n", scratch.Fields[0].Data, scratch.Fields[1].Data)
			}
		}
	}
	// Output:
	// sql[neutral]: SET client_encoding = 'UTF8'
	// copy: items ([id name])
	// row: id=1 name=widget
	// sql[deferred]: CREATE INDEX items_name_idx ON public.items (name)
}

func ExampleAppendPGArrayToJSON() {
	out, err := pgdump.AppendPGArrayToJSON(nil, []byte(`{alpha,"beta gamma",NULL}`))
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	// Output:
	// ["alpha","beta gamma",null]
}
