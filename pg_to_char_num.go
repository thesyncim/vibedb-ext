package ext

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"sync/atomic"
)

// PGNumberKind classifies the backing representation of a PGNumberValue.
type PGNumberKind uint8

const (
	PGNumberKindInt PGNumberKind = iota
	PGNumberKindDecimal
	PGNumberKindString
)

// PGNumberValue is a host-independent numeric input for AppendPGToCharNumber.
type PGNumberValue struct {
	Kind   PGNumberKind
	IsInt  bool
	IntVal int64
	Num    []byte
	Str    string
}

func (n PGNumberValue) toFloat64() (float64, bool) {
	if n.IsInt {
		return float64(n.IntVal), true
	}
	if len(n.Num) > 0 {
		f, err := strconv.ParseFloat(strings.TrimSpace(string(n.Num)), 64)
		return f, err == nil
	}
	if n.Str != "" {
		f, err := strconv.ParseFloat(strings.TrimSpace(n.Str), 64)
		return f, err == nil
	}
	return 0, false
}

// AppendPGToCharNumber formats a PostgreSQL numeric value (integer, numeric,
// float) using a PostgreSQL to_char() numeric template (formatting.c parity).
// It matches the C locale (grouping separator ',', decimal point '.', local
// currency symbol ' '). Warm calls on standard templates run at 0 B/op, 0 allocs/op.
func AppendPGToCharNumber(dst []byte, num PGNumberValue, fmtStr string) ([]byte, error) {
	// Handle Roman numeral formats (RN / rn, optionally with FM).
	isFM := false
	rest := fmtStr
	if len(rest) >= 2 && (rest[0] == 'F' || rest[0] == 'f') && (rest[1] == 'M' || rest[1] == 'm') {
		isFM = true
		rest = rest[2:]
	}
	if len(rest) == 2 && (rest[0] == 'R' || rest[0] == 'r') && (rest[1] == 'N' || rest[1] == 'n') {
		return appendPGToCharRoman(dst, num, isFM, rest[0] == 'r' || rest[1] == 'n'), nil
	}

	tmpl := cachedPGNumTemplate(fmtStr)

	if tmpl.isEEEE && (tmpl.isFM || tmpl.explicitSign || tmpl.hasV || tmpl.hasGroup || tmpl.hasL || tmpl.hasTH) {
		return dst, &Error{
			Code:    "42601",
			Message: `"EEEE" is incompatible with other formats`,
			Err:     ErrInvalidArgument,
		}
	}

	// Stack scratch for digit extraction & rounding (zero heap allocs for normal numbers).
	var intBuf [64]byte
	var fracBuf [64]byte
	neg, intDigits, fracDigits, isZero := extractPGNumDigitsInto(num, intBuf[:0], fracBuf[:0])

	if tmpl.hasV {
		for len(fracDigits) < tmpl.vScale {
			fracDigits = append(fracDigits, '0')
		}
		intDigits = append(intDigits, fracDigits[:tmpl.vScale]...)
		fracDigits = fracDigits[tmpl.vScale:]
		for len(intDigits) > 1 && intDigits[0] == '0' {
			intDigits = intDigits[1:]
		}
	}

	if tmpl.isEEEE {
		return appendPGToCharEEEE(dst, neg, intDigits, fracDigits, isZero, tmpl), nil
	}

	intDigits, fracDigits = roundPGNumDigitsInPlace(intDigits, fracDigits, tmpl.fracDigits)
	isZero = allZeroDigits(intDigits) && allZeroDigits(fracDigits)
	if isZero {
		neg = false
	}

	intLen := len(intDigits)
	if intLen == 1 && intDigits[0] == '0' && tmpl.zeroStart < 0 && !tmpl.isFM {
		intLen = 0
	}
	overflow := intLen > tmpl.preDigits

	return renderPGNumTemplate(dst, neg, intDigits, fracDigits, overflow, tmpl), nil
}

type pgNumTokKind uint8

const (
	pgNumDigit9 pgNumTokKind = iota
	pgNumDigit0
	pgNumDecimal     // . or D
	pgNumGroup       // , or G
	pgNumSignS       // S
	pgNumSignSG      // SG
	pgNumSignMI      // MI
	pgNumSignPL      // PL
	pgNumSignPR      // PR
	pgNumCurrencyL   // L
	pgNumOrdinal     // TH / th
	pgNumV           // V
	pgNumLiteralByte // literal character (space, quoted text, etc.)
)

