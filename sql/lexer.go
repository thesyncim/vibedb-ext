package sql

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// The hand-written lexer. It is hand-written rather than generated or
// regexp-driven for two reasons the repository already holds itself to: the
// root module has no third-party dependencies, and regexp would put a compiled
// automaton plus a per-match allocation on a path whose contract is zero
// steady-state allocation.

// A lexer scans src left to right. pos is the offset of the next unlexed byte.
type lexer struct {
	src            string
	pos            int
	cancel         func() error
	cancelErr      error
	nextCancelByte int
	tokens         uint
}

const (
	parserCancelByteInterval  = 4 << 10
	parserCancelTokenInterval = 256
)

func (lx *lexer) captureCancellation() bool {
	if lx.cancelErr != nil {
		return true
	}
	if err := lx.cancel(); err != nil {
		lx.cancelErr = err
		return true
	}
	return false
}

func (lx *lexer) cancelAtToken() bool {
	if lx.cancel == nil {
		return false
	}
	lx.tokens++
	return lx.tokens%parserCancelTokenInterval == 1 && lx.captureCancellation()
}

func (lx *lexer) cancelAtByte() bool {
	if lx.cancel == nil || lx.pos < lx.nextCancelByte {
		return false
	}
	lx.nextCancelByte = lx.pos + parserCancelByteInterval
	return lx.captureCancellation()
}

func (lx *lexer) canceledToken() token {
	return errorToken(lx.pos, "parsing canceled")
}

