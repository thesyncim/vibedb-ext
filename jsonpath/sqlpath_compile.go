package jsonpath

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/thesyncim/vibejson"
)

const (
	maxSQLPathDepth = 128
	maxSQLPathNodes = 4096
)

// SQLPath is a compiled PostgreSQL SQL/JSON path expression suitable for
// repeated zero-allocation evaluation across JSON/JSONB documents.
type SQLPath struct {
	strict   bool
	root     int32
	nodes    []sqlPathNode
	args     []int32
	subs     []sqlPathSubscript
	regexes  []*regexp.Regexp
	raw      []byte
	source   []byte
	compiled bool
}

// Clear resets p while retaining its backing storage for reuse.
func (p *SQLPath) Clear() {
	if p == nil {
		return
	}
	clear(p.regexes)
	p.strict = false
	p.root = -1
	p.nodes = p.nodes[:0]
	p.args = p.args[:0]
	p.subs = p.subs[:0]
	p.regexes = p.regexes[:0]
	p.raw = p.raw[:0]
	p.source = p.source[:0]
	p.compiled = false
}

// MatchesSource reports whether p is already compiled for exact source bytes.
func (p *SQLPath) MatchesSource(expr []byte) bool {
	return p != nil && p.compiled && bytes.Equal(p.source, expr)
}

type sqlPathKind uint8

const (
	spRoot sqlPathKind = iota
	spCurrent
	spLast
	spNull
	spBool
	spNumber
	spString
	spMember
	spWildMember
	spWildRecursive
	spSubscript
	spWildSubscript
	spFilter
	spMethod
	spNot
	spAnd
	spOr
	spIsUnknown
	spExists
	spStartsWith
	spLikeRegex
	spCmp
	spAdd
	spSub
	spMul
	spDiv
	spMod
	spPos
	spNeg
)

type sqlPathCmpOp uint8

const (
	spCmpEq sqlPathCmpOp = iota
	spCmpNe
	spCmpLt
	spCmpLe
	spCmpGt
	spCmpGe
)

type sqlPathMethod uint8

const (
	spMethodType sqlPathMethod = iota
	spMethodSize
	spMethodAbs
	spMethodFloor
	spMethodCeiling
	spMethodDouble
)

type sqlPathSubscript struct {
	from int32
	to   int32 // -1 when single index
}

type sqlPathNode struct {
	kind     sqlPathKind
	op       uint8 // sqlPathCmpOp or sqlPathMethod or bool (0/1)
	left     int32
	right    int32
	rawOff   int32
	rawLen   int32
	extraOff int32 // args/subs start or regex index
	extraLen int32
}

// CompileSQLPath compiles expr into a reusable SQLPath.
func CompileSQLPath(expr []byte) (*SQLPath, error) {
	var p SQLPath
	if err := CompileSQLPathInto(&p, expr); err != nil {
		return nil, err
	}
	return &p, nil
}

// CompileSQLPathInto compiles expr into dst, reusing dst's backing slices.
func CompileSQLPathInto(dst *SQLPath, expr []byte) error {
	dst.Clear()
	parser := sqlPathParser{
		src: expr,
		dst: dst,
	}
	parser.skipWS()
	if parser.matchKeyword("lax") {
		dst.strict = false
	} else if parser.matchKeyword("strict") {
		dst.strict = true
	}
	root, err := parser.parseOr()
	if err != nil {
		dst.Clear()
		return err
	}
	parser.skipWS()
	if parser.pos < len(parser.src) {
		dst.Clear()
		return parser.errf("unexpected token at byte %d", parser.pos)
	}
	dst.root = root
	dst.source = append(dst.source[:0], expr...)
	dst.compiled = true
	return nil
}

type sqlPathParser struct {
	src      []byte
	pos      int
	depth    int
	inFilter int
	inSub    int
	dst      *SQLPath
}

func (p *sqlPathParser) errf(format string, args ...any) error {
	return fmt.Errorf("jsonpath: "+format, args...)
}

func (p *sqlPathParser) addNode(n sqlPathNode) (int32, error) {
	if len(p.dst.nodes) >= maxSQLPathNodes {
		return -1, p.errf("expression exceeds node limit (%d)", maxSQLPathNodes)
	}
	idx := int32(len(p.dst.nodes))
	p.dst.nodes = append(p.dst.nodes, n)
	return idx, nil
}

func (p *sqlPathParser) addRaw(b []byte) (int32, int32) {
	off := int32(len(p.dst.raw))
	p.dst.raw = append(p.dst.raw, b...)
	return off, int32(len(b))
}

