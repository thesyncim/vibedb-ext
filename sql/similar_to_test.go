package sql

import (
	"errors"
	"regexp"
	"testing"
)

func TestSimilarToRegexEscapes(t *testing.T) {
	tests := []struct {
		name      string
		pattern   string
		escape    string
		hasEscape bool
		match     []string
		noMatch   []string
	}{
		{
			name:    "ordinary_d_escaped",
			pattern: `\d`,
			match:   []string{"d"},
			noMatch: []string{"5", `\d`},
		},
		{
			name:    "ordinary_x_escaped",
			pattern: `\x`,
			match:   []string{"x"},
			noMatch: []string{"y", `\x`},
		},
		{
			name:      "custom_escape_ordinary_rune",
			pattern:   "!d!%",
			escape:    "!",
			hasEscape: true,
			match:     []string{"d%"},
			noMatch:   []string{"5%", "dx"},
		},
		{
			name:    "re2_metacharacters_escaped",
			pattern: `\.\^\$\*\+\?\(\)\[\]\{\}\|\\`,
			match:   []string{`.^$*+?()[]{}|\`},
			noMatch: []string{"a^$*+?()[]{}|\\"},
		},
		{
			name:    "wildcards_escaped",
			pattern: `a\%b\_c`,
			match:   []string{"a%b_c"},
			noMatch: []string{"axbyc", "a123b_c"},
		},
		{
			name:    "charclass_ordinary_escape",
			pattern: `[\d]`,
			match:   []string{"d"},
			noMatch: []string{"3"},
		},
		{
			name:    "charclass_hyphen_escape",
			pattern: `[a\-z]`,
			match:   []string{"a", "-", "z"},
			noMatch: []string{"m"},
		},
		{
			name:    "charclass_bracket_and_backslash_escape",
			pattern: `[\]\\]`,
			match:   []string{"]", `\`},
			noMatch: []string{"a"},
		},
		{
			name:      "empty_escape_disables_escaping",
			pattern:   `\d`,
			escape:    "",
			hasEscape: true,
			match:     []string{`\d`},
			noMatch:   []string{"d", "5"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rx, err := SimilarToRegex(tc.pattern, tc.escape, tc.hasEscape)
			if err != nil {
				t.Fatalf("SimilarToRegex(%q, %q, %v) err = %v", tc.pattern, tc.escape, tc.hasEscape, err)
			}
			re, err := regexp.Compile(rx)
			if err != nil {
				t.Fatalf("regexp.Compile(%q) from pattern %q err = %v", rx, tc.pattern, err)
			}
			for _, s := range tc.match {
				if !re.MatchString(s) {
					t.Errorf("pattern %q (%s) did not match %q", tc.pattern, rx, s)
				}
			}
			for _, s := range tc.noMatch {
				if re.MatchString(s) {
					t.Errorf("pattern %q (%s) unexpectedly matched %q", tc.pattern, rx, s)
				}
			}
		})
	}
}

func TestSimilarToRegexTrailingEscape(t *testing.T) {
	cases := []struct {
		pattern   string
		escape    string
		hasEscape bool
	}{
		{`\`, "", false},
		{`abc\`, "", false},
		{`abc!`, "!", true},
		{`[a\`, "", false},
	}
	for _, tc := range cases {
		_, err := SimilarToRegex(tc.pattern, tc.escape, tc.hasEscape)
		if !errors.Is(err, ErrSimilarToTrailingEscape) {
			t.Fatalf("SimilarToRegex(%q, %q, %v) err = %v, want ErrSimilarToTrailingEscape", tc.pattern, tc.escape, tc.hasEscape, err)
		}
		var se *SimilarToError
		if !errors.As(err, &se) || se.SQLState() != "22025" {
			t.Fatalf("expected SQLSTATE 22025, got %v", err)
		}
	}
	// Escaped backslash at end is valid and matches a single backslash.
	rx, err := SimilarToRegex(`abc\\`, "", false)
	if err != nil {
		t.Fatalf("escaped trailing backslash err = %v", err)
	}
	re, err := regexp.Compile(rx)
	if err != nil || !re.MatchString(`abc\`) {
		t.Fatalf("expected %q to match abc\\, err=%v", rx, err)
	}
}