// next returns the token beginning at or after pos and advances past it.
func (lx *lexer) next() token {
	if lx.cancelAtToken() {
		return lx.canceledToken()
	}
	for {
		if lx.cancel == nil {
			i := lx.pos
			if simdLexEnabled && len(lx.src)-i >= 16 {
				i = skipSpaceSIMD(lx.src, i)
			} else {
				for i < len(lx.src) && byteClass[lx.src[i]] == spaceByte {
					i++
				}
			}
			lx.pos = i
		} else if !lx.skipSpace() {
			return lx.canceledToken()
		}
		if lx.pos >= len(lx.src) {
			return token{kind: tokEOF, pos: lx.pos}
		}
		c := lx.src[lx.pos]
		if c == '-' && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == '-' {
			if !lx.skipLineComment() {
				return lx.canceledToken()
			}
			continue
		}
		if c == '/' && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == '*' {
			if bad, ok := lx.skipBlockComment(); !ok {
				return bad
			}
			continue
		}
		break
	}

	start := lx.pos
	c := lx.src[lx.pos]
	switch {
	case (c == 'E' || c == 'e') && lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == '\'':
		return lx.lexEscapeString()
	case isIdentStart(c):
		return lx.lexIdent()
	case c == '$' && lx.pos+1 < len(lx.src) && (lx.src[lx.pos+1] == '$' || isIdentStart(lx.src[lx.pos+1])):
		return lx.lexDollarString()
	case c >= '0' && c <= '9':
		return lx.lexNumber()
	case c == '-' && lx.pos+1 < len(lx.src) && isDigit(lx.src[lx.pos+1]):
		// A leading '-' is part of the numeric literal rather than a unary
		// operator, because the engine's literal space is JSON's and a JSON
		// number carries its own sign. The scalar parser reinterprets such a
		// token as subtraction when it follows a completed left expression.
		return lx.lexNumber()
	case c == '\'':
		return lx.lexQuoted('\'', tokString)
	case c == '"':
		return lx.lexQuoted('"', tokQuotedIdent)
	}

	lx.pos++
	switch c {
	case '*':
		return token{kind: tokStar, pos: start}
	case '+':
		return token{kind: tokPlus, pos: start}
	case '-':
		if lx.accept('>') {
			if lx.accept('>') {
				return token{kind: tokJSONText, pos: start}
			}
			return token{kind: tokJSONArrow, pos: start}
		}
		if lx.pos+1 < len(lx.src) && lx.src[lx.pos] == '|' && lx.src[lx.pos+1] == '-' {
			lx.pos += 2
			return token{kind: tokRangeAdjacent, pos: start}
		}
		return token{kind: tokMinus, pos: start}
	case '/':
		return token{kind: tokSlash, pos: start}
	case '%':
		return token{kind: tokPercent, pos: start}
	case ',':
		return token{kind: tokComma, pos: start}
	case ';':
		return token{kind: tokSemicolon, pos: start}
	case '(':
		return token{kind: tokLParen, pos: start}
	case ')':
		return token{kind: tokRParen, pos: start}
	case '[':
		return token{kind: tokLBracket, pos: start}
	case ']':
		return token{kind: tokRBracket, pos: start}
	case '{':
		// A JSON document position consumes the complete object directly from
		// source text. Give its opener a constant token so looking ahead does
		// not format an "unexpected character" error that the JSON scanner
		// would immediately discard.
		return token{kind: tokLBrace, pos: start}
	case '.':
		return token{kind: tokDot, pos: start}
	case '?':
		if lx.accept('|') {
			return token{kind: tokJSONAnyKey, pos: start}
		}
		if lx.accept('&') {
			return token{kind: tokJSONAllKeys, pos: start}
		}
		return token{kind: tokParam, pos: start}
	case '=':
		// `==>` is the full-text match operator; a bare `=` stays equality
		// and `==` without `>` is refused rather than guessed at.
		if lx.accept('=') {
			if lx.accept('>') {
				return token{kind: tokMatch, pos: start}
			}
			return errorToken(start, "expected '>' after '=='; full-text match is spelled '==>'")
		}
		return token{kind: tokEq, pos: start}
	case '!':
		if lx.accept('=') {
			return token{kind: tokNe, pos: start}
		}
		if lx.accept('~') {
			if lx.accept('*') {
				return token{kind: tokRegexNotIMatch, pos: start}
			}
			return token{kind: tokRegexNotMatch, pos: start}
		}
		return errorToken(start, "expected '=' after '!'")
	case '<':
		if lx.accept('=') {
			if lx.accept('>') {
				return token{kind: tokVecCosineDist, pos: start}
			}
			return token{kind: tokLe, pos: start}
		}
		if lx.accept('>') {
			return token{kind: tokNe, pos: start}
		}
		if lx.accept('@') {
			return token{kind: tokContainedBy, pos: start}
		}
		if lx.accept('<') {
			return token{kind: tokLShift, pos: start}
		}
		if lx.pos+1 < len(lx.src) && lx.src[lx.pos] == '-' && lx.src[lx.pos+1] == '>' {
			lx.pos += 2
			return token{kind: tokVecL2Dist, pos: start}
		}
		if lx.pos+1 < len(lx.src) && lx.src[lx.pos] == '#' && lx.src[lx.pos+1] == '>' {
			lx.pos += 2
			return token{kind: tokVecInnerProduct, pos: start}
		}
		return token{kind: tokLt, pos: start}
	case '>':
		if lx.accept('=') {
			return token{kind: tokGe, pos: start}
		}
		if lx.accept('>') {
			return token{kind: tokRShift, pos: start}
		}
		return token{kind: tokGt, pos: start}
	case '@':
		if lx.accept('>') {
			return token{kind: tokContains, pos: start}
		}
		if lx.accept('@') {
			return token{kind: tokTSMatch, pos: start}
		}
		return errorToken(start, "expected '>' or '@' after '@'; containment is spelled '@>' and text-search match is '@@'")
	case '|':
		if lx.accept('|') {
			return token{kind: tokConcat, pos: start}
		}
		return token{kind: tokBitOr, pos: start}
	case ':':
		if lx.accept(':') {
			return token{kind: tokDoubleColon, pos: start}
		}
		return errorToken(start, "named parameters are not supported; use '?' placeholders")
	case '$':
		return errorToken(start, "numbered parameters are not supported; use '?' placeholders")
	case '&':
		if lx.accept('&') {
			return token{kind: tokOverlaps, pos: start}
		}
		if lx.accept('<') {
			return token{kind: tokRangeNotExtendRight, pos: start}
		}
		if lx.accept('>') {
			return token{kind: tokRangeNotExtendLeft, pos: start}
		}
		return token{kind: tokBitAnd, pos: start}
	case '#':
		if lx.accept('>') {
			if lx.accept('>') {
				return token{kind: tokJSONHashText, pos: start}
			}
			return token{kind: tokJSONHashArrow, pos: start}
		}
		return token{kind: tokBitXor, pos: start}
	case '^':
		return errorToken(start, "bitwise operators are not supported")
	case '~':
		if lx.accept('*') {
			return token{kind: tokRegexIMatch, pos: start}
		}
		return token{kind: tokRegexMatch, pos: start}
	}
	return errfToken(start, "unexpected character %q", string(rune(c)))
}