func (p *sqlPathParser) skipWS() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r', '\f':
			p.pos++
		case '/':
			if p.pos+1 < len(p.src) && p.src[p.pos+1] == '*' {
				end := bytes.Index(p.src[p.pos+2:], []byte("*/"))
				if end < 0 {
					return
				}
				p.pos += 2 + end + 2
				continue
			}
			return
		default:
			return
		}
	}
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b >= 0x80
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || b == '$'
}

func asciiLower(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func (p *sqlPathParser) matchKeyword(kw string) bool {
	p.skipWS()
	end := p.pos + len(kw)
	if end > len(p.src) {
		return false
	}
	for i := range len(kw) {
		if asciiLower(p.src[p.pos+i]) != asciiLower(kw[i]) {
			return false
		}
	}
	if end < len(p.src) && isIdentPart(p.src[end]) {
		return false
	}
	p.pos = end
	return true
}

func (p *sqlPathParser) matchBytes(lit string) bool {
	p.skipWS()
	if p.pos+len(lit) > len(p.src) {
		return false
	}
	for i := range len(lit) {
		if p.src[p.pos+i] != lit[i] {
			return false
		}
	}
	p.pos += len(lit)
	return true
}

func (p *sqlPathParser) enter() error {
	p.depth++
	if p.depth > maxSQLPathDepth {
		return p.errf("expression nesting exceeds depth limit (%d)", maxSQLPathDepth)
	}
	return nil
}

func (p *sqlPathParser) leave() {
	p.depth--
}

func (p *sqlPathParser) parseOr() (int32, error) {
	if err := p.enter(); err != nil {
		return -1, err
	}
	defer p.leave()
	left, err := p.parseAnd()
	if err != nil {
		return -1, err
	}
	for p.matchBytes("||") {
		right, err := p.parseAnd()
		if err != nil {
			return -1, err
		}
		left, err = p.addNode(sqlPathNode{kind: spOr, left: left, right: right})
		if err != nil {
			return -1, err
		}
	}
	return left, nil
}

func (p *sqlPathParser) parseAnd() (int32, error) {
	left, err := p.parseNot()
	if err != nil {
		return -1, err
	}
	for p.matchBytes("&&") {
		right, err := p.parseNot()
		if err != nil {
			return -1, err
		}
		left, err = p.addNode(sqlPathNode{kind: spAnd, left: left, right: right})
		if err != nil {
			return -1, err
		}
	}
	return left, nil
}

func (p *sqlPathParser) parseNot() (int32, error) {
	p.skipWS()
	if p.pos < len(p.src) && p.src[p.pos] == '!' {
		if p.pos+1 >= len(p.src) || p.src[p.pos+1] != '=' {
			p.pos++
			p.skipWS()
			var inner int32
			var err error
			if p.matchBytes("(") {
				inner, err = p.parseOr()
				if err != nil {
					return -1, err
				}
				if !p.matchBytes(")") {
					return -1, p.errf("expected ')' at byte %d", p.pos)
				}
			} else if p.matchKeyword("exists") {
				inner, err = p.parseExistsBody()
				if err != nil {
					return -1, err
				}
			} else {
				return -1, p.errf("syntax error at byte %d after '!'", p.pos)
			}
			return p.addNode(sqlPathNode{kind: spNot, left: inner, right: -1})
		}
	}
	return p.parsePredicate()
}

func (p *sqlPathParser) parseExistsBody() (int32, error) {
	if !p.matchBytes("(") {
		return -1, p.errf("expected '(' after exists at byte %d", p.pos)
	}
	inner, err := p.parseOr()
	if err != nil {
		return -1, err
	}
	if !p.matchBytes(")") {
		return -1, p.errf("expected ')' after exists(...) at byte %d", p.pos)
	}
	return p.addNode(sqlPathNode{kind: spExists, left: inner, right: -1})
}

func (p *sqlPathParser) parsePredicate() (int32, error) {
	left, err := p.parseAdd()
	if err != nil {
		return -1, err
	}
	p.skipWS()
	switch {
	case p.matchBytes("=="):
		return p.parseCmpTail(left, spCmpEq)
	case p.matchBytes("!="), p.matchBytes("<>"):
		return p.parseCmpTail(left, spCmpNe)
	case p.matchBytes("<="):
		return p.parseCmpTail(left, spCmpLe)
	case p.matchBytes(">="):
		return p.parseCmpTail(left, spCmpGe)
	case p.matchBytes("<"):
		return p.parseCmpTail(left, spCmpLt)
	case p.matchBytes(">"):
		return p.parseCmpTail(left, spCmpGt)
	case p.matchKeyword("starts"):
		if !p.matchKeyword("with") {
			return -1, p.errf("expected 'with' after 'starts' at byte %d", p.pos)
		}
		right, err := p.parseStringNode()
		if err != nil {
			return -1, err
		}
		return p.addNode(sqlPathNode{kind: spStartsWith, left: left, right: right})
	case p.matchKeyword("like_regex"):
		pat, err := p.parseDecodedString()
		if err != nil {
			return -1, err
		}
		var flags []byte
		if p.matchKeyword("flag") {
			flags, err = p.parseDecodedString()
			if err != nil {
				return -1, err
			}
		}
		re, err := compileJSONPathRegex(string(pat), string(flags))
		if err != nil {
			return -1, p.errf("invalid like_regex pattern: %v", err)
		}
		reIdx := int32(len(p.dst.regexes))
		p.dst.regexes = append(p.dst.regexes, re)
		return p.addNode(sqlPathNode{kind: spLikeRegex, left: left, right: -1, extraOff: reIdx})
	case p.matchKeyword("is"):
		if !p.matchKeyword("unknown") {
			return -1, p.errf("expected 'unknown' after 'is' at byte %d", p.pos)
		}
		return p.addNode(sqlPathNode{kind: spIsUnknown, left: left, right: -1})
	default:
		return left, nil
	}
}

func (p *sqlPathParser) parseCmpTail(left int32, op sqlPathCmpOp) (int32, error) {
	right, err := p.parseAdd()
	if err != nil {
		return -1, err
	}
	return p.addNode(sqlPathNode{kind: spCmp, op: uint8(op), left: left, right: right})
}

func compileJSONPathRegex(pat, flags string) (*regexp.Regexp, error) {
	var b strings.Builder
	if flags != "" {
		b.WriteString("(?")
		for i := range len(flags) {
			switch flags[i] {
			case 'i', 'm', 's':
				b.WriteByte(flags[i])
			case 'q':
				return regexp.Compile(regexp.QuoteMeta(pat))
			case 'x':
				return nil, fmt.Errorf("unsupported like_regex flag %q", string(flags[i]))
			default:
				return nil, fmt.Errorf("invalid like_regex flag %q", string(flags[i]))
			}
		}
		b.WriteByte(')')
	}
	b.WriteString(pat)
	return regexp.Compile(b.String())
}

func (p *sqlPathParser) parseAdd() (int32, error) {
	left, err := p.parseMul()
	if err != nil {
		return -1, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			return left, nil
		}
		var kind sqlPathKind
		switch p.src[p.pos] {
		case '+':
			kind = spAdd
		case '-':
			kind = spSub
		default:
			return left, nil
		}
		p.pos++
		right, err := p.parseMul()
		if err != nil {
			return -1, err
		}
		left, err = p.addNode(sqlPathNode{kind: kind, left: left, right: right})
		if err != nil {
			return -1, err
		}
	}
}