type pgNumTok struct {
	kind  pgNumTokKind
	ch    byte
	upper bool // for TH vs th
	isDot bool // for . vs D, , vs G
}

const pgNumInlineTokens = 64

type pgNumTemplate struct {
	inline        [pgNumInlineTokens]pgNumTok
	nTok          int
	tokExt        []pgNumTok
	preDigits     int // count of 9/0 before decimal point
	fracDigits    int // count of 9/0 after decimal point
	minFracZero   int // count of trailing-required frac digits up to last '0'
	hasDecimal    bool
	hasGroup      bool
	isFM          bool
	isEEEE        bool
	hasV          bool
	vScale        int
	zeroStart     int // index among integer digit slots (0..preDigits-1) of first '0', or -1
	hasPR         bool
	hasS          bool
	sLeading      bool
	hasSG         bool
	sgPos         int
	hasMI         bool
	miLeading     bool
	hasPL         bool
	plLeading     bool
	hasTH         bool
	thUpper       bool
	thPos         int
	hasL          bool
	explicitSign  bool // any of S/SG/MI/PL/PR present
	firstDigitPos int
	lastDigitPos  int
	decTokPos     int
}

func (t *pgNumTemplate) addTok(tok pgNumTok) {
	if t.tokExt != nil {
		t.tokExt = append(t.tokExt, tok)
		return
	}
	if t.nTok < len(t.inline) {
		t.inline[t.nTok] = tok
		t.nTok++
		return
	}
	t.tokExt = make([]pgNumTok, t.nTok+1, t.nTok*2)
	copy(t.tokExt, t.inline[:t.nTok])
	t.tokExt[t.nTok] = tok
	t.nTok++
}

func (t *pgNumTemplate) tokenCount() int {
	if t.tokExt != nil {
		return len(t.tokExt)
	}
	return t.nTok
}

func (t *pgNumTemplate) tokens() []pgNumTok {
	if t.tokExt != nil {
		return t.tokExt
	}
	return t.inline[:t.nTok]
}

const pgNumCacheSize = 64

type pgNumCacheEntry struct {
	fmt  string
	tmpl pgNumTemplate
}

var pgNumPlanCache [pgNumCacheSize]atomic.Pointer[pgNumCacheEntry]

func pgNumCacheSlot(s string) uint32 {
	n := len(s)
	if n == 0 {
		return 0
	}
	h := uint32(n) * 2654435761
	h ^= uint32(s[0])<<8 | uint32(s[n-1])
	h ^= uint32(s[n>>1]) << 16
	h ^= h >> 15
	return h & (pgNumCacheSize - 1)
}

func cachedPGNumTemplate(fmtStr string) *pgNumTemplate {
	if len(fmtStr) <= 64 {
		slot := pgNumCacheSlot(fmtStr)
		if e := pgNumPlanCache[slot].Load(); e != nil && e.fmt == fmtStr {
			return &e.tmpl
		}
		e := &pgNumCacheEntry{
			fmt:  fmtStr,
			tmpl: parsePGNumTemplate(fmtStr),
		}
		pgNumPlanCache[slot].Store(e)
		return &e.tmpl
	}
	t := parsePGNumTemplate(fmtStr)
	return &t
}

