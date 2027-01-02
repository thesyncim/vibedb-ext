package ext

import (
	"bytes"
	"unicode/utf8"
)

// soundexDigits maps 'A'..'Z' to Soundex digit bytes ('0' for vowels/H/W/Y).
const soundexDigits = "01230120022455012623010202"

// soundex4 computes the 4-byte Soundex code for src into a fixed [4]byte value.
// Returns (out, true) when src contains an ASCII letter, or ({0,0,0,0}, false)
// otherwise.
func soundex4(src []byte) ([4]byte, bool) {
	var out [4]byte
	i := 0
	var first byte
	for i < len(src) {
		c := src[i]
		i++
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c >= 'A' && c <= 'Z' {
			first = c
			break
		}
	}
	if first == 0 {
		return out, false
	}
	out[0] = first
	out[1], out[2], out[3] = '0', '0', '0'
	pos := 1
	prev := soundexDigits[first-'A']

	for ; i < len(src) && pos < 4; i++ {
		c := src[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c >= 'A' && c <= 'Z' {
			code := soundexDigits[c-'A']
			if code == '0' {
				prev = '0'
				continue
			}
			if code != prev {
				out[pos] = code
				pos++
				prev = code
			}
		} else if c >= '0' && c <= '9' {
			// Match PostgreSQL 18.6 fuzzystrmatch _soundex digit behavior.
			prev = c
		} else {
			prev = '0'
		}
	}
	return out, true
}

// AppendSoundex appends the 4-character Soundex code for src directly into dst
// with 0 B/op, 0 allocs/op. Returns dst unchanged when src contains no ASCII
// letters.
func AppendSoundex(dst, src []byte) []byte {
	out, ok := soundex4(src)
	if !ok {
		return dst
	}
	return append(dst, out[:]...)
}

// Difference returns the PostgreSQL fuzzystrmatch difference score (0..4):
// the number of matching character positions between soundex(a) and soundex(b)
// (with empty soundex zero-padded to 4 bytes).
func Difference(a, b []byte) int {
	sa, _ := soundex4(a)
	sb, _ := soundex4(b)
	n := 0
	for i := 0; i < 4; i++ {
		if sa[i] == sb[i] {
			n++
		}
	}
	return n
}

// Original Lawrence Philips Metaphone (matching PostgreSQL 18.6 fuzzystrmatch).
func metaIsVowel(c byte) bool {
	return c == 'A' || c == 'E' || c == 'I' || c == 'O' || c == 'U'
}

func metaIsFrontV(c byte) bool {
	return c == 'E' || c == 'I' || c == 'Y'
}

func metaIsVarSon(c byte) bool {
	return c == 'C' || c == 'S' || c == 'P' || c == 'T' || c == 'G'
}

func metaIsNoGHToF(c byte) bool {
	return c == 'B' || c == 'D' || c == 'H'
}

// AppendMetaphone appends PostgreSQL 18.6's original Metaphone encoding of src
// truncated to maxOut bytes directly into dst with 0 B/op, 0 allocs/op.
func AppendMetaphone(dst, src []byte, maxOut int) ([]byte, error) {
	if maxOut <= 0 {
		return dst, errInvalidArg("output cannot be empty string")
	}
	if maxOut > 255 {
		return dst, errInvalidArg("output exceeds the maximum length of 255 bytes")
	}
	// Extract uppercase ASCII letters while tracking word-boundary/non-alpha
	// separators (matching PG 18.6 metaphone's handling of digits/punct).
	var inBuf [256]byte
	n := 0
	for i := 0; i < len(src) && n < len(inBuf)-1; i++ {
		c := src[i]
		if c >= 'a' && c <= 'z' {
			inBuf[n] = c - ('a' - 'A')
			n++
		} else if c >= 'A' && c <= 'Z' {
			inBuf[n] = c
			n++
		} else if n > 0 {
			inBuf[n] = ' '
			n++
		}
	}
	// Trim trailing non-alpha bytes.
	for n > 0 && (inBuf[n-1] < 'A' || inBuf[n-1] > 'Z') {
		n--
	}
	if n == 0 {
		return dst, nil
	}
	ename := inBuf[:n]
	var outBuf [255]byte
	outLen := 0
	emit := func(c byte) {
		if outLen < maxOut {
			outBuf[outLen] = c
			outLen++
		}
	}
	at := func(i int) byte {
		if i < 0 || i >= n {
			return 0
		}
		return ename[i]
	}

	// Initial letter exceptions.
	pos := 0
	if n >= 2 {
		switch ename[0] {
		case 'A':
			if ename[1] == 'E' {
				emit('E')
				pos = 2
			}
		case 'G', 'K', 'P':
			if ename[1] == 'N' {
				pos = 1
			}
		case 'W':
			if ename[1] == 'R' {
				pos = 1
			} else if ename[1] == 'H' {
				emit('H')
				pos = 2
			}
		case 'X':
			emit('S')
			pos = 1
		}
	}

	for pos < n && outLen < maxOut {
		c := ename[pos]
		if c < 'A' || c > 'Z' {
			pos++
			continue
		}
		// Skip duplicate letters except 'C'.
		if c != 'C' && pos > 0 && ename[pos-1] == c {
			pos++
			continue
		}
		prev := at(pos - 1)
		next := at(pos + 1)
		next2 := at(pos + 2)
		switch c {
		case 'A', 'E', 'I', 'O', 'U':
			if pos == 0 {
				emit(c)
			}
		case 'B':
			if prev != 'M' {
				emit('B')
			}
		case 'C':
			if next == 'H' {
				if next2 == 'R' {
					emit('K')
				} else if prev == 'S' && next2 != 'W' {
					emit('K')
				} else {
					emit('X')
				}
			} else if next == 'I' && next2 == 'A' {
				emit('X')
			} else if metaIsFrontV(next) {
				if prev != 'S' {
					emit('S')
				}
			} else {
				emit('K')
			}
		case 'D':
			if next == 'G' && metaIsFrontV(next2) {
				emit('J')
			} else {
				emit('T')
			}
		case 'F':
			emit('F')
		case 'G':
			if next == 'H' {
				if !metaIsNoGHToF(at(pos-3)) && at(pos-4) != 'H' {
					emit('F')
				}
			} else if next == 'N' && (next2 < 'A' || next2 > 'Z') {
				// silent trailing GN (including before non-alpha)
			} else if pos == n-4 && next == 'N' && next2 == 'E' && at(pos+3) == 'D' {
				// silent GNED
			} else if prev == 'D' && metaIsFrontV(next) {
				// handled by D
			} else if metaIsFrontV(next) && prev != 'G' {
				emit('J')
			} else {
				emit('K')
			}
		case 'H':
			if !(pos > 0 && metaIsVowel(prev) && !metaIsVowel(next)) &&
				!(pos > 0 && metaIsVarSon(prev)) {
				if metaIsVowel(next) {
					emit('H')
				}
			}
		case 'J':
			emit('J')
		case 'K':
			if prev != 'C' {
				emit('K')
			}
		case 'L':
			emit('L')
		case 'M':
			emit('M')
		case 'N':
			emit('N')
		case 'P':
			if next == 'H' {
				emit('F')
			} else {
				emit('P')
			}
		case 'Q':
			emit('K')
		case 'R':
			emit('R')
		case 'S':
			if next == 'H' || (next == 'I' && (next2 == 'O' || next2 == 'A')) {
				emit('X')
			} else if next == 'C' && next2 == 'H' && at(pos+3) == 'W' {
				emit('X')
				pos++ // skip C so CH does not emit a second X
			} else {
				emit('S')
			}
		case 'T':
			if next == 'I' && (next2 == 'O' || next2 == 'A') {
				emit('X')
			} else if next == 'H' {
				emit('0')
			} else {
				emit('T')
			}
		case 'V':
			emit('F')
		case 'W', 'Y':
			if metaIsVowel(next) {
				emit(c)
			}
		case 'X':
			if pos == 0 {
				emit('S')
			} else {
				emit('K')
				emit('S')
			}
		case 'Z':
			emit('S')
		}
		pos++
	}
	return append(dst, outBuf[:outLen]...), nil
}

// Daitch-Mokotoff Soundex (matching PostgreSQL 18.6 fuzzystrmatch).
const dmokMaxCodes = 64

type dmokRule struct {
	pat   string
	start string // code(s) at word start ("a" or "a|b", ""=ignore)
	vowel string // code(s) before a vowel
	other string // code(s) elsewhere
}

// Rules ordered longest-first for greedy matching.
var dmokRules = [...]dmokRule{
	{"SCHTSCH", "2", "4", "4"},
	{"SCHTSH", "2", "4", "4"},
	{"SCHTCH", "2", "4", "4"},
	{"SHTSCH", "2", "4", "4"},
	{"SHCH", "2", "4", "4"},
	{"SHTSH", "2", "4", "4"},
	{"STSCH", "2", "4", "4"},
	{"SZCZ", "2", "4", "4"},
	{"SZCS", "2", "4", "4"},
	{"TTCH", "4", "4", "4"},
	{"TTSZ", "4", "4", "4"},
	{"STRZ", "2|4", "4", "4"},
	{"STRS", "2|4", "4", "4"},
	{"STSH", "2", "4", "4"},
	{"STCH", "2", "4", "4"},
	{"SCHT", "2", "43", "43"},
	{"SCHD", "2", "43", "43"},
	{"SCH", "4", "4", "4"},
	{"SHT", "2", "43", "43"},
	{"SHD", "2", "43", "43"},
	{"SZT", "2", "43", "43"},
	{"SZD", "2", "43", "43"},
	{"DRZ", "4", "4", "4"},
	{"DRS", "4", "4", "4"},
	{"DSH", "4", "4", "4"},
	{"DSZ", "4", "4", "4"},
	{"DZH", "4", "4", "4"},
	{"DZS", "4", "4", "4"},
	{"CSZ", "4", "4", "4"},
	{"CZS", "4", "4", "4"},
	{"CHS", "5", "54", "54"},
	{"TCH", "4", "4", "4"},
	{"TTS", "4", "4", "4"},
	{"TTZ", "4", "4", "4"},
	{"TZS", "4", "4", "4"},
	{"TRZ", "4", "4", "4"},
	{"TRS", "4", "4", "4"},
	{"ZHD", "2", "43", "43"},
	{"ZSH", "4", "4", "4"},
	{"ZSZ", "4", "4", "4"},
	{"ZTS", "4", "4", "4"},
	{"SZ", "4", "4", "4"},
	{"SH", "4", "4", "4"},
	{"SC", "2", "4", "4"},
	{"ST", "2", "43", "43"},
	{"SD", "2", "43", "43"},
	{"CH", "5|4", "5|4", "5|4"},
	{"CK", "5|45", "5|45", "5|45"},
	{"CZ", "4", "4", "4"},
	{"CS", "4", "4", "4"},
	{"DS", "4", "4", "4"},
	{"DZ", "4", "4", "4"},
	{"DT", "3", "3", "3"},
	{"TC", "4", "4", "4"},
	{"TS", "4", "4", "4"},
	{"TZ", "4", "4", "4"},
	{"TH", "3", "3", "3"},
	{"ZH", "4", "4", "4"},
	{"ZS", "4", "4", "4"},
	{"ZD", "2", "43", "43"},
	{"RS", "94|4", "94|4", "94|4"},
	{"RZ", "94|4", "94|4", "94|4"},
	{"PH", "7", "7", "7"},
	{"PF", "7", "7", "7"},
	{"FB", "7", "7", "7"},
	{"KH", "5", "5", "5"},
	{"KS", "5", "54", "54"},
	{"MN", "66", "66", "66"},
	{"NM", "66", "66", "66"},
	{"AI", "0", "1", ""},
	{"AJ", "0", "1", ""},
	{"AY", "0", "1", ""},
	{"AU", "0", "7", ""},
	{"EI", "0", "1", ""},
	{"EJ", "0", "1", ""},
	{"EY", "0", "1", ""},
	{"EU", "1", "1", ""},
	{"IA", "1", "", ""},
	{"IE", "1", "", ""},
	{"IO", "1", "", ""},
	{"IU", "1", "", ""},
	{"OI", "0", "1", ""},
	{"OJ", "0", "1", ""},
	{"OY", "0", "1", ""},
	{"UE", "0", "1", ""},
	{"UI", "0", "1", ""},
	{"UJ", "0", "1", ""},
	{"UY", "0", "1", ""},
	{"A", "0", "", ""},
	{"B", "7", "7", "7"},
	{"C", "5|4", "5|4", "5|4"},
	{"D", "3", "3", "3"},
	{"E", "0", "", ""},
	{"F", "7", "7", "7"},
	{"G", "5", "5", "5"},
	{"H", "5", "5", ""},
	{"I", "0", "", ""},
	{"J", "1|4", "|4", "|4"},
	{"K", "5", "5", "5"},
	{"L", "8", "8", "8"},
	{"M", "6", "6", "6"},
	{"N", "6", "6", "6"},
	{"O", "0", "", ""},
	{"P", "7", "7", "7"},
	{"Q", "5", "5", "5"},
	{"R", "9", "9", "9"},
	{"S", "4", "4", "4"},
	{"T", "3", "3", "3"},
	{"U", "0", "", ""},
	{"V", "7", "7", "7"},
	{"W", "7", "7", "7"},
	{"X", "5", "54", "54"},
	{"Y", "1", "", ""},
	{"Z", "4", "4", "4"},
}

func dmokIsVowel(c byte) bool {
	return c == 'A' || c == 'E' || c == 'I' || c == 'O' || c == 'U' || c == 'Y'
}

func dmokNormalize(dst, src []byte) []byte {
	for i := 0; i < len(src) && len(dst) < cap(dst); {
		c := src[i]
		if c < utf8.RuneSelf {
			if c >= 'a' && c <= 'z' {
				c -= 'a' - 'A'
			}
			if c >= 'A' && c <= 'Z' {
				dst = append(dst, c)
			}
			i++
			continue
		}
		r, sz := utf8.DecodeRune(src[i:])
		i += sz
		if r >= 0x00C0 && r < 0x0100 {
			entry := latinUnaccentTable[r-0x00C0]
			for k := 0; k < 2 && entry[k] != 0 && len(dst) < cap(dst); k++ {
				ch := entry[k]
				if ch >= 'a' && ch <= 'z' {
					ch -= 'a' - 'A'
				}
				if ch >= 'A' && ch <= 'Z' {
					dst = append(dst, ch)
				}
			}
		}
	}
	return dst
}

type dmokCode struct {
	digits [6]byte
	len    uint8
	prev   byte
}

// AppendDaitchMokotoff appends PostgreSQL's Daitch-Mokotoff Soundex text[]
// literal (e.g. "{097500,097400}") into dst with 0 B/op, 0 allocs/op.
// Returns (dst, false) when src contains no mappable letters (SQL NULL).
func AppendDaitchMokotoff(dst, src []byte) ([]byte, bool) {
	var inBuf [256]byte
	s := dmokNormalize(inBuf[:0], src)
	if len(s) == 0 {
		return dst, false
	}
	var codes [dmokMaxCodes]dmokCode
	numCodes := 1
	var next [dmokMaxCodes]dmokCode

	pos := 0
	for pos < len(s) {
		var matched *dmokRule
		for i := range dmokRules {
			r := &dmokRules[i]
			if pos+len(r.pat) <= len(s) {
				ok := true
				for k := 0; k < len(r.pat); k++ {
					if s[pos+k] != r.pat[k] {
						ok = false
						break
					}
				}
				if ok {
					matched = r
					break
				}
			}
		}
		if matched == nil {
			pos++
			continue
		}
		end := pos + len(matched.pat)
		var spec string
		switch {
		case pos == 0:
			spec = matched.start
		case end < len(s) && dmokIsVowel(s[end]):
			spec = matched.vowel
		default:
			spec = matched.other
		}
		// Split spec on '|' (at most 2 branches).
		altIdx := -1
		for k := 0; k < len(spec); k++ {
			if spec[k] == '|' {
				altIdx = k
				break
			}
		}
		b1 := spec
		var b2 string
		hasB2 := false
		if altIdx >= 0 {
			b1 = spec[:altIdx]
			b2 = spec[altIdx+1:]
			hasB2 = true
		}

		// Reset prev when current rule produces no sound (vowels/silent H).
		if b1 == "" && !hasB2 {
			for i := 0; i < numCodes; i++ {
				codes[i].prev = 0
			}
			pos = end
			continue
		}

		appendBranch := func(base dmokCode, br string) dmokCode {
			if len(br) == 0 {
				base.prev = 0
				return base
			}
			// MN/NM emit "66" without collapsing adjacent duplicate.
			force := matched.pat == "MN" || matched.pat == "NM"
			for k := 0; k < len(br) && base.len < 6; k++ {
				d := br[k]
				if force || d != base.prev {
					base.digits[base.len] = d
					base.len++
				}
				base.prev = d
			}
			return base
		}

		numNext := 0
		for i := 0; i < numCodes && numNext < dmokMaxCodes; i++ {
			c1 := appendBranch(codes[i], b1)
			dup := false
			for j := 0; j < numNext; j++ {
				if next[j] == c1 {
					dup = true
					break
				}
			}
			if !dup {
				next[numNext] = c1
				numNext++
			}
			if hasB2 && numNext < dmokMaxCodes {
				c2 := appendBranch(codes[i], b2)
				dup2 := false
				for j := 0; j < numNext; j++ {
					if next[j] == c2 {
						dup2 = true
						break
					}
				}
				if !dup2 {
					next[numNext] = c2
					numNext++
				}
			}
		}
		copy(codes[:numNext], next[:numNext])
		numCodes = numNext
		pos = end
	}

	// Pad to 6 digits and deduplicate final 6-digit strings.
	var out [dmokMaxCodes][6]byte
	numOut := 0
	for i := 0; i < numCodes; i++ {
		var code [6]byte
		for k := 0; k < 6; k++ {
			if k < int(codes[i].len) {
				code[k] = codes[i].digits[k]
			} else {
				code[k] = '0'
			}
		}
		dup := false
		for j := 0; j < numOut; j++ {
			if out[j] == code {
				dup = true
				break
			}
		}
		if !dup {
			out[numOut] = code
			numOut++
		}
	}
	dst = append(dst, '{')
	for i := 0; i < numOut; i++ {
		if i > 0 {
			dst = append(dst, ',')
		}
		dst = append(dst, out[i][:]...)
	}
	dst = append(dst, '}')
	return dst, true
}

const levPGMaxChars = 255

func checkLevPGMaxChars(a, b []byte) error {
	if utf8.RuneCount(a) > levPGMaxChars || utf8.RuneCount(b) > levPGMaxChars {
		return errInvalidArg("levenshtein argument exceeds maximum length of 255 characters")
	}
	return nil
}

func evalLevenshtein(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 && len(args) != 5 {
		return dst, KindNull, false, errInvalidArg("levenshtein expects 2 or 5 arguments")
	}
	if args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("levenshtein source and target must be text")
	}
	if err := checkLevPGMaxChars(args[0].Bytes, args[1].Bytes); err != nil {
		return dst, KindNull, false, err
	}
	if len(args) == 2 {
		return AppendInt64(dst, int64(Levenshtein(args[0].Bytes, args[1].Bytes))), KindInt64, false, nil
	}
	if args[2].Kind != KindInt64 || args[3].Kind != KindInt64 || args[4].Kind != KindInt64 {
		return dst, KindNull, false, errInvalidArg("levenshtein costs must be int64")
	}
	ins, del, sub := int(args[2].Int64), int(args[3].Int64), int(args[4].Int64)
	if ins < 0 || del < 0 || sub < 0 {
		return dst, KindNull, false, errInvalidArg("levenshtein costs must be non-negative")
	}
	return AppendInt64(dst, int64(LevenshteinWeighted(args[0].Bytes, args[1].Bytes, ins, del, sub))), KindInt64, false, nil
}