func (p *sqlPathParser) parseMul() (int32, error) {
	left, err := p.parseUnary()
	if err != nil {
		return -1, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			return left, nil
		}
		var kind sqlPathKind
		switch p.src[p.pos] {
		case '*':
			kind = spMul
		case '/':
			kind = spDiv
		case '%':
			kind = spMod
		default:
			return left, nil
		}
		p.pos++
		right, err := p.parseUnary()
		if err != nil {
			return -1, err
		}
		left, err = p.addNode(sqlPathNode{kind: kind, left: left, right: right})
		if err != nil {
			return -1, err
		}
	}
}

func (p *sqlPathParser) parseUnary() (int32, error) {
	p.skipWS()
	if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
		ch := p.src[p.pos]
		p.pos++
		child, err := p.parseUnary()
		if err != nil {
			return -1, err
		}
		kind := spPos
		if ch == '-' {
			kind = spNeg
		}
		return p.addNode(sqlPathNode{kind: kind, left: child, right: -1})
	}
	return p.parsePostfix()
}

func (p *sqlPathParser) parsePostfix() (int32, error) {
	expr, err := p.parsePrimary()
	if err != nil {
		return -1, err
	}
	for {
		p.skipWS()
		if p.pos >= len(p.src) {
			return expr, nil
		}
		switch p.src[p.pos] {
		case '.':
			p.pos++
			p.skipWS()
			if p.pos >= len(p.src) {
				return -1, p.errf("expected accessor after '.' at byte %d", p.pos)
			}
			if p.src[p.pos] == '*' {
				p.pos++
				if p.pos < len(p.src) && p.src[p.pos] == '*' {
					p.pos++
					expr, err = p.addNode(sqlPathNode{kind: spWildRecursive, left: expr, right: -1})
				} else {
					expr, err = p.addNode(sqlPathNode{kind: spWildMember, left: expr, right: -1})
				}
				if err != nil {
					return -1, err
				}
				continue
			}
			if p.src[p.pos] == '"' {
				key, err := p.parseDecodedString()
				if err != nil {
					return -1, err
				}
				off, n := p.addRaw(key)
				expr, err = p.addNode(sqlPathNode{kind: spMember, left: expr, right: -1, rawOff: off, rawLen: n})
				if err != nil {
					return -1, err
				}
				continue
			}
			name := p.scanIdent()
			if len(name) == 0 {
				return -1, p.errf("expected member name after '.' at byte %d", p.pos)
			}
			p.skipWS()
			if p.pos < len(p.src) && p.src[p.pos] == '(' {
				method, ok := lookupSQLPathMethod(name)
				if !ok {
					return -1, p.errf("unsupported method .%s()", string(name))
				}
				p.pos++
				if !p.matchBytes(")") {
					return -1, p.errf("expected ')' after .%s()", string(name))
				}
				expr, err = p.addNode(sqlPathNode{kind: spMethod, op: uint8(method), left: expr, right: -1})
				if err != nil {
					return -1, err
				}
				continue
			}
			off, n := p.addRaw(name)
			expr, err = p.addNode(sqlPathNode{kind: spMember, left: expr, right: -1, rawOff: off, rawLen: n})
			if err != nil {
				return -1, err
			}
		case '[':
			p.pos++
			p.skipWS()
			if p.matchBytes("*") {
				if !p.matchBytes("]") {
					return -1, p.errf("expected ']' after '[*'")
				}
				expr, err = p.addNode(sqlPathNode{kind: spWildSubscript, left: expr, right: -1})
				if err != nil {
					return -1, err
				}
				continue
			}
			p.inSub++
			var subsStack [4]sqlPathSubscript
			subs := subsStack[:0]
			for {
				from, err := p.parseAdd()
				if err != nil {
					p.inSub--
					return -1, err
				}
				to := int32(-1)
				if p.matchKeyword("to") {
					to, err = p.parseAdd()
					if err != nil {
						p.inSub--
						return -1, err
					}
				}
				subs = append(subs, sqlPathSubscript{from: from, to: to})
				if !p.matchBytes(",") {
					break
				}
			}
			p.inSub--
			if !p.matchBytes("]") {
				return -1, p.errf("expected ']' at byte %d", p.pos)
			}
			subOff := int32(len(p.dst.subs))
			p.dst.subs = append(p.dst.subs, subs...)
			expr, err = p.addNode(sqlPathNode{kind: spSubscript, left: expr, right: -1, extraOff: subOff, extraLen: int32(len(subs))})
			if err != nil {
				return -1, err
			}
		case '?':
			p.pos++
			if !p.matchBytes("(") {
				return -1, p.errf("expected '(' after '?' at byte %d", p.pos)
			}
			p.inFilter++
			pred, err := p.parseOr()
			p.inFilter--
			if err != nil {
				return -1, err
			}
			if !p.matchBytes(")") {
				return -1, p.errf("expected ')' after filter predicate at byte %d", p.pos)
			}
			expr, err = p.addNode(sqlPathNode{kind: spFilter, left: expr, right: pred})
			if err != nil {
				return -1, err
			}
		default:
			return expr, nil
		}
	}
}