func parsePGNumTemplate(fmtStr string) pgNumTemplate {
	t := pgNumTemplate{
		zeroStart:     -1,
		firstDigitPos: -1,
		lastDigitPos:  -1,
		decTokPos:     -1,
		sgPos:         -1,
		thPos:         -1,
	}
	inFrac := false
	inV := false
	intSlot := 0
	fracSlot := 0

	for i := 0; i < len(fmtStr); {
		c := fmtStr[i]
		if c == '"' {
			i++
			for i < len(fmtStr) {
				if fmtStr[i] == '\\' && i+1 < len(fmtStr) {
					i++
					t.addTok(pgNumTok{kind: pgNumLiteralByte, ch: fmtStr[i]})
					i++
					continue
				}
				if fmtStr[i] == '"' {
					i++
					break
				}
				t.addTok(pgNumTok{kind: pgNumLiteralByte, ch: fmtStr[i]})
				i++
			}
			continue
		}
		if c == '\\' && i+1 < len(fmtStr) {
			i++
			t.addTok(pgNumTok{kind: pgNumLiteralByte, ch: fmtStr[i]})
			i++
			continue
		}
		if i+1 < len(fmtStr) {
			c0, c1 := toUpperASCII(c), toUpperASCII(fmtStr[i+1])
			switch {
			case c0 == 'F' && c1 == 'M':
				t.isFM = true
				i += 2
				continue
			case c0 == 'S' && c1 == 'G':
				t.hasSG = true
				t.explicitSign = true
				t.sgPos = t.tokenCount()
				t.addTok(pgNumTok{kind: pgNumSignSG})
				i += 2
				continue
			case c0 == 'M' && c1 == 'I':
				t.hasMI = true
				t.explicitSign = true
				if t.firstDigitPos < 0 {
					t.miLeading = true
				}
				t.addTok(pgNumTok{kind: pgNumSignMI})
				i += 2
				continue
			case c0 == 'P' && c1 == 'L':
				t.hasPL = true
				t.explicitSign = true
				if t.firstDigitPos < 0 {
					t.plLeading = true
				}
				t.addTok(pgNumTok{kind: pgNumSignPL})
				i += 2
				continue
			case c0 == 'P' && c1 == 'R':
				t.hasPR = true
				t.explicitSign = true
				t.addTok(pgNumTok{kind: pgNumSignPR})
				i += 2
				continue
			case c0 == 'T' && c1 == 'H':
				t.hasTH = true
				t.thUpper = (c == 'T' && fmtStr[i+1] == 'H')
				t.thPos = t.tokenCount()
				t.addTok(pgNumTok{kind: pgNumOrdinal, upper: t.thUpper})
				i += 2
				continue
			case c0 == 'E' && c1 == 'E' && i+3 < len(fmtStr) && toUpperASCII(fmtStr[i+2]) == 'E' && toUpperASCII(fmtStr[i+3]) == 'E':
				t.isEEEE = true
				i += 4
				continue
			}
		}
		switch toUpperASCII(c) {
		case '9':
			if t.firstDigitPos < 0 {
				t.firstDigitPos = t.tokenCount()
			}
			t.lastDigitPos = t.tokenCount()
			if inFrac {
				t.fracDigits++
				fracSlot++
			} else {
				if inV {
					t.vScale++
				}
				t.preDigits++
				intSlot++
			}
			t.addTok(pgNumTok{kind: pgNumDigit9})
		case '0':
			if t.firstDigitPos < 0 {
				t.firstDigitPos = t.tokenCount()
			}
			t.lastDigitPos = t.tokenCount()
			if inFrac {
				t.fracDigits++
				fracSlot++
				t.minFracZero = fracSlot
			} else {
				if t.zeroStart < 0 {
					t.zeroStart = intSlot
				}
				if inV {
					t.vScale++
				}
				t.preDigits++
				intSlot++
			}
			t.addTok(pgNumTok{kind: pgNumDigit0})
		case '.', 'D':
			t.hasDecimal = true
			inFrac = true
			t.decTokPos = t.tokenCount()
			t.addTok(pgNumTok{kind: pgNumDecimal, ch: '.', isDot: c == '.'})
		case ',', 'G':
			t.hasGroup = true
			t.addTok(pgNumTok{kind: pgNumGroup, ch: ',', isDot: c == ','})
		case 'S':
			t.hasS = true
			t.explicitSign = true
			if t.firstDigitPos < 0 {
				t.sLeading = true
			}
			t.addTok(pgNumTok{kind: pgNumSignS})
		case 'L':
			t.hasL = true
			t.addTok(pgNumTok{kind: pgNumCurrencyL, ch: ' '})
		case 'V':
			t.hasV = true
			inV = true
			t.addTok(pgNumTok{kind: pgNumV})
		default:
			t.addTok(pgNumTok{kind: pgNumLiteralByte, ch: c})
		}
		i++
	}
	return t
}