func evalLevenshteinLessEqual(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 3 && len(args) != 6 {
		return dst, KindNull, false, errInvalidArg("levenshtein_less_equal expects 3 or 6 arguments")
	}
	if args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("levenshtein_less_equal source and target must be text")
	}
	if err := checkLevPGMaxChars(args[0].Bytes, args[1].Bytes); err != nil {
		return dst, KindNull, false, err
	}
	if len(args) == 3 {
		if args[2].Kind != KindInt64 {
			return dst, KindNull, false, errInvalidArg("levenshtein_less_equal max_d must be int64")
		}
		return AppendInt64(dst, int64(LevenshteinLessEqual(args[0].Bytes, args[1].Bytes, int(args[2].Int64)))), KindInt64, false, nil
	}
	if args[2].Kind != KindInt64 || args[3].Kind != KindInt64 || args[4].Kind != KindInt64 || args[5].Kind != KindInt64 {
		return dst, KindNull, false, errInvalidArg("levenshtein_less_equal costs and max_d must be int64")
	}
	ins, del, sub, maxD := int(args[2].Int64), int(args[3].Int64), int(args[4].Int64), int(args[5].Int64)
	if ins < 0 || del < 0 || sub < 0 {
		return dst, KindNull, false, errInvalidArg("levenshtein_less_equal costs must be non-negative")
	}
	return AppendInt64(dst, int64(LevenshteinLessEqualWeighted(args[0].Bytes, args[1].Bytes, ins, del, sub, maxD))), KindInt64, false, nil
}

