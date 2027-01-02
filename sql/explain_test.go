package sql

import (
	"errors"
	"strings"
	"testing"
)

func TestExplainParsesAsRowReturningSelect(t *testing.T) {
	statement, err := ParseStatement(
		`EXPLAIN SELECT id FROM docs WHERE kind = 'active'`)
	if err != nil {
		t.Fatal(err)
	}
	if !statement.Explain || !statement.ReturnsRows() || statement.Select == nil {
		t.Fatalf("explain statement = %+v", statement)
	}
	if statement.Analyze {
		t.Fatal("plain EXPLAIN unexpectedly marked ANALYZE")
	}
	wantOpts := ExplainOptions{
		Costs:  true,
		Format: ExplainFormatText,
	}
	if statement.ExplainOptions != wantOpts {
		t.Fatalf("ExplainOptions = %+v, want %+v", statement.ExplainOptions, wantOpts)
	}
	if got := statement.Table(); got != "docs" {
		t.Fatalf("explain table = %q, want docs", got)
	}
}

func TestExplainAnalyzeParsesAsExecutingExplain(t *testing.T) {
	statement, err := ParseStatement(`EXPLAIN ANALYZE SELECT id FROM docs`)
	if err != nil {
		t.Fatal(err)
	}
	if !statement.Explain || !statement.Analyze || !statement.ReturnsRows() {
		t.Fatalf("EXPLAIN ANALYZE statement = %+v", statement)
	}
	wantOpts := ExplainOptions{
		Analyze: true,
		Costs:   true,
		Timing:  true,
		Summary: true,
		Format:  ExplainFormatText,
	}
	if statement.ExplainOptions != wantOpts {
		t.Fatalf("ExplainOptions = %+v, want %+v", statement.ExplainOptions, wantOpts)
	}
}