func (lx *lexer) skipSpace() bool {
	for lx.pos < len(lx.src) {
		if lx.cancelAtByte() {
			return false
		}
		if byteClass[lx.src[lx.pos]] != spaceByte {
			break
		}
		lx.pos++
	}
	return true
}

// skipLineComment consumes "-- ..." through the end of the line. The newline
// itself is left for skipSpace, so line counting in errors stays correct.
func (lx *lexer) skipLineComment() bool {
	lx.pos += 2
	if lx.cancel == nil {
		if j := strings.IndexByte(lx.src[lx.pos:], '\n'); j >= 0 {
			lx.pos += j
		} else {
			lx.pos = len(lx.src)
		}
		return true
	}
	for lx.pos < len(lx.src) && lx.src[lx.pos] != '\n' {
		if lx.cancelAtByte() {
			return false
		}
		lx.pos++
	}
	return true
}

// skipBlockComment consumes "/* ... */". Block comments do not nest, matching
// the SQL standard: nesting them would make an unterminated inner comment
// swallow the rest of a statement silently instead of being reported.
func (lx *lexer) lexDollarString() token {
	start := lx.pos
	i := start + 1
	for i < len(lx.src) && lx.src[i] != '$' {
		if !isIdentStart(lx.src[i]) && !isDigit(lx.src[i]) {
			lx.pos = start + 1
			return errorToken(start, "invalid dollar-quoted string tag")
		}
		i++
	}
	if i >= len(lx.src) || lx.src[i] != '$' {
		lx.pos = len(lx.src)
		return errorToken(start, "unterminated dollar-quoted string tag")
	}
	tag := lx.src[start : i+1]
	bodyStart := i + 1
	rel := strings.Index(lx.src[bodyStart:], tag)
	if rel < 0 {
		lx.pos = len(lx.src)
		return errorToken(start, "unterminated dollar-quoted string literal")
	}
	closeIdx := bodyStart + rel
	lx.pos = closeIdx + len(tag)
	return token{kind: tokString, text: lx.src[bodyStart:closeIdx], pos: start}
}