type levenshteinBatchKernel struct{}

func (*levenshteinBatchKernel) Arity() int         { return 2 }
func (*levenshteinBatchKernel) InputKind(int) Kind { return KindText }
func (*levenshteinBatchKernel) ReturnKind() Kind   { return KindInt64 }
func (*levenshteinBatchKernel) Strict() bool       { return true }
func (*levenshteinBatchKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	return evalLevenshtein(dst, args)
}
func (*levenshteinBatchKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindText, rows) {
		return errInvalidArg("batch levenshtein expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetInt64(rows)
	var peq [128]uint64
	// Fast path: when b is a short Broadcast ASCII pattern (<= 64 bytes), build
	// Myers' peq table once and reuse it read-only across all rows.
	if b.Broadcast && !b.IsNull(0) {
		pat := b.BytesAt(0)
		if len(pat) >= 1 && len(pat) <= 64 && isAllASCII(pat) {
			for j := 0; j < len(pat); j++ {
				peq[pat[j]&0x7f] |= uint64(1) << uint(j)
			}
			for i := 0; i < rows; i++ {
				if a.IsNull(a.index(i)) {
					out.Nulls[i] = true
					continue
				}
				s := a.BytesAt(i)
				if bytes.Equal(s, pat) {
					dst[i] = 0
				} else if isAllASCII(s) {
					if len(s) == 0 {
						dst[i] = int64(len(pat))
					} else {
						dst[i] = int64(myersASCII64Run(s, len(pat), &peq))
					}
				} else {
					dst[i] = int64(levenshteinUTF8(s, pat, 1, 1, 1))
				}
			}
			return nil
		}
	}
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) || b.IsNull(b.index(i)) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = int64(levenshteinWithTable(a.BytesAt(i), b.BytesAt(i), &peq))
	}
	return nil
}