func lookupSQLPathMethod(name []byte) (sqlPathMethod, bool) {
	switch string(name) {
	case "type":
		return spMethodType, true
	case "size":
		return spMethodSize, true
	case "abs":
		return spMethodAbs, true
	case "floor":
		return spMethodFloor, true
	case "ceiling":
		return spMethodCeiling, true
	case "double":
		return spMethodDouble, true
	default:
		return 0, false
	}
}

func (p *sqlPathParser) parsePrimary() (int32, error) {
	p.skipWS()
	if p.pos >= len(p.src) {
		return -1, p.errf("unexpected end of input")
	}
	ch := p.src[p.pos]
	switch {
	case ch == '$':
		if p.pos+1 < len(p.src) && isIdentStart(p.src[p.pos+1]) {
			return -1, p.errf("jsonpath variables are not supported at byte %d", p.pos)
		}
		p.pos++
		return p.addNode(sqlPathNode{kind: spRoot, left: -1, right: -1})
	case ch == '@':
		if p.inFilter == 0 {
			return -1, p.errf("'@' is only allowed inside a filter expression at byte %d", p.pos)
		}
		p.pos++
		return p.addNode(sqlPathNode{kind: spCurrent, left: -1, right: -1})
	case ch == '(':
		p.pos++
		inner, err := p.parseOr()
		if err != nil {
			return -1, err
		}
		if !p.matchBytes(")") {
			return -1, p.errf("expected ')' at byte %d", p.pos)
		}
		return inner, nil
	case ch == '"':
		return p.parseStringNode()
	case ch >= '0' && ch <= '9':
		return p.parseNumberNode()
	case p.matchKeyword("null"):
		return p.addNode(sqlPathNode{kind: spNull, left: -1, right: -1})
	case p.matchKeyword("true"):
		return p.addNode(sqlPathNode{kind: spBool, op: 1, left: -1, right: -1})
	case p.matchKeyword("false"):
		return p.addNode(sqlPathNode{kind: spBool, op: 0, left: -1, right: -1})
	case p.matchKeyword("exists"):
		return p.parseExistsBody()
	case p.inSub > 0 && p.matchKeyword("last"):
		return p.addNode(sqlPathNode{kind: spLast, left: -1, right: -1})
	default:
		return -1, p.errf("unexpected token at byte %d", p.pos)
	}
}