func (lx *lexer) lexEscapeString() token {
	start := lx.pos
	lx.pos += 2 // skip E'
	bodyStart := lx.pos
	var buf []byte
	for lx.pos < len(lx.src) {
		ch := lx.src[lx.pos]
		lx.pos++
		if ch == '\'' {
			if lx.pos < len(lx.src) && lx.src[lx.pos] == '\'' {
				if buf == nil {
					buf = append(buf, lx.src[bodyStart:lx.pos-1]...)
				}
				buf = append(buf, '\'')
				lx.pos++
				continue
			}
			if buf == nil {
				return token{kind: tokString, text: lx.src[bodyStart : lx.pos-1], pos: start}
			}
			return token{kind: tokString, text: string(buf), pos: start}
		}
		if ch == '\\' && lx.pos < len(lx.src) {
			if buf == nil {
				buf = append(buf, lx.src[bodyStart:lx.pos-1]...)
			}
			esc := lx.src[lx.pos]
			lx.pos++
			switch esc {
			case 'n':
				buf = append(buf, '\n')
			case 'r':
				buf = append(buf, '\r')
			case 't':
				buf = append(buf, '\t')
			case 'b':
				buf = append(buf, '\b')
			case 'f':
				buf = append(buf, '\f')
			case '\\', '\'':
				buf = append(buf, esc)
			case 'x':
				if lx.pos < len(lx.src) {
					if d0, ok := hexDigitVal(lx.src[lx.pos]); ok {
						lx.pos++
						val := d0
						if lx.pos < len(lx.src) {
							if d1, ok := hexDigitVal(lx.src[lx.pos]); ok {
								lx.pos++
								val = (val << 4) | d1
							}
						}
						buf = append(buf, byte(val))
						continue
					}
				}
				buf = append(buf, esc)
			case 'u':
				escPos := lx.pos - 2
				cp, ok := lx.scanHexEscape(4)
				if !ok {
					return errorToken(escPos, "invalid Unicode escape")
				}
				if cp == 0 {
					return errorToken(escPos, "invalid Unicode escape value")
				}
				if cp >= 0xDC00 && cp <= 0xDFFF {
					return errorToken(escPos, "invalid Unicode surrogate pair")
				}
				r := rune(cp)
				if cp >= 0xD800 && cp <= 0xDBFF {
					loPos := lx.pos
					if lx.pos+2 > len(lx.src) || lx.src[lx.pos] != '\\' || lx.src[lx.pos+1] != 'u' {
						return errorToken(loPos, "invalid Unicode surrogate pair")
					}
					lx.pos += 2
					lo, ok := lx.scanHexEscape(4)
					if !ok {
						return errorToken(loPos, "invalid Unicode escape")
					}
					if lo < 0xDC00 || lo > 0xDFFF {
						return errorToken(loPos, "invalid Unicode surrogate pair")
					}
					r = 0x10000 + ((rune(cp) - 0xD800) << 10) + (rune(lo) - 0xDC00)
				}
				buf = utf8.AppendRune(buf, r)
			case 'U':
				escPos := lx.pos - 2
				cp, ok := lx.scanHexEscape(8)
				if !ok {
					return errorToken(escPos, "invalid Unicode escape")
				}
				if cp == 0 || cp > utf8.MaxRune {
					return errorToken(escPos, "invalid Unicode escape value")
				}
				if cp >= 0xD800 && cp <= 0xDFFF {
					return errorToken(escPos, "invalid Unicode surrogate pair")
				}
				buf = utf8.AppendRune(buf, rune(cp))
			case '0', '1', '2', '3', '4', '5', '6', '7':
				val := int(esc - '0')
				for range 2 {
					if lx.pos >= len(lx.src) {
						break
					}
					d := lx.src[lx.pos]
					if d < '0' || d > '7' {
						break
					}
					val = val*8 + int(d-'0')
					lx.pos++
				}
				buf = append(buf, byte(val))
			default:
				buf = append(buf, esc)
			}
			continue
		}
		if buf != nil {
			buf = append(buf, ch)
		}
	}
	return errorToken(start, "unterminated escape string literal")
}

func (lx *lexer) skipBlockComment() (token, bool) {
	start := lx.pos
	lx.pos += 2
	depth := 1
	src := lx.src
	for lx.pos+1 < len(src) {
		if lx.cancel != nil && lx.cancelAtByte() {
			return lx.canceledToken(), false
		}
		c := src[lx.pos]
		if c == '/' && src[lx.pos+1] == '*' {
			depth++
			lx.pos += 2
			continue
		}
		if c == '*' && src[lx.pos+1] == '/' {
			depth--
			lx.pos += 2
			if depth == 0 {
				return token{}, true
			}
			continue
		}
		lx.pos++
	}
	lx.pos = len(src)
	return errorToken(start, "unterminated block comment"), false
}

// accept consumes the next byte when it is c.
func (lx *lexer) accept(c byte) bool {
	if lx.pos < len(lx.src) && lx.src[lx.pos] == c {
		lx.pos++
		return true
	}
	return false
}

func (lx *lexer) lexIdent() token {
	start := lx.pos
	if lx.cancel == nil {
		i := start + 1
		if simdLexEnabled && len(lx.src)-i >= 16 {
			i = scanIdentSIMD(lx.src, i)
		} else {
			for i < len(lx.src) && isIdentPart(lx.src[i]) {
				i++
			}
		}
		lx.pos = i
	} else {
		for lx.pos < len(lx.src) && isIdentPart(lx.src[lx.pos]) {
			if lx.cancelAtByte() {
				return lx.canceledToken()
			}
			lx.pos++
		}
	}
	text := lx.src[start:lx.pos]
	return token{kind: tokIdent, kw: keywordOf(text), text: text, pos: start}
}