type levenshteinLEBatchKernel struct{}

func (*levenshteinLEBatchKernel) Arity() int { return 3 }
func (*levenshteinLEBatchKernel) InputKind(i int) Kind {
	if i == 2 {
		return KindInt64
	}
	return KindText
}
func (*levenshteinLEBatchKernel) ReturnKind() Kind { return KindInt64 }
func (*levenshteinLEBatchKernel) Strict() bool     { return true }
func (*levenshteinLEBatchKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	return evalLevenshteinLessEqual(dst, args)
}
func (*levenshteinLEBatchKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 3 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindText, rows) || !inputs[2].ValidFor(KindInt64, rows) {
		return errInvalidArg("batch levenshtein_less_equal expects (text, text, int64)")
	}
	a, b, md := &inputs[0], &inputs[1], &inputs[2]
	dst := out.ResetInt64(rows)
	for i := 0; i < rows; i++ {
		mi := md.index(i)
		if a.IsNull(a.index(i)) || b.IsNull(b.index(i)) || md.IsNull(mi) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = int64(LevenshteinLessEqual(a.BytesAt(i), b.BytesAt(i), int(md.Int64[mi])))
	}
	return nil
}

type metaphoneKernel struct{}

func (*metaphoneKernel) Arity() int { return 2 }
func (*metaphoneKernel) InputKind(i int) Kind {
	if i == 1 {
		return KindInt64
	}
	return KindText
}
func (*metaphoneKernel) ReturnKind() Kind { return KindText }
func (*metaphoneKernel) Strict() bool     { return true }
func (*metaphoneKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindInt64 {
		return dst, KindNull, false, errInvalidArg("metaphone expects (text, int64)")
	}
	out, err := AppendMetaphone(dst, args[0].Bytes, int(args[1].Int64))
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindText, false, nil
}
func (*metaphoneKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindInt64, rows) {
		return errInvalidArg("batch metaphone expects (text, int64)")
	}
	a, ml := &inputs[0], &inputs[1]
	out.ResetBytes(KindText, rows, rows*4)
	for i := 0; i < rows; i++ {
		mi := ml.index(i)
		if a.IsNull(a.index(i)) || ml.IsNull(mi) {
			out.Nulls[i] = true
			out.Offsets[i+1] = int32(len(out.Bytes))
			continue
		}
		b, err := AppendMetaphone(out.Bytes, a.BytesAt(i), int(ml.Int64[mi]))
		if err != nil {
			return err
		}
		out.Bytes = b
		out.Offsets[i+1] = int32(len(out.Bytes))
	}
	return nil
}