func (p *sqlPathParser) scanIdent() []byte {
	start := p.pos
	if p.pos >= len(p.src) || !isIdentStart(p.src[p.pos]) {
		return nil
	}
	p.pos++
	for p.pos < len(p.src) && isIdentPart(p.src[p.pos]) {
		p.pos++
	}
	return p.src[start:p.pos]
}

func (p *sqlPathParser) parseStringNode() (int32, error) {
	decoded, err := p.parseDecodedString()
	if err != nil {
		return -1, err
	}
	off, n := p.addRaw(decoded)
	return p.addNode(sqlPathNode{kind: spString, left: -1, right: -1, rawOff: off, rawLen: n})
}

func (p *sqlPathParser) parseDecodedString() ([]byte, error) {
	p.skipWS()
	start := p.pos
	if p.pos >= len(p.src) || p.src[p.pos] != '"' {
		return nil, p.errf("expected string literal at byte %d", p.pos)
	}
	p.pos++
	hasEscape := false
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if c == '\\' {
			hasEscape = true
			p.pos += 2
			continue
		}
		if c == '"' {
			token := p.src[start : p.pos+1]
			p.pos++
			if !hasEscape {
				return token[1 : len(token)-1], nil
			}
			rv := vibejson.RawValue{Src: token}
			out, ok, err := rv.AppendText(nil)
			if !ok || err != nil {
				return nil, p.errf("invalid string escape at byte %d", start)
			}
			if !utf8.Valid(out) {
				return nil, p.errf("invalid UTF-8 in string at byte %d", start)
			}
			return out, nil
		}
		p.pos++
	}
	return nil, p.errf("unterminated string literal at byte %d", start)
}

func (p *sqlPathParser) parseNumberNode() (int32, error) {
	start := p.pos
	for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
		p.pos++
	}
	if p.pos < len(p.src) && p.src[p.pos] == '.' {
		p.pos++
		if p.pos >= len(p.src) || p.src[p.pos] < '0' || p.src[p.pos] > '9' {
			return -1, p.errf("invalid number literal at byte %d", start)
		}
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
		}
	}
	if p.pos < len(p.src) && (p.src[p.pos] == 'e' || p.src[p.pos] == 'E') {
		p.pos++
		if p.pos < len(p.src) && (p.src[p.pos] == '+' || p.src[p.pos] == '-') {
			p.pos++
		}
		if p.pos >= len(p.src) || p.src[p.pos] < '0' || p.src[p.pos] > '9' {
			return -1, p.errf("invalid number exponent at byte %d", start)
		}
		for p.pos < len(p.src) && p.src[p.pos] >= '0' && p.src[p.pos] <= '9' {
			p.pos++
		}
	}
	lit := p.src[start:p.pos]
	if _, err := strconv.ParseFloat(string(lit), 64); err != nil {
		return -1, p.errf("invalid number literal %q: %v", string(lit), err)
	}
	off, n := p.addRaw(lit)
	return p.addNode(sqlPathNode{kind: spNumber, left: -1, right: -1, rawOff: off, rawLen: n})
}