func TestExplainShorthandVariants(t *testing.T) {
	cases := []struct {
		sql  string
		want ExplainOptions
	}{
		{
			sql:  `EXPLAIN VERBOSE SELECT id FROM docs`,
			want: ExplainOptions{Verbose: true, Costs: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN ANALYSE SELECT id FROM docs`,
			want: ExplainOptions{Analyze: true, Costs: true, Timing: true, Summary: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN ANALYZE VERBOSE SELECT id FROM docs`,
			want: ExplainOptions{Analyze: true, Verbose: true, Costs: true, Timing: true, Summary: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN (SELECT id FROM one UNION SELECT id FROM two)`,
			want: ExplainOptions{Costs: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN ((SELECT id FROM one) UNION (SELECT id FROM two))`,
			want: ExplainOptions{Costs: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN (VALUES (1), (2))`,
			want: ExplainOptions{Costs: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN (TABLE docs)`,
			want: ExplainOptions{Costs: true, Format: ExplainFormatText},
		},
		{
			sql:  `EXPLAIN (WITH c AS (SELECT id FROM docs) SELECT id FROM c)`,
			want: ExplainOptions{Costs: true, Format: ExplainFormatText},
		},
	}
	for _, tc := range cases {
		stmt, err := ParseStatement(tc.sql)
		if err != nil {
			t.Errorf("ParseStatement(%q): %v", tc.sql, err)
			continue
		}
		if !stmt.Explain || stmt.Analyze != tc.want.Analyze || stmt.ExplainOptions != tc.want {
			t.Errorf("ParseStatement(%q): Explain=%v Analyze=%v Opts=%+v, want %+v",
				tc.sql, stmt.Explain, stmt.Analyze, stmt.ExplainOptions, tc.want)
		}
	}
}

func TestExplainOptionsAllFieldsAndDefaults(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want ExplainOptions
	}{
		{
			name: "all options enabled with yaml",
			sql:  `EXPLAIN (ANALYZE, VERBOSE, COSTS, SETTINGS, BUFFERS, WAL, TIMING, SUMMARY, FORMAT YAML) SELECT id FROM docs`,
			want: ExplainOptions{
				Analyze:    true,
				Verbose:    true,
				Costs:      true,
				Settings:   true,
				Buffers:    true,
				WAL:        true,
				Timing:     true,
				Summary:    true,
				Format:     ExplainFormatYAML,
				HasCosts:   true,
				HasTiming:  true,
				HasSummary: true,
			},
		},
		{
			name: "analyze buffers timing off format json",
			sql:  `EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) SELECT id FROM docs`,
			want: ExplainOptions{
				Analyze:   true,
				Costs:     true,
				Buffers:   true,
				Timing:    false,
				Summary:   true,
				Format:    ExplainFormatJSON,
				HasTiming: true,
			},
		},
		{
			name: "explicit costs off summary off without analyze",
			sql:  `EXPLAIN (COSTS OFF, SUMMARY FALSE, TIMING 0, WAL OFF, FORMAT XML) SELECT id FROM docs`,
			want: ExplainOptions{
				Costs:      false,
				Timing:     false,
				Summary:    false,
				WAL:        false,
				Format:     ExplainFormatXML,
				HasCosts:   true,
				HasTiming:  true,
				HasSummary: true,
			},
		},
		{
			name: "summary on without analyze",
			sql:  `EXPLAIN (SUMMARY) SELECT id FROM docs`,
			want: ExplainOptions{
				Costs:      true,
				Summary:    true,
				Format:     ExplainFormatText,
				HasSummary: true,
			},
		},
		{
			name: "buffers and settings without analyze",
			sql:  `EXPLAIN (BUFFERS, SETTINGS, FORMAT TEXT) SELECT id FROM docs`,
			want: ExplainOptions{
				Costs:    true,
				Settings: true,
				Buffers:  true,
				Format:   ExplainFormatText,
			},
		},
		{
			name: "case insensitive names and values",
			sql:  `explain (aNaLyZe tRuE, vErBoSe oN, cOsTs oFf, sEtTiNgS 1, bUfFeRs 0, wAl fAlSe, tImInG oFf, sUmMaRy 'on', fOrMaT 'jSoN') select id from docs`,
			want: ExplainOptions{
				Analyze:    true,
				Verbose:    true,
				Costs:      false,
				Settings:   true,
				Buffers:    false,
				WAL:        false,
				Timing:     false,
				Summary:    true,
				Format:     ExplainFormatJSON,
				HasCosts:   true,
				HasTiming:  true,
				HasSummary: true,
			},
		},
		{
			name: "boolean forms TRUE FALSE ON OFF 1 0 and quoted strings",
			sql:  `EXPLAIN (ANALYZE 'true', VERBOSE '1', COSTS '0', SETTINGS 'false', BUFFERS 'off', FORMAT 'yaml') SELECT id FROM docs`,
			want: ExplainOptions{
				Analyze:  true,
				Verbose:  true,
				Costs:    false,
				Settings: false,
				Buffers:  false,
				Timing:   true,
				Summary:  true,
				Format:   ExplainFormatYAML,
				HasCosts: true,
			},
		},
		{
			name: "analyse synonym in option list",
			sql:  `EXPLAIN (ANALYSE ON, FORMAT xml) SELECT id FROM docs`,
			want: ExplainOptions{
				Analyze: true,
				Costs:   true,
				Timing:  true,
				Summary: true,
				Format:  ExplainFormatXML,
			},
		},
		{
			name: "analyze false clears timing and summary defaults",
			sql:  `EXPLAIN (ANALYZE FALSE, TIMING FALSE) SELECT id FROM docs`,
			want: ExplainOptions{
				Analyze:   false,
				Costs:     true,
				Timing:    false,
				Summary:   false,
				Format:    ExplainFormatText,
				HasTiming: true,
			},
		},
		{
			name: "options before parenthesized query expression",
			sql:  `EXPLAIN (FORMAT JSON) (SELECT id FROM one UNION SELECT id FROM two)`,
			want: ExplainOptions{
				Costs:  true,
				Format: ExplainFormatJSON,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := ParseStatement(tc.sql)
			if err != nil {
				t.Fatalf("ParseStatement(%q): %v", tc.sql, err)
			}
			if !stmt.Explain || !stmt.ReturnsRows() {
				t.Fatalf("statement = %+v", stmt)
			}
			if stmt.Analyze != tc.want.Analyze {
				t.Fatalf("Analyze = %v, want %v", stmt.Analyze, tc.want.Analyze)
			}
			if stmt.ExplainOptions != tc.want {
				t.Fatalf("ExplainOptions = %+v, want %+v", stmt.ExplainOptions, tc.want)
			}
		})
	}
}

func TestExplainFormatString(t *testing.T) {
	cases := map[ExplainFormat]string{
		ExplainFormatText: "TEXT",
		ExplainFormatJSON: "JSON",
		ExplainFormatYAML: "YAML",
		ExplainFormatXML:  "XML",
	}
	for format, want := range cases {
		if got := format.String(); got != want {
			t.Errorf("ExplainFormat(%d).String() = %q, want %q", format, got, want)
		}
	}
	if ExplainFormatText != 0 {
		t.Fatalf("ExplainFormatText = %d, want 0", ExplainFormatText)
	}
}

func TestExplainOptionsTargets(t *testing.T) {
	mergeSQL := `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON)
		MERGE INTO t AS dst
		USING (VALUES (1, 'a')) AS src(id, tag)
		ON dst.id = src.id
		WHEN MATCHED THEN UPDATE SET tag = src.tag
		WHEN NOT MATCHED THEN INSERT (id, tag) VALUES (src.id, src.tag)`
	stmt, err := ParseStatement(mergeSQL)
	if err != nil {
		t.Fatalf("MERGE: %v", err)
	}
	if stmt.Kind != KindMerge || !stmt.Explain || !stmt.Analyze || !stmt.ReturnsRows() || stmt.Merge == nil {
		t.Fatalf("MERGE stmt = %+v", stmt)
	}
	if !stmt.ExplainOptions.Buffers || stmt.ExplainOptions.Format != ExplainFormatJSON || !stmt.ExplainOptions.Timing || !stmt.ExplainOptions.Summary {
		t.Fatalf("MERGE ExplainOptions = %+v", stmt.ExplainOptions)
	}

	queryTargets := []string{
		`EXPLAIN (FORMAT JSON) SELECT id FROM docs`,
		`EXPLAIN (FORMAT YAML) VALUES (1, 2)`,
		`EXPLAIN (FORMAT XML) TABLE docs`,
		`EXPLAIN (COSTS OFF) WITH c AS (SELECT id FROM docs) SELECT id FROM c`,
		`EXPLAIN (VERBOSE) (SELECT id FROM one UNION ALL SELECT id FROM two)`,
	}
	for _, src := range queryTargets {
		s, err := ParseStatement(src)
		if err != nil {
			t.Errorf("ParseStatement(%q): %v", src, err)
			continue
		}
		if s.Kind != KindSelect || !s.Explain || !s.ReturnsRows() || s.Select == nil {
			t.Errorf("ParseStatement(%q) = %+v", src, s)
		}
	}
}

func TestExplainOptionsRejectInvalid(t *testing.T) {
	cases := []struct {
		name     string
		sql      string
		contains string
	}{
		{"empty option list", `EXPLAIN () SELECT id FROM docs`, "cannot be empty"},
		{"trailing comma", `EXPLAIN (ANALYZE,) SELECT id FROM docs`, "expected EXPLAIN option name"},
		{"leading comma", `EXPLAIN (,ANALYZE) SELECT id FROM docs`, "expected EXPLAIN option name"},
		{"quoted option name", `EXPLAIN ("analyze") SELECT id FROM docs`, "expected EXPLAIN option name"},
		{"numeric option name", `EXPLAIN (1) SELECT id FROM docs`, "expected EXPLAIN option name"},
		{"unknown option", `EXPLAIN (BOGUS) SELECT id FROM docs`, "unrecognized EXPLAIN option"},
		{"duplicate option", `EXPLAIN (ANALYZE, ANALYZE) SELECT id FROM docs`, "conflicting or redundant"},
		{"duplicate option analyze/analyse", `EXPLAIN (ANALYZE, ANALYSE) SELECT id FROM docs`, "conflicting or redundant"},
		{"duplicate option case", `EXPLAIN (buffers, BUFFERS OFF) SELECT id FROM docs`, "conflicting or redundant"},
		{"duplicate format", `EXPLAIN (FORMAT JSON, FORMAT TEXT) SELECT id FROM docs`, "conflicting or redundant"},
		{"invalid bool ident", `EXPLAIN (ANALYZE MAYBE) SELECT id FROM docs`, "invalid value"},
		{"invalid bool number 2", `EXPLAIN (ANALYZE 2) SELECT id FROM docs`, "invalid value"},
		{"invalid bool number 00", `EXPLAIN (ANALYZE 00) SELECT id FROM docs`, "leading zero"},
		{"invalid bool string", `EXPLAIN (ANALYZE 'yes') SELECT id FROM docs`, "invalid value"},
		{"invalid bool quoted ident", `EXPLAIN (ANALYZE "true") SELECT id FROM docs`, "expected boolean value"},
		{"missing format value", `EXPLAIN (FORMAT) SELECT id FROM docs`, "FORMAT requires a value"},
		{"missing format value before comma", `EXPLAIN (FORMAT, ANALYZE) SELECT id FROM docs`, "FORMAT requires a value"},
		{"invalid format value", `EXPLAIN (FORMAT CSV) SELECT id FROM docs`, "unrecognized EXPLAIN FORMAT"},
		{"invalid format quoted ident", `EXPLAIN (FORMAT "json") SELECT id FROM docs`, "invalid EXPLAIN FORMAT value"},
		{"invalid format number", `EXPLAIN (FORMAT 1) SELECT id FROM docs`, "invalid EXPLAIN FORMAT value"},
		{"extra token after value", `EXPLAIN (ANALYZE 1 2) SELECT id FROM docs`, "expected ',' or ')'"},
		{"missing closing paren", `EXPLAIN (ANALYZE SELECT id FROM docs`, "invalid value"},
		{"timing bare without analyze", `EXPLAIN (TIMING) SELECT id FROM docs`, "TIMING requires ANALYZE"},
		{"timing true without analyze", `EXPLAIN (TIMING TRUE) SELECT id FROM docs`, "TIMING requires ANALYZE"},
		{"timing with analyze false", `EXPLAIN (ANALYZE FALSE, TIMING ON) SELECT id FROM docs`, "TIMING requires ANALYZE"},
		{"wal bare without analyze", `EXPLAIN (WAL) SELECT id FROM docs`, "WAL requires ANALYZE"},
		{"wal true without analyze", `EXPLAIN (WAL TRUE) SELECT id FROM docs`, "WAL requires ANALYZE"},
		{"wal with analyze off", `EXPLAIN (ANALYZE OFF, WAL 1) SELECT id FROM docs`, "WAL requires ANALYZE"},
		{"analyze shorthand followed by option list", `EXPLAIN ANALYZE (BUFFERS) SELECT id FROM docs`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stmt, err := ParseStatement(tc.sql)
			if err == nil {
				t.Fatalf("ParseStatement(%q) succeeded with %+v, want error", tc.sql, stmt)
			}
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("error = %T (%v), want *ParseError", err, err)
			}
			if tc.contains != "" && !strings.Contains(pe.Msg, tc.contains) {
				t.Fatalf("error %q does not contain %q", pe.Msg, tc.contains)
			}
		})
	}
}

func TestExplainRejectsWrites(t *testing.T) {
	for _, src := range []string{
		`EXPLAIN INSERT INTO docs VALUES (?)`,
		`EXPLAIN UPDATE docs SET a = 1`,
		`EXPLAIN DELETE FROM docs`,
		`EXPLAIN (ANALYZE) INSERT INTO docs VALUES (?)`,
		`EXPLAIN (FORMAT JSON) UPDATE docs SET a = 1`,
		`EXPLAIN (BUFFERS) DELETE FROM docs`,
	} {
		if _, err := ParseStatement(src); err == nil {
			t.Errorf("EXPLAIN accepted write %q", src)
		}
	}
}