type differenceKernel struct{}

func (*differenceKernel) Arity() int         { return 2 }
func (*differenceKernel) InputKind(int) Kind { return KindText }
func (*differenceKernel) ReturnKind() Kind   { return KindInt64 }
func (*differenceKernel) Strict() bool       { return true }
func (*differenceKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("difference expects 2 text arguments")
	}
	return AppendInt64(dst, int64(Difference(args[0].Bytes, args[1].Bytes))), KindInt64, false, nil
}
func (*differenceKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindText, rows) {
		return errInvalidArg("batch difference expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetInt64(rows)
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) || b.IsNull(b.index(i)) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = int64(Difference(a.BytesAt(i), b.BytesAt(i)))
	}
	return nil
}

type daitchMokotoffKernel struct{}

func (*daitchMokotoffKernel) Arity() int         { return 1 }
func (*daitchMokotoffKernel) InputKind(int) Kind { return KindText }
func (*daitchMokotoffKernel) ReturnKind() Kind   { return KindText }
func (*daitchMokotoffKernel) Strict() bool       { return true }
func (*daitchMokotoffKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 1 || args[0].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("daitch_mokotoff expects 1 text argument")
	}
	out, ok := AppendDaitchMokotoff(dst, args[0].Bytes)
	if !ok {
		return dst, KindText, true, nil
	}
	return out, KindText, false, nil
}
func (*daitchMokotoffKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 1 || !inputs[0].ValidFor(KindText, rows) {
		return errInvalidArg("batch daitch_mokotoff expects 1 text column")
	}
	a := &inputs[0]
	out.ResetBytes(KindText, rows, rows*8)
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) {
			out.Nulls[i] = true
			out.Offsets[i+1] = int32(len(out.Bytes))
			continue
		}
		b, ok := AppendDaitchMokotoff(out.Bytes, a.BytesAt(i))
		if !ok {
			out.Nulls[i] = true
			out.Offsets[i+1] = int32(len(out.Bytes))
			continue
		}
		out.Bytes = b
		out.Offsets[i+1] = int32(len(out.Bytes))
	}
	return nil
}

