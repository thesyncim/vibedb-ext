package ext

import (
	"fmt"
	"testing"
)

func TestAppendPGToCharNumber(t *testing.T) {
	tests := []struct {
		num  PGNumberValue
		fmt  string
		want string
	}{
		{PGNumberValue{IsInt: true, IntVal: 1234}, "FM9999", "1234"},
		{PGNumberValue{IsInt: true, IntVal: 1234}, "FM9,999", "1,234"},
		{PGNumberValue{IsInt: true, IntVal: 42}, "FM0009", "0042"},
		{PGNumberValue{IsInt: true, IntVal: 0}, "FM9990", "0"},
		{PGNumberValue{IsInt: true, IntVal: -7}, "FM999", "-7"},
		{PGNumberValue{IsInt: true, IntVal: 42}, "FMRN", "XLII"},
		{PGNumberValue{IsInt: true, IntVal: 42}, "FMrn", "xlii"},
		{PGNumberValue{Kind: PGNumberKindDecimal, Num: []byte("12.345")}, "FM99.99", "12.35"},
		{PGNumberValue{Kind: PGNumberKindDecimal, Num: []byte("1234.5")}, "9.99EEEE", " 1.23e+03"},
		{PGNumberValue{IsInt: true, IntVal: 99999}, "FM99", "##"},
		{PGNumberValue{IsInt: true, IntVal: -42}, "MI999", "- 42"},
		{PGNumberValue{IsInt: true, IntVal: 42}, "PL999", "+  42"},
		{PGNumberValue{IsInt: true, IntVal: -42}, "PL999", "  -42"},
		{PGNumberValue{IsInt: true, IntVal: 22}, "FM99nd", "22n"},
	}
	for _, tc := range tests {
		got, err := AppendPGToCharNumber(nil, tc.num, tc.fmt)
		if err != nil {
			t.Fatalf("fmt=%q err=%v", tc.fmt, err)
		}
		if string(got) != tc.want {
			t.Fatalf("fmt=%q got=%q want=%q", tc.fmt, string(got), tc.want)
		}
	}
}

func ExampleAppendPGToCharNumber() {
	out, err := AppendPGToCharNumber(nil, PGNumberValue{IsInt: true, IntVal: 12345}, "FM99,999")
	if err != nil {
		panic(err)
	}
	fmt.Println(string(out))
	// Output: 12,345
}
