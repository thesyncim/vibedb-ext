package pgdump

import (
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/thesyncim/vibekit/textscan"
)

type progressReporter struct {
	cfg   Options
	sr    *StreamReader
	stats *Stats
	start time.Time
	last  time.Time
}

func (pr *progressReporter) report(table string, force bool) {
	if pr.cfg.OnProgress == nil {
		return
	}
	now := time.Now()
	if !force && pr.cfg.ProgressInterval > 0 && now.Sub(pr.last) < pr.cfg.ProgressInterval {
		return
	}
	pr.last = now
	pr.cfg.OnProgress(Progress{
		Table:        table,
		Statements:   pr.stats.Statements,
		CopyTables:   pr.stats.CopyTables,
		RowsImported: pr.stats.RowsImported,
		BytesRead:    pr.sr.BytesRead(),
		Elapsed:      now.Sub(pr.start),
	})
}

func maybeSkipUnsupported(cfg Options, stats *Stats, sqlText string, execErr error) bool {
	if !cfg.SkipUnsupported || !IsSkippableDumpError(sqlText, execErr) {
		return false
	}
	stats.SkippedStatements++
	if cfg.OnSkipped != nil {
		cfg.OnSkipped(sqlText, execErr)
	}
	return true
}

// IsSkippableDumpError reports whether a failed pg_dump statement may be
// skipped under WithSkipUnsupported(true). It matches PostgreSQL SQLSTATE
// 0A000 (feature_not_supported) on *PGError or any error exposing
// SQLState() string, as well as known optional policy/rule/privilege DDL.
func IsSkippableDumpError(sqlText string, err error) bool {
	if err == nil {
		return false
	}
	var pgErr *PGError
	if errors.As(err, &pgErr) && pgErr.Code == "0A000" {
		return true
	}
	var stateErr interface{ SQLState() string }
	if errors.As(err, &stateErr) && stateErr.SQLState() == "0A000" {
		return true
	}
	trimmed := strings.TrimSpace(sqlText)
	return hasPrefixFoldASCII(trimmed, "CREATE POLICY") ||
		hasPrefixFoldASCII(trimmed, "ALTER POLICY") ||
		hasPrefixFoldASCII(trimmed, "DROP POLICY") ||
		hasPrefixFoldASCII(trimmed, "CREATE RULE") ||
		hasPrefixFoldASCII(trimmed, "GRANT ") ||
		hasPrefixFoldASCII(trimmed, "REVOKE ") ||
		hasPrefixFoldASCII(trimmed, "ALTER DEFAULT PRIVILEGES") ||
		hasPrefixFoldASCII(trimmed, "SECURITY LABEL")
}

// TruncateSnippet trims whitespace and truncates s to at most maxLen bytes.
func TruncateSnippet(s string, maxLen int) string {
	return truncateSnippet(s, maxLen)
}

func truncateSnippet(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func appendLowerASCII(dst []byte, s string) []byte {
	dst = dst[:0]
	for i := range len(s) {
		dst = append(dst, textscan.Lower(s[i]))
	}
	return dst
}

func hasPrefixFoldASCII(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := range len(prefix) {
		if textscan.Lower(s[i]) != textscan.Lower(prefix[i]) {
			return false
		}
	}
	return true
}

func lowerASCIIIfNeeded(s string) string {
	for i := range len(s) {
		c := s[i]
		if c >= utf8.RuneSelf {
			return strings.ToLower(s)
		}
		if c >= 'A' && c <= 'Z' {
			var buf [64]byte
			out := buf[:0]
			if len(s) > len(buf) {
				out = make([]byte, 0, len(s))
			}
			out = append(out, s[:i]...)
			for j := i; j < len(s); j++ {
				ch := s[j]
				if ch >= utf8.RuneSelf {
					return strings.ToLower(s)
				}
				if ch >= 'A' && ch <= 'Z' {
					ch += 'a' - 'A'
				}
				out = append(out, ch)
			}
			return string(out)
		}
	}
	return s
}