func registerFuzzystrmatch() {
	e := &Extension{
		Name:        "fuzzystrmatch",
		Version:     "1.2",
		Comment:     "determine similarities and distance between strings",
		Schema:      "public",
		Relocatable: true,
		ScalarFuncs: []ScalarFuncDef{
			{
				Name:       "levenshtein",
				MinArgs:    2,
				MaxArgs:    5,
				ReturnKind: KindInt64,
				Strict:     true,
				Volatility: VolatilityImmutable,
				Func:       ScalarFuncFunc(evalLevenshtein),
			},
			{
				Name:       "levenshtein_less_equal",
				MinArgs:    3,
				MaxArgs:    6,
				ReturnKind: KindInt64,
				Strict:     true,
				Volatility: VolatilityImmutable,
				Func:       ScalarFuncFunc(evalLevenshteinLessEqual),
			},
		},
		BatchFuncs: []BatchFuncDef{
			{
				Name:       "levenshtein",
				MinArgs:    2,
				MaxArgs:    2,
				ReturnKind: KindInt64,
				Func:       &levenshteinBatchKernel{},
			},
			{
				Name:       "levenshtein_less_equal",
				MinArgs:    3,
				MaxArgs:    3,
				ReturnKind: KindInt64,
				Func:       &levenshteinLEBatchKernel{},
			},
		},
	}
	soundexK := TextKernel(func(dst, in []byte) ([]byte, error) {
		return AppendSoundex(dst, in), nil
	})
	dmK := TextKernel(func(dst, in []byte) ([]byte, error) {
		return AppendDMetaphone(dst, in), nil
	})
	dmAltK := TextKernel(func(dst, in []byte) ([]byte, error) {
		return AppendDMetaphoneAlt(dst, in), nil
	})
	e.AddKernel("soundex", soundexK, VolatilityImmutable)
	e.AddKernel("text_soundex", soundexK, VolatilityImmutable)
	e.AddKernel("difference", &differenceKernel{}, VolatilityImmutable)
	e.AddKernel("metaphone", &metaphoneKernel{}, VolatilityImmutable)
	e.AddKernel("dmetaphone", dmK, VolatilityImmutable)
	e.AddKernel("dmetaphone_alt", dmAltK, VolatilityImmutable)
	e.AddKernel("daitch_mokotoff", &daitchMokotoffKernel{}, VolatilityImmutable)
	defaultRegistry.MustRegister(e)
}