func appendPGToCharRoman(dst []byte, num PGNumberValue, isFM, lower bool) []byte {
	v, ok := num.toFloat64()
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return append(dst, "###############"...)
	}
	n := int64(math.Round(v))
	if n < 1 || n > 3999 {
		return append(dst, "###############"...)
	}
	var buf [15]byte
	pos := 0
	vals := [...]int64{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	symsU := [...]string{"M", "CM", "D", "CD", "C", "XC", "L", "XL", "X", "IX", "V", "IV", "I"}
	symsL := [...]string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}
	syms := symsU
	if lower {
		syms = symsL
	}
	for i, val := range vals {
		for n >= val {
			pos += copy(buf[pos:], syms[i])
			n -= val
		}
	}
	if !isFM {
		for i := pos; i < 15; i++ {
			dst = append(dst, ' ')
		}
	}
	return append(dst, buf[:pos]...)
}

func appendPGToCharEEEE(dst []byte, neg bool, intDigits, fracDigits []byte, isZero bool, tmpl *pgNumTemplate) []byte {
	var allBuf [128]byte
	all := allBuf[:0]
	all = append(all, intDigits...)
	all = append(all, fracDigits...)
	firstNZ := -1
	for i, b := range all {
		if b != '0' {
			firstNZ = i
			break
		}
	}
	exp := 0
	var mantBuf [64]byte
	mant := mantBuf[:0]
	if firstNZ < 0 {
		neg = false
		mant = append(mant, '0')
	} else {
		exp = len(intDigits) - 1 - firstNZ
		mant = append(mant, all[firstNZ:]...)
	}
	want := 1 + tmpl.fracDigits
	if len(mant) > want {
		carry := mant[want] >= '5'
		mant = mant[:want]
		for i := len(mant) - 1; i >= 0 && carry; i-- {
			if mant[i] == '9' {
				mant[i] = '0'
			} else {
				mant[i]++
				carry = false
			}
		}
		if carry {
			copy(mant[1:], mant[:len(mant)-1])
			mant[0] = '1'
			exp++
		}
	} else {
		for len(mant) < want {
			mant = append(mant, '0')
		}
	}
	if isZero {
		exp = 0
		neg = false
	}
	if neg {
		dst = append(dst, '-')
	} else if !tmpl.isFM {
		dst = append(dst, ' ')
	}
	dst = append(dst, mant[0])
	if tmpl.hasDecimal {
		dst = append(dst, '.')
		if len(mant) > 1 {
			dst = append(dst, mant[1:]...)
		}
	}
	dst = append(dst, 'e')
	if exp < 0 {
		dst = append(dst, '-')
		exp = -exp
	} else {
		dst = append(dst, '+')
	}
	if exp < 10 {
		dst = append(dst, '0')
	}
	return strconv.AppendInt(dst, int64(exp), 10)
}