// lexQuoted scans a quoted run closed by quote, where a doubled quote stands
// for one literal quote — SQL's rule for both '...' strings and "..."
// identifiers. The returned text is the undecoded body; esc records whether a
// doubled quote was seen, so the parser decodes only the rare literal that
// needs it.
func (lx *lexer) lexQuoted(quote byte, kind tokenKind) token {
	start := lx.pos
	lx.pos++ // opening quote
	body := lx.pos
	escaped := false
	for lx.pos < len(lx.src) {
		if lx.cancel == nil {
			j := strings.IndexByte(lx.src[lx.pos:], quote)
			if j < 0 {
				lx.pos = len(lx.src)
				break
			}
			lx.pos += j
		} else {
			if lx.cancelAtByte() {
				return lx.canceledToken()
			}
			if lx.src[lx.pos] != quote {
				lx.pos++
				continue
			}
		}
		if lx.pos+1 < len(lx.src) && lx.src[lx.pos+1] == quote {
			escaped = true
			lx.pos += 2
			continue
		}
		text := lx.src[body:lx.pos]
		lx.pos++ // closing quote
		return token{kind: kind, text: text, pos: start, esc: escaped}
	}
	if quote == '\'' {
		return errorToken(start, "unterminated string literal")
	}
	return errorToken(start, "unterminated quoted identifier")
}

// lexNumber scans a numeric literal, supporting PostgreSQL integer radix
// literals (0x/0o/0b) and '_' digit separators in addition to JSON numbers.
func (lx *lexer) lexNumber() token {
	start := lx.pos
	lx.accept('-')
	intStart := lx.pos
	if intStart+1 < len(lx.src) && lx.src[intStart] == '0' {
		switch lx.src[intStart+1] {
		case 'x', 'X':
			return lx.lexRadixNumber(start, intStart+2, "hexadecimal", "0x", isHexDigit)
		case 'o', 'O':
			return lx.lexRadixNumber(start, intStart+2, "octal", "0o", isOctDigit)
		case 'b', 'B':
			return lx.lexRadixNumber(start, intStart+2, "binary", "0b", isBinDigit)
		}
	}
	if lx.cancel == nil && simdLexEnabled && len(lx.src)-lx.pos >= 16 {
		lx.pos = scanDigitsSIMD(lx.src, lx.pos)
	} else {
		for lx.pos < len(lx.src) && isDigit(lx.src[lx.pos]) {
			if lx.cancelAtByte() {
				return lx.canceledToken()
			}
			lx.pos++
		}
	}
	switch {
	case lx.pos == intStart:
		return errorToken(start, "expected a digit in numeric literal")
	case lx.pos-intStart > 1 && lx.src[intStart] == '0':
		return errorToken(start, "numeric literal has a leading zero")
	}
	if bad, ok := lx.scanDecimalUnderscoreTail(); !ok {
		return bad
	}
	if lx.pos < len(lx.src) && lx.src[lx.pos] == '.' {
		lx.pos++
		fracStart := lx.pos
		for lx.pos < len(lx.src) && isDigit(lx.src[lx.pos]) {
			if lx.cancelAtByte() {
				return lx.canceledToken()
			}
			lx.pos++
		}
		if lx.pos == fracStart {
			return errorToken(start, "expected a digit after '.' in numeric literal")
		}
		if bad, ok := lx.scanDecimalUnderscoreTail(); !ok {
			return bad
		}
	}
	if lx.pos < len(lx.src) && (lx.src[lx.pos] == 'e' || lx.src[lx.pos] == 'E') {
		lx.pos++
		if lx.pos < len(lx.src) && (lx.src[lx.pos] == '+' || lx.src[lx.pos] == '-') {
			lx.pos++
		}
		expStart := lx.pos
		for lx.pos < len(lx.src) && isDigit(lx.src[lx.pos]) {
			if lx.cancelAtByte() {
				return lx.canceledToken()
			}
			lx.pos++
		}
		if lx.pos == expStart {
			return errorToken(start, "expected a digit in the exponent of a numeric literal")
		}
		if bad, ok := lx.scanDecimalUnderscoreTail(); !ok {
			return bad
		}
	}
	// A number butted against an identifier ("1abc") is a typo, not two
	// tokens: silently lexing it as 1 followed by abc would turn a mistyped
	// literal into a confusing error somewhere else in the statement.
	if lx.pos < len(lx.src) && isIdentStart(lx.src[lx.pos]) {
		return errorToken(lx.pos, "unexpected character after a numeric literal")
	}
	return token{kind: tokNumber, text: lx.src[start:lx.pos], pos: start}
}

