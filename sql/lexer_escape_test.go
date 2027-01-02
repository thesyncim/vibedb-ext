package sql

import (
	"strings"
	"testing"
)

func TestLexerEscapeStringPG18Parity(t *testing.T) {
	valid := []struct {
		name string
		src  string
		want string
	}{
		{"u4_ascii", `E'\u0041'`, "A"},
		{"u4_latin", `E'\u00e9'`, "é"},
		{"u4_upper_hex", `E'\u00E9'`, "é"},
		{"u4_mid", `E'a\u00e9b'`, "aéb"},
		{"u4_seq", `E'\u0041\u0042'`, "AB"},
		{"u8_bmp", `E'\U000000e9'`, "é"},
		{"u8_emoji", `E'\U0001F600'`, "😀"},
		{"u4_surrogate_pair", `E'\uD83D\uDE00'`, "😀"},
		{"u4_surrogate_mid", `E'a\uD83D\uDE00b'`, "a😀b"},
		{"x2", `E'\x41'`, "A"},
		{"x1", `E'\x4'`, "\x04"},
		{"x2_tail", `E'\x41z'`, "Az"},
		{"x1_tail", `E'\x4z'`, "\x04z"},
		{"x_nonhex", `E'\xzz'`, "xzz"},
		{"x_eof", `E'\x'`, "x"},
		{"existing_escapes", `E'\n\r\t\b\f\\''\002'`, "\n\r\t\b\f\\'\x02"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			lx := lexer{src: tc.src}
			tok := lx.next()
			if tok.kind != tokString {
				t.Fatalf("got kind=%v text=%q, want tokString %q", tok.kind, tok.text, tc.want)
			}
			if tok.text != tc.want {
				t.Fatalf("got %q (%x), want %q (%x)", tok.text, tok.text, tc.want, tc.want)
			}
		})
	}

	invalid := []struct {
		name    string
		src     string
		wantErr string
	}{
		{"u4_short", `E'\u004'`, "invalid Unicode escape"},
		{"u4_empty", `E'\u'`, "invalid Unicode escape"},
		{"u4_zero", `E'\u0000'`, "invalid Unicode escape value"},
		{"u4_lone_high", `E'\uD800'`, "invalid Unicode surrogate pair"},
		{"u4_lone_high_mid", `E'\uD83D'`, "invalid Unicode surrogate pair"},
		{"u4_lone_low", `E'\uDE00'`, "invalid Unicode surrogate pair"},
		{"u4_high_followed_by_x", `E'\uD83D\x41'`, "invalid Unicode surrogate pair"},
		{"u4_high_followed_by_non_low", `E'\uD83D\u0041'`, "invalid Unicode surrogate pair"},
		{"u4_high_followed_by_short_u", `E'\uD83D\u004'`, "invalid Unicode escape"},
		{"u8_short", `E'\U0001F60'`, "invalid Unicode escape"},
		{"u8_zero", `E'\U00000000'`, "invalid Unicode escape value"},
		{"u8_overflow", `E'\U00110000'`, "invalid Unicode escape value"},
		{"u8_surrogate", `E'\U0000D800'`, "invalid Unicode surrogate pair"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			lx := lexer{src: tc.src}
			tok := lx.next()
			if tok.kind != tokError {
				t.Fatalf("expected tokError for %s, got kind=%v text=%q", tc.src, tok.kind, tok.text)
			}
			if !strings.Contains(tok.text, tc.wantErr) {
				t.Fatalf("got error %q, want substring %q", tok.text, tc.wantErr)
			}
		})
	}
}