func renderPGNumTemplate(dst []byte, neg bool, intDigits, fracDigits []byte, overflow bool, tmpl *pgNumTemplate) []byte {
	toks := tmpl.tokens()
	if overflow {
		if !tmpl.explicitSign && !tmpl.isFM {
			dst = append(dst, ' ')
		}
		for _, tok := range toks {
			switch tok.kind {
			case pgNumDigit9, pgNumDigit0, pgNumDecimal, pgNumGroup:
				dst = append(dst, '#')
			case pgNumCurrencyL:
				dst = append(dst, ' ')
			case pgNumLiteralByte:
				dst = append(dst, tok.ch)
			case pgNumSignS, pgNumSignSG, pgNumSignMI, pgNumSignPL:
				dst = append(dst, '#')
			}
		}
		return dst
	}

	var intSlotsArr [64]byte
	var intSlots []byte
	if tmpl.preDigits <= len(intSlotsArr) {
		intSlots = intSlotsArr[:tmpl.preDigits]
		clear(intSlots)
	} else {
		intSlots = make([]byte, tmpl.preDigits)
	}
	pad := tmpl.preDigits - len(intDigits)
	copy(intSlots[pad:], intDigits)
	if len(intDigits) == 1 && intDigits[0] == '0' && tmpl.preDigits > 0 && tmpl.zeroStart < 0 {
		intSlots[tmpl.preDigits-1] = '0'
		pad = tmpl.preDigits - 1
	}
	if tmpl.zeroStart >= 0 && tmpl.zeroStart < pad {
		for i := tmpl.zeroStart; i < pad; i++ {
			intSlots[i] = '0'
		}
	}

	var fracSlotsArr [64]byte
	var fracSlots []byte
	if tmpl.fracDigits <= len(fracSlotsArr) {
		fracSlots = fracSlotsArr[:tmpl.fracDigits]
	} else {
		fracSlots = make([]byte, tmpl.fracDigits)
	}
	for i := 0; i < tmpl.fracDigits; i++ {
		if i < len(fracDigits) {
			fracSlots[i] = fracDigits[i]
		} else {
			fracSlots[i] = '0'
		}
	}

	fracEmit := tmpl.fracDigits
	if tmpl.isFM && tmpl.hasDecimal {
		for fracEmit > tmpl.minFracZero && fracSlots[fracEmit-1] == '0' {
			fracEmit--
		}
	}

	// Compute floating sign (implicit sign, leading S, trailing PL negative, PR).
	// Leading MI and leading PL (positive) are fixed-position in PostgreSQL!
	floatSign := byte(0)
	floatSignEnabled := false
	switch {
	case !tmpl.explicitSign:
		if neg {
			floatSign = '-'
			floatSignEnabled = true
		} else if !tmpl.isFM {
			floatSign = ' '
			floatSignEnabled = true
		}
	case tmpl.hasS && tmpl.sLeading:
		floatSignEnabled = true
		if neg {
			floatSign = '-'
		} else {
			floatSign = '+'
		}
	case tmpl.hasPL && tmpl.plLeading:
		// In PG 18.6: PL999(42) = "+  42", PL999(-42) = "  -42".
		if neg {
			floatSign = '-'
			floatSignEnabled = true
		}
	case tmpl.hasPL && !tmpl.plLeading:
		if neg {
			floatSignEnabled = true
			floatSign = '-'
		} else if !tmpl.isFM {
			floatSignEnabled = true
			floatSign = ' '
		}
	case tmpl.hasPR:
		if neg {
			floatSignEnabled = true
			floatSign = '<'
		} else if !tmpl.isFM {
			floatSignEnabled = true
			floatSign = ' '
		}
	}

	signWritten := false
	intIdx := 0
	fracIdx := 0
	startedNumber := false
	inFrac := false

	for i := 0; i < len(toks); i++ {
		tok := toks[i]
		switch tok.kind {
		case pgNumCurrencyL:
			dst = append(dst, ' ')
		case pgNumSignSG:
			if neg {
				dst = append(dst, '-')
			} else {
				dst = append(dst, '+')
			}
			signWritten = true
		case pgNumSignS:
			if !tmpl.sLeading {
				if neg {
					dst = append(dst, '-')
				} else {
					dst = append(dst, '+')
				}
				signWritten = true
			}
		case pgNumSignMI:
			if neg {
				dst = append(dst, '-')
			} else if !tmpl.isFM {
				dst = append(dst, ' ')
			}
			signWritten = true
		case pgNumSignPL:
			if tmpl.plLeading {
				if !neg {
					dst = append(dst, '+')
					if !tmpl.isFM {
						dst = append(dst, ' ')
					}
					signWritten = true
				} else if !tmpl.isFM {
					dst = append(dst, ' ')
				}
			} else {
				if !neg {
					dst = append(dst, '+')
				} else if !tmpl.isFM {
					dst = append(dst, ' ')
				}
				signWritten = true
			}
		case pgNumSignPR:
			if neg {
				dst = append(dst, '>')
			} else if !tmpl.isFM {
				dst = append(dst, ' ')
			}
			signWritten = true
		case pgNumOrdinal:
			if !neg {
				dst = append(dst, pgOrdinalSuffix(intDigits, tok.upper)...)
			}
		case pgNumDecimal:
			inFrac = true
			if floatSignEnabled && !signWritten {
				if floatSign != 0 {
					dst = append(dst, floatSign)
				}
				signWritten = true
			}
			startedNumber = true
			if !tmpl.isFM || fracEmit > 0 {
				dst = append(dst, tok.ch)
			}
		case pgNumGroup:
			if inFrac {
				if fracIdx < fracEmit {
					dst = append(dst, tok.ch)
				}
			} else if startedNumber {
				dst = append(dst, tok.ch)
			} else if !tmpl.isFM {
				dst = append(dst, ' ')
			}
		case pgNumDigit9, pgNumDigit0:
			if !inFrac {
				d := intSlots[intIdx]
				intIdx++
				if d == 0 {
					if !tmpl.isFM {
						dst = append(dst, ' ')
					}
					continue
				}
				if !startedNumber {
					if floatSignEnabled && !signWritten {
						if floatSign != 0 {
							dst = append(dst, floatSign)
						}
						signWritten = true
					}
					startedNumber = true
				}
				dst = append(dst, d)
			} else {
				if fracIdx < fracEmit {
					dst = append(dst, fracSlots[fracIdx])
				}
				fracIdx++
			}
		case pgNumLiteralByte:
			dst = append(dst, tok.ch)
		case pgNumV:
		}
	}

	if floatSignEnabled && !signWritten && floatSign != 0 {
		dst = append(dst, floatSign)
	}
	return dst
}