func (lx *lexer) scanDecimalUnderscoreTail() (token, bool) {
	for lx.pos < len(lx.src) && lx.src[lx.pos] == '_' {
		if lx.cancelAtByte() {
			return lx.canceledToken(), false
		}
		underscorePos := lx.pos
		lx.pos++
		digitStart := lx.pos
		for lx.pos < len(lx.src) && isDigit(lx.src[lx.pos]) {
			if lx.cancelAtByte() {
				return lx.canceledToken(), false
			}
			lx.pos++
		}
		if lx.pos == digitStart {
			return errorToken(underscorePos, "expected a digit after '_' in numeric literal"), false
		}
	}
	return token{}, true
}

func (lx *lexer) lexRadixNumber(start, body int, name, prefix string, valid func(byte) bool) token {
	lx.pos = body
	if lx.pos < len(lx.src) && lx.src[lx.pos] == '_' {
		underscorePos := lx.pos
		lx.pos++
		if lx.pos >= len(lx.src) || !valid(lx.src[lx.pos]) {
			return errorToken(underscorePos, "expected a "+name+" digit after '_'")
		}
	}
	digitStart := lx.pos
	for lx.pos < len(lx.src) {
		if lx.cancelAtByte() {
			return lx.canceledToken()
		}
		c := lx.src[lx.pos]
		if valid(c) {
			lx.pos++
			continue
		}
		if c == '_' {
			if lx.pos == digitStart {
				break
			}
			underscorePos := lx.pos
			lx.pos++
			if lx.pos >= len(lx.src) || !valid(lx.src[lx.pos]) {
				return errorToken(underscorePos, "expected a "+name+" digit after '_'")
			}
			continue
		}
		break
	}
	if lx.pos == digitStart {
		return errorToken(start, "expected a "+name+" digit after '"+prefix+"'")
	}
	if lx.pos < len(lx.src) && isIdentPart(lx.src[lx.pos]) {
		return errorToken(lx.pos, "unexpected character after a numeric literal")
	}
	return token{kind: tokNumber, text: lx.src[start:lx.pos], pos: start}
}

func (lx *lexer) scanHexEscape(digits int) (uint32, bool) {
	if lx.pos+digits > len(lx.src) {
		return 0, false
	}
	var val uint32
	for range digits {
		d, ok := hexDigitVal(lx.src[lx.pos])
		if !ok {
			return 0, false
		}
		val = (val << 4) | d
		lx.pos++
	}
	return val, true
}

func hexDigitVal(c byte) (uint32, bool) {
	switch {
	case c >= '0' && c <= '9':
		return uint32(c - '0'), true
	case c >= 'a' && c <= 'f':
		return uint32(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return uint32(c-'A') + 10, true
	default:
		return 0, false
	}
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}
func isOctDigit(c byte) bool { return c >= '0' && c <= '7' }
func isBinDigit(c byte) bool { return c == '0' || c == '1' }

func errorToken(pos int, msg string) token {
	return token{kind: tokError, text: msg, pos: pos}
}

func errfToken(pos int, format string, args ...any) token {
	return token{kind: tokError, text: fmt.Sprintf(format, args...), pos: pos}
}

const (
	spaceByte = 1 << iota
	identStartByte
	identPartByte
)

// Admission validates UTF-8 before lexing. All bytes of a multibyte rune
// therefore belong to the same unquoted identifier.
var byteClass = func() [256]byte {
	var table [256]byte
	for i := range table {
		c := byte(i)
		switch {
		case c == ' ' || c >= '\t' && c <= '\r':
			table[i] = spaceByte
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80:
			table[i] = identStartByte | identPartByte
		case isDigit(c):
			table[i] = identPartByte
		}
	}
	return table
}()

func isIdentStart(c byte) bool { return byteClass[c]&identStartByte != 0 }
func isIdentPart(c byte) bool  { return byteClass[c]&identPartByte != 0 }
func isDigit(c byte) bool      { return c >= '0' && c <= '9' }

func skipSpaceScalar(src string, i int) int {
	for i < len(src) && byteClass[src[i]] == spaceByte {
		i++
	}
	return i
}

func scanIdentScalar(src string, i int) int {
	for i < len(src) && isIdentPart(src[i]) {
		i++
	}
	return i
}

func scanDigitsScalar(src string, i int) int {
	for i < len(src) && isDigit(src[i]) {
		i++
	}
	return i
}