func pgOrdinalSuffix(intDigits []byte, upper bool) string {
	last := byte('0')
	prev := byte('0')
	if len(intDigits) > 0 {
		last = intDigits[len(intDigits)-1]
	}
	if len(intDigits) > 1 {
		prev = intDigits[len(intDigits)-2]
	}
	if prev == '1' {
		if upper {
			return "TH"
		}
		return "th"
	}
	switch last {
	case '1':
		if upper {
			return "ST"
		}
		return "st"
	case '2':
		if upper {
			return "ND"
		}
		return "nd"
	case '3':
		if upper {
			return "RD"
		}
		return "rd"
	default:
		if upper {
			return "TH"
		}
		return "th"
	}
}

func extractPGNumDigitsInto(num PGNumberValue, intDst, fracDst []byte) (neg bool, intDigits, fracDigits []byte, isZero bool) {
	if num.IsInt {
		v := num.IntVal
		if v == 0 {
			return false, append(intDst, '0'), fracDst, true
		}
		if v < 0 {
			neg = true
			if v == math.MinInt64 {
				return true, append(intDst, "9223372036854775808"...), fracDst, false
			}
			v = -v
		}
		return neg, strconv.AppendInt(intDst, v, 10), fracDst, false
	}
	var raw []byte
	if num.Kind == PGNumberKindDecimal && len(num.Num) > 0 {
		raw = trimASCIISpace(num.Num)
	} else if num.Kind == PGNumberKindString {
		s := strings.TrimSpace(num.Str)
		if len(s) > 0 {
			// Fast path: plain decimal ASCII string without heap big.Rat allocation.
			plain := true
			for i := 0; i < len(s); i++ {
				c := s[i]
				if !((c >= '0' && c <= '9') || c == '.' || c == '-' || c == '+' || c == 'e' || c == 'E') {
					plain = false
					break
				}
			}
			if plain {
				return parsePlainDecimalDigits(s, intDst, fracDst)
			}
			var rat big.Rat
			if _, ok := rat.SetString(s); ok {
				if rat.Sign() == 0 {
					return false, append(intDst, '0'), fracDst, true
				}
				neg = rat.Sign() < 0
				rat.Abs(&rat)
				f := rat.FloatString(20)
				intPart, fracPart, _ := strings.Cut(f, ".")
				fracPart = strings.TrimRight(fracPart, "0")
				return neg, append(intDst, intPart...), append(fracDst, fracPart...), false
			}
		}
		return false, append(intDst, '0'), fracDst, true
	} else {
		return false, append(intDst, '0'), fracDst, true
	}
	return parsePlainDecimalBytes(raw, intDst, fracDst)
}

func parsePlainDecimalDigits(s string, intDst, fracDst []byte) (neg bool, intDigits, fracDigits []byte, isZero bool) {
	if strings.HasPrefix(s, "-") {
		neg = true
		s = s[1:]
	} else if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		if exp, err := strconv.Atoi(s[idx+1:]); err == nil {
			mant := s[:idx]
			intPart, fracPart, _ := strings.Cut(mant, ".")
			var digBuf [128]byte
			digits := append(digBuf[:0], intPart...)
			digits = append(digits, fracPart...)
			dotPos := len(intPart) + exp
			if dotPos <= 0 {
				intDigits = append(intDst, '0')
				fracDigits = fracDst
				for i := 0; i < -dotPos; i++ {
					fracDigits = append(fracDigits, '0')
				}
				fracDigits = append(fracDigits, digits...)
			} else if dotPos >= len(digits) {
				intDigits = append(intDst, digits...)
				for i := len(digits); i < dotPos; i++ {
					intDigits = append(intDigits, '0')
				}
				fracDigits = fracDst
			} else {
				intDigits = append(intDst, digits[:dotPos]...)
				fracDigits = append(fracDst, digits[dotPos:]...)
			}
			for len(intDigits) > 1 && intDigits[0] == '0' {
				intDigits = intDigits[1:]
			}
			return neg, intDigits, fracDigits, allZeroDigits(intDigits) && allZeroDigits(fracDigits)
		}
	}
	intPart, fracPart, _ := strings.Cut(s, ".")
	if intPart == "" {
		intDigits = append(intDst, '0')
	} else {
		intDigits = append(intDst, intPart...)
	}
	for len(intDigits) > 1 && intDigits[0] == '0' {
		intDigits = intDigits[1:]
	}
	fracDigits = append(fracDst, fracPart...)
	return neg, intDigits, fracDigits, allZeroDigits(intDigits) && allZeroDigits(fracDigits)
}

func parsePlainDecimalBytes(raw []byte, intDst, fracDst []byte) (neg bool, intDigits, fracDigits []byte, isZero bool) {
	if len(raw) == 0 {
		return false, append(intDst, '0'), fracDst, true
	}
	if raw[0] == '-' {
		neg = true
		raw = raw[1:]
	} else if raw[0] == '+' {
		raw = raw[1:]
	}
	expIdx := -1
	dotIdx := -1
	for i := 0; i < len(raw); i++ {
		if raw[i] == '.' && dotIdx < 0 {
			dotIdx = i
		} else if (raw[i] == 'e' || raw[i] == 'E') && expIdx < 0 {
			expIdx = i
			break
		}
	}
	if expIdx >= 0 {
		return parsePlainDecimalDigits(string(raw), intDst, fracDst)
	}
	var intPart, fracPart []byte
	if dotIdx < 0 {
		intPart = raw
	} else {
		intPart = raw[:dotIdx]
		fracPart = raw[dotIdx+1:]
	}
	if len(intPart) == 0 {
		intDigits = append(intDst, '0')
	} else {
		intDigits = append(intDst, intPart...)
	}
	for len(intDigits) > 1 && intDigits[0] == '0' {
		intDigits = intDigits[1:]
	}
	fracDigits = append(fracDst, fracPart...)
	return neg, intDigits, fracDigits, allZeroDigits(intDigits) && allZeroDigits(fracDigits)
}

func roundPGNumDigitsInPlace(intDigits, fracDigits []byte, wantFrac int) ([]byte, []byte) {
	if len(fracDigits) <= wantFrac {
		return intDigits, fracDigits
	}
	carry := fracDigits[wantFrac] >= '5'
	frac := fracDigits[:wantFrac]
	intOut := intDigits
	for i := len(frac) - 1; i >= 0 && carry; i-- {
		if frac[i] == '9' {
			frac[i] = '0'
		} else {
			frac[i]++
			carry = false
		}
	}
	for i := len(intOut) - 1; i >= 0 && carry; i-- {
		if intOut[i] == '9' {
			intOut[i] = '0'
		} else {
			intOut[i]++
			carry = false
		}
	}
	if carry {
		intOut = append(intOut, '0')
		copy(intOut[1:], intOut[:len(intOut)-1])
		intOut[0] = '1'
	}
	return intOut, frac
}

func allZeroDigits(b []byte) bool {
	for _, c := range b {
		if c != '0' {
			return false
		}
	}
	return true
}

func toUpperASCII(b byte) byte {
	if b >= 'a' && b <= 'z' {
		return b - ('a' - 'A')
	}
	return b
}
