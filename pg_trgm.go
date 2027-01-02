package ext

import (
	"bytes"
	"hash/crc32"
	"math"
	"slices"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"github.com/thesyncim/vibejson/x/byteview"
	"github.com/thesyncim/vibemem/memlife"
	"github.com/thesyncim/vibetin/trgm"
)

const (
	trgmStackInputLimit = 256
	trgmStackBufSize    = 264 // max trigrams for <=256 byte string is 257
	trgmMaxPooledCap    = 8192

	trgmDefaultSimilarityThreshold           float32 = 0.3
	trgmDefaultWordSimilarityThreshold       float32 = 0.6
	trgmDefaultStrictWordSimilarityThreshold float32 = 0.5
)

var asciiAlnumLower = [256]byte{
	'0': '0', '1': '1', '2': '2', '3': '3', '4': '4', '5': '5', '6': '6', '7': '7', '8': '8', '9': '9',
	'A': 'a', 'B': 'b', 'C': 'c', 'D': 'd', 'E': 'e', 'F': 'f', 'G': 'g', 'H': 'h', 'I': 'i', 'J': 'j',
	'K': 'k', 'L': 'l', 'M': 'm', 'N': 'n', 'O': 'o', 'P': 'p', 'Q': 'q', 'R': 'r', 'S': 's', 'T': 't',
	'U': 'u', 'V': 'v', 'W': 'w', 'X': 'x', 'Y': 'y', 'Z': 'z',
	'a': 'a', 'b': 'b', 'c': 'c', 'd': 'd', 'e': 'e', 'f': 'f', 'g': 'g', 'h': 'h', 'i': 'i', 'j': 'j',
	'k': 'k', 'l': 'l', 'm': 'm', 'n': 'n', 'o': 'o', 'p': 'p', 'q': 'q', 'r': 'r', 's': 's', 't': 't',
	'u': 'u', 'v': 'v', 'w': 'w', 'x': 'x', 'y': 'y', 'z': 'z',
}

type runeTrigram [3]rune

type showTrgmEntry struct {
	key    [3]byte
	hashed bool
}

func cmpShowTrgmEntry(a, b showTrgmEntry) int {
	for i := 0; i < 3; i++ {
		da, db := int8(a.key[i]), int8(b.key[i])
		if da < db {
			return -1
		}
		if da > db {
			return 1
		}
	}
	return 0
}

type trgmScratch struct {
	ws          trgm.WordScratch
	a           []uint32
	b           []uint32
	ra          []runeTrigram
	showEntries []showTrgmEntry
	word        []rune
	matched     []bool
}

// trgmScratchPool uses memlife.Pool (bounded retention cap, no raw sync.Pool)
// strictly for oversized (>256 byte) or non-ASCII strings and word similarity.
var trgmScratchPool = memlife.NewPool(func() *trgmScratch {
	return &trgmScratch{
		a: make([]uint32, 0, 512),
		b: make([]uint32, 0, 512),
	}
}, (*trgmScratch).resetForPool)

func (sc *trgmScratch) resetForPool() bool {
	sc.a = memlife.ReuseCap(sc.a, trgmMaxPooledCap)
	sc.b = memlife.ReuseCap(sc.b, trgmMaxPooledCap)
	sc.ra = memlife.ReuseCap(sc.ra, trgmMaxPooledCap)
	sc.showEntries = memlife.ReuseCap(sc.showEntries, trgmMaxPooledCap)
	sc.word = memlife.ReuseCap(sc.word, trgmMaxPooledCap)
	sc.matched = memlife.ReuseCap(sc.matched, trgmMaxPooledCap)
	return true
}

// trgmManagerState holds per-Manager pg_trgm threshold GUCs atomically.
type trgmManagerState struct {
	simThreshold        atomic.Uint32
	wordThreshold       atomic.Uint32
	strictWordThreshold atomic.Uint32
}

func newTrgmManagerState() *trgmManagerState {
	st := &trgmManagerState{}
	st.simThreshold.Store(math.Float32bits(trgmDefaultSimilarityThreshold))
	st.wordThreshold.Store(math.Float32bits(trgmDefaultWordSimilarityThreshold))
	st.strictWordThreshold.Store(math.Float32bits(trgmDefaultStrictWordSimilarityThreshold))
	return st
}

func (st *trgmManagerState) simLimit() float32 {
	if st == nil {
		return trgmDefaultSimilarityThreshold
	}
	return math.Float32frombits(st.simThreshold.Load())
}

func (st *trgmManagerState) setSimLimit(v float32) {
	st.simThreshold.Store(math.Float32bits(v))
}

func (st *trgmManagerState) wordLimit() float32 {
	if st == nil {
		return trgmDefaultWordSimilarityThreshold
	}
	return math.Float32frombits(st.wordThreshold.Load())
}

func (st *trgmManagerState) strictWordLimit() float32 {
	if st == nil {
		return trgmDefaultStrictWordSimilarityThreshold
	}
	return math.Float32frombits(st.strictWordThreshold.Load())
}

var trgmStates sync.Map // map[*Manager]*trgmManagerState

func getOrCreateTrgmState(m *Manager) *trgmManagerState {
	if m == nil {
		return nil
	}
	if v, ok := trgmStates.Load(m); ok {
		return v.(*trgmManagerState)
	}
	st := newTrgmManagerState()
	actual, _ := trgmStates.LoadOrStore(m, st)
	return actual.(*trgmManagerState)
}

func packASCIITrigram(b0, b1, b2 byte) uint32 {
	return uint32(b0)<<16 | uint32(b1)<<8 | uint32(b2)
}

func hasAnyASCIIAlnum(s []byte) bool {
	for _, b := range s {
		if asciiAlnumLower[b] != 0 {
			return true
		}
	}
	return false
}

// extractASCIITrigrams appends all word-padded trigrams of pure-ASCII s into
// dst (which must have cap >= len(s)+2). Returns the populated slice.
func extractASCIITrigrams(dst []uint32, s []byte) []uint32 {
	n := len(s)
	i := 0
	for i < n {
		for i < n && asciiAlnumLower[s[i]] == 0 {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && asciiAlnumLower[s[i]] != 0 {
			i++
		}
		wlen := i - start
		w0 := asciiAlnumLower[s[start]]
		dst = append(dst, packASCIITrigram(' ', ' ', w0))
		if wlen == 1 {
			dst = append(dst, packASCIITrigram(' ', w0, ' '))
			continue
		}
		w1 := asciiAlnumLower[s[start+1]]
		pack := packASCIITrigram(' ', w0, w1)
		dst = append(dst, pack)
		for j := start + 2; j < i; j++ {
			pack = ((pack << 8) | uint32(asciiAlnumLower[s[j]])) & 0x00FFFFFF
			dst = append(dst, pack)
		}
		dst = append(dst, ((pack<<8)|uint32(' '))&0x00FFFFFF)
	}
	return dst
}

func sortAndDedupUint32(s []uint32) []uint32 {
	n := len(s)
	if n <= 1 {
		return s
	}
	if n <= 24 {
		for i := 1; i < n; i++ {
			v := s[i]
			j := i - 1
			for j >= 0 && s[j] > v {
				s[j+1] = s[j]
				j--
			}
			s[j+1] = v
		}
	} else {
		// Inline Shell sort with Ciura gaps avoids generic sort overhead on
		// small stack-buffered uint32 trigram arrays (<= 264 elements).
		var gaps [4]int
		gLen := 0
		for _, g := range [4]int{57, 23, 10, 4} {
			if g < n {
				gaps[gLen] = g
				gLen++
			}
		}
		for gi := 0; gi < gLen; gi++ {
			gap := gaps[gi]
			for i := gap; i < n; i++ {
				v := s[i]
				j := i
				for j >= gap && s[j-gap] > v {
					s[j] = s[j-gap]
					j -= gap
				}
				s[j] = v
			}
		}
		for i := 1; i < n; i++ {
			v := s[i]
			j := i - 1
			for j >= 0 && s[j] > v {
				s[j+1] = s[j]
				j--
			}
			s[j+1] = v
		}
	}
	w := 1
	prev := s[0]
	for i := 1; i < n; i++ {
		cur := s[i]
		if cur != prev {
			s[w] = cur
			prev = cur
			w++
		}
	}
	return s[:w]
}

// intersectUint32StackCount returns |a ∩ b| for sorted unique stack-backed
// uint32 slices without letting either slice escape across an indirect SIMD
// function pointer (e.g. under GOEXPERIMENT=simd). Uses galloping search when
// sets are skewed and a tight two-pointer merge otherwise.
func intersectUint32StackCount(a, b []uint32) int {
	if len(a) > len(b) {
		a, b = b, a
	}
	la, lb := len(a), len(b)
	if la == 0 {
		return 0
	}
	if lb >= la*4 {
		inter := 0
		ib := 0
		for ia := 0; ia < la && ib < lb; ia++ {
			target := a[ia]
			if b[ib] > target {
				continue
			}
			// Exponential gallop to bracket target.
			step := 1
			hi := ib
			for hi < lb && b[hi] < target {
				ib = hi
				hi += step
				step <<= 1
			}
			if hi > lb {
				hi = lb
			}
			lo := ib
			for lo < hi {
				mid := int(uint(lo+hi) >> 1)
				if b[mid] < target {
					lo = mid + 1
				} else {
					hi = mid
				}
			}
			if lo < lb && b[lo] == target {
				inter++
				ib = lo + 1
			} else {
				ib = lo
			}
		}
		return inter
	}
	inter := 0
	ia, ib := 0, 0
	for ia < la && ib < lb {
		va, vb := a[ia], b[ib]
		if va == vb {
			inter++
			ia++
			ib++
		} else if va < vb {
			ia++
		} else {
			ib++
		}
	}
	return inter
}

// intersectUint32Count returns |a ∩ b| for sorted unique heap/pooled uint32
// slices, delegating larger sets to vibetin/trgm's SIMD (AVX2/NEON) kernel.
func intersectUint32Count(a, b []uint32) int {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) == 0 {
		return 0
	}
	if len(a) <= 16 && len(b) <= 16 {
		return intersectUint32StackCount(a, b)
	}
	return trgm.IntersectSortedUint32Count(a, b)
}

func extractUnicodeTrigrams(dst []runeTrigram, wordBuf []rune, s []byte) ([]runeTrigram, []rune) {
	i := 0
	for i < len(s) {
		wordBuf = wordBuf[:0]
		for i < len(s) {
			var r rune
			var sz int
			if s[i] < utf8.RuneSelf {
				if low := asciiAlnumLower[s[i]]; low != 0 {
					r, sz = rune(low), 1
				} else {
					i++
					if len(wordBuf) > 0 {
						break
					}
					continue
				}
			} else {
				r, sz = utf8.DecodeRune(s[i:])
				if unicode.IsLetter(r) || unicode.IsDigit(r) {
					r = unicode.ToLower(r)
				} else {
					i += sz
					if len(wordBuf) > 0 {
						break
					}
					continue
				}
			}
			wordBuf = append(wordBuf, r)
			i += sz
		}
		wlen := len(wordBuf)
		if wlen == 0 {
			continue
		}
		dst = append(dst, runeTrigram{' ', ' ', wordBuf[0]})
		if wlen == 1 {
			dst = append(dst, runeTrigram{' ', wordBuf[0], ' '})
			continue
		}
		dst = append(dst, runeTrigram{' ', wordBuf[0], wordBuf[1]})
		for j := 2; j < wlen; j++ {
			dst = append(dst, runeTrigram{wordBuf[j-2], wordBuf[j-1], wordBuf[j]})
		}
		dst = append(dst, runeTrigram{wordBuf[wlen-2], wordBuf[wlen-1], ' '})
	}
	return dst, wordBuf
}

// Similarity returns PostgreSQL pg_trgm trigram Jaccard similarity in [0, 1]
// with float32 division precision matching upstream pg_trgm.
// Uses stack arrays for ASCII strings <= 256 bytes (0 B/op, 0 allocs/op) and
// bounded memlife.Pool scratch with SIMD/galloping intersection otherwise.
func Similarity(a, b []byte) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) <= trgmStackInputLimit && len(b) <= trgmStackInputLimit && isAllASCII(a) && isAllASCII(b) {
		if len(a) == len(b) && bytes.Equal(a, b) {
			if hasAnyASCIIAlnum(a) {
				return 1
			}
			return 0
		}
		var bufA [trgmStackBufSize]uint32
		var bufB [trgmStackBufSize]uint32
		ta := sortAndDedupUint32(extractASCIITrigrams(bufA[:0], a))
		if len(ta) == 0 {
			return 0
		}
		tb := sortAndDedupUint32(extractASCIITrigrams(bufB[:0], b))
		if len(tb) == 0 {
			return 0
		}
		inter := intersectUint32StackCount(ta, tb)
		if inter == 0 {
			return 0
		}
		union := len(ta) + len(tb) - inter
		return float64(float32(inter) / float32(union))
	}

	sc := trgmScratchPool.Get()
	sc.a = trgm.ExtractInto(sc.a, byteview.String(a))
	sc.b = trgm.ExtractInto(sc.b, byteview.String(b))
	var sim float64
	if len(sc.a) > 0 && len(sc.b) > 0 {
		inter := intersectUint32Count(sc.a, sc.b)
		if inter > 0 {
			union := len(sc.a) + len(sc.b) - inter
			sim = float64(float32(inter) / float32(union))
		}
	}
	trgmScratchPool.Put(sc)
	return sim
}

// WordSimilarity computes PostgreSQL pg_trgm word_similarity(query, text): the
// greatest Jaccard similarity between the trigram set of query and any
// contiguous trigram extent in text.
func WordSimilarity(query, text []byte) float64 {
	if len(query) == 0 || len(text) == 0 {
		return 0
	}
	sc := trgmScratchPool.Get()
	sim := trgm.WordSimilarityWithOptions(byteview.String(query), byteview.String(text), trgm.ExtractOptions{}, &sc.ws)
	trgmScratchPool.Put(sc)
	return float64(sim)
}

// StrictWordSimilarity computes PostgreSQL pg_trgm
// strict_word_similarity(query, text): the greatest Jaccard similarity between
// the trigram set of query and any whole-word contiguous extent in text.
func StrictWordSimilarity(query, text []byte) float64 {
	if len(query) == 0 || len(text) == 0 {
		return 0
	}
	sc := trgmScratchPool.Get()
	sim := trgm.StrictWordSimilarityWithOptions(byteview.String(query), byteview.String(text), trgm.ExtractOptions{}, &sc.ws)
	trgmScratchPool.Put(sc)
	return float64(sim)
}

const hexDigitsLower = "0123456789abcdef"

// pgLegacyCRC32 matches PostgreSQL's COMP_LEGACY_CRC32 (used by pg_trgm's
// compact_trigram to hash multibyte trigrams): MSB-first shift with the IEEE
// reflected table, init 0xFFFFFFFF, final XOR 0xFFFFFFFF.
func pgLegacyCRC32(b []byte) uint32 {
	crc := uint32(0xFFFFFFFF)
	for _, x := range b {
		crc = (crc << 8) ^ crc32.IEEETable[((crc>>24)^uint32(x))&0xFF]
	}
	return crc ^ 0xFFFFFFFF
}

// AppendShowTrgm appends show_trgm(s) formatted as a PostgreSQL 18.6 text array
// (`{"  c"," ca","at ",cat}` for ASCII; multibyte trigrams hashed with PG's
// legacy CRC32 as `0x%06x` and sorted by signed char) directly into dst with
// 0 B/op, 0 allocs/op on ASCII strings <= 256 bytes.
func AppendShowTrgm(dst, s []byte) []byte {
	dst = append(dst, '{')
	if len(s) <= trgmStackInputLimit && isAllASCII(s) {
		var buf [trgmStackBufSize]uint32
		ts := sortAndDedupUint32(extractASCIITrigrams(buf[:0], s))
		for i, g := range ts {
			if i > 0 {
				dst = append(dst, ',')
			}
			b0, b1, b2 := byte(g>>16), byte(g>>8), byte(g)
			if b0 == ' ' || b1 == ' ' || b2 == ' ' {
				dst = append(dst, '"', b0, b1, b2, '"')
			} else {
				dst = append(dst, b0, b1, b2)
			}
		}
		return append(dst, '}')
	}

	sc := trgmScratchPool.Get()
	sc.ra, sc.word = extractUnicodeTrigrams(sc.ra[:0], sc.word[:0], s)
	sc.showEntries = sc.showEntries[:0]
	var enc [3 * utf8.UTFMax]byte
	for _, g := range sc.ra {
		n := 0
		for k := 0; k < 3; k++ {
			n += utf8.EncodeRune(enc[n:], g[k])
		}
		if n == 3 {
			sc.showEntries = append(sc.showEntries, showTrgmEntry{
				key: [3]byte{enc[0], enc[1], enc[2]},
			})
		} else {
			c := pgLegacyCRC32(enc[:n])
			sc.showEntries = append(sc.showEntries, showTrgmEntry{
				key:    [3]byte{byte(c), byte(c >> 8), byte(c >> 16)},
				hashed: true,
			})
		}
	}
	entries := sc.showEntries
	if len(entries) > 1 {
		slices.SortFunc(entries, cmpShowTrgmEntry)
		w := 1
		for i := 1; i < len(entries); i++ {
			if entries[i].key != entries[w-1].key {
				entries[w] = entries[i]
				w++
			}
		}
		entries = entries[:w]
	}
	for i, e := range entries {
		if i > 0 {
			dst = append(dst, ',')
		}
		if e.hashed {
			dst = append(dst, '0', 'x',
				hexDigitsLower[e.key[0]>>4], hexDigitsLower[e.key[0]&0xF],
				hexDigitsLower[e.key[1]>>4], hexDigitsLower[e.key[1]&0xF],
				hexDigitsLower[e.key[2]>>4], hexDigitsLower[e.key[2]&0xF],
			)
		} else if e.key[0] == ' ' || e.key[1] == ' ' || e.key[2] == ' ' {
			dst = append(dst, '"', e.key[0], e.key[1], e.key[2], '"')
		} else {
			dst = append(dst, e.key[0], e.key[1], e.key[2])
		}
	}
	trgmScratchPool.Put(sc)
	return append(dst, '}')
}

func evalTwoTextArgs(fn string, args []Arg) ([]byte, []byte, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindText {
		return nil, nil, errInvalidArg(fn + " expects 2 text arguments")
	}
	return args[0].Bytes, args[1].Bytes, nil
}

func evalSimilarity(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("similarity", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, Similarity(a, b)), KindFloat64, false, nil
}

func evalSimilarityDist(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("similarity_dist", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, float64(float32(1.0)-float32(Similarity(a, b)))), KindFloat64, false, nil
}

func evalWordSimilarity(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("word_similarity", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, WordSimilarity(a, b)), KindFloat64, false, nil
}

func evalWordSimilarityDist(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("word_similarity_dist_op", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, float64(float32(1.0)-float32(WordSimilarity(a, b)))), KindFloat64, false, nil
}

func evalWordSimilarityDistComm(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("word_similarity_dist_commutator_op", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, float64(float32(1.0)-float32(WordSimilarity(b, a)))), KindFloat64, false, nil
}

func evalStrictWordSimilarity(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("strict_word_similarity", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, StrictWordSimilarity(a, b)), KindFloat64, false, nil
}

func evalStrictWordSimilarityDist(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("strict_word_similarity_dist_op", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, float64(float32(1.0)-float32(StrictWordSimilarity(a, b)))), KindFloat64, false, nil
}

func evalStrictWordSimilarityDistComm(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	a, b, err := evalTwoTextArgs("strict_word_similarity_dist_commutator_op", args)
	if err != nil {
		return dst, KindNull, false, err
	}
	return AppendFloat64(dst, float64(float32(1.0)-float32(StrictWordSimilarity(b, a)))), KindFloat64, false, nil
}

func evalShowTrgm(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 1 || args[0].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("show_trgm expects 1 text argument")
	}
	return AppendShowTrgm(dst, args[0].Bytes), KindText, false, nil
}

func bindTrgmScalar(m *Manager, def ScalarFuncDef) ScalarFuncDef {
	st := getOrCreateTrgmState(m)
	switch def.Name {
	case "show_limit":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			if len(args) != 0 {
				return dst, KindNull, false, errInvalidArg("show_limit expects 0 arguments")
			}
			return AppendFloat64(dst, float64(st.simLimit())), KindFloat64, false, nil
		})
	case "set_limit":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			if len(args) != 1 {
				return dst, KindNull, false, errInvalidArg("set_limit expects 1 numeric argument")
			}
			var v float64
			switch args[0].Kind {
			case KindFloat64:
				v = args[0].Float
			case KindInt64:
				v = float64(args[0].Int64)
			default:
				return dst, KindNull, false, errInvalidArg("set_limit expects 1 numeric argument")
			}
			if math.IsNaN(v) || v < 0 || v > 1 {
				return dst, KindNull, false, errInvalidArg("set_limit value is outside valid range (0 .. 1)")
			}
			f := float32(v)
			st.setSimLimit(f)
			return AppendFloat64(dst, float64(f)), KindFloat64, false, nil
		})
	case "similarity_op":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			a, b, err := evalTwoTextArgs("similarity_op", args)
			if err != nil {
				return dst, KindNull, false, err
			}
			return AppendBool(dst, float32(Similarity(a, b)) >= st.simLimit()), KindBool, false, nil
		})
	case "word_similarity_op":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			a, b, err := evalTwoTextArgs("word_similarity_op", args)
			if err != nil {
				return dst, KindNull, false, err
			}
			return AppendBool(dst, float32(WordSimilarity(a, b)) >= st.wordLimit()), KindBool, false, nil
		})
	case "word_similarity_commutator_op":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			a, b, err := evalTwoTextArgs("word_similarity_commutator_op", args)
			if err != nil {
				return dst, KindNull, false, err
			}
			return AppendBool(dst, float32(WordSimilarity(b, a)) >= st.wordLimit()), KindBool, false, nil
		})
	case "strict_word_similarity_op":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			a, b, err := evalTwoTextArgs("strict_word_similarity_op", args)
			if err != nil {
				return dst, KindNull, false, err
			}
			return AppendBool(dst, float32(StrictWordSimilarity(a, b)) >= st.strictWordLimit()), KindBool, false, nil
		})
	case "strict_word_similarity_commutator_op":
		def.Func = ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
			a, b, err := evalTwoTextArgs("strict_word_similarity_commutator_op", args)
			if err != nil {
				return dst, KindNull, false, err
			}
			return AppendBool(dst, float32(StrictWordSimilarity(b, a)) >= st.strictWordLimit()), KindBool, false, nil
		})
	}
	return def
}

func evalBatchSimilarity(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if len(inputs) != 2 {
		return errInvalidArg("batch similarity expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetFloat64(rows)
	for i := 0; i < rows; i++ {
		if a.IsNull(i) || b.IsNull(i) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = Similarity(a.BytesAt(i), b.BytesAt(i))
	}
	return nil
}

func evalBatchWordSimilarity(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if len(inputs) != 2 {
		return errInvalidArg("batch word_similarity expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetFloat64(rows)
	sc := trgmScratchPool.Get()
	defer trgmScratchPool.Put(sc)
	for i := 0; i < rows; i++ {
		if a.IsNull(i) || b.IsNull(i) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = float64(trgm.WordSimilarityWithOptions(byteview.String(a.BytesAt(i)), byteview.String(b.BytesAt(i)), trgm.ExtractOptions{}, &sc.ws))
	}
	return nil
}

func evalBatchStrictWordSimilarity(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if len(inputs) != 2 {
		return errInvalidArg("batch strict_word_similarity expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetFloat64(rows)
	sc := trgmScratchPool.Get()
	defer trgmScratchPool.Put(sc)
	for i := 0; i < rows; i++ {
		if a.IsNull(i) || b.IsNull(i) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = float64(trgm.StrictWordSimilarityWithOptions(byteview.String(a.BytesAt(i)), byteview.String(b.BytesAt(i)), trgm.ExtractOptions{}, &sc.ws))
	}
	return nil
}

func registerPgTrgm() {
	defaultRegistry.MustRegister(&Extension{
		Name:        "pg_trgm",
		Version:     "1.6",
		Comment:     "text similarity measurement and index searching based on trigrams",
		Schema:      "public",
		Relocatable: true,
		OnEnable: func(m *Manager, _ string) error {
			getOrCreateTrgmState(m)
			return nil
		},
		OnDisable: func(m *Manager) error {
			trgmStates.Delete(m)
			return nil
		},
		BindScalar: bindTrgmScalar,
		ScalarFuncs: []ScalarFuncDef{
			{Name: "similarity", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalSimilarity)},
			{Name: "similarity_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBool, Strict: true, Volatility: VolatilityStable, Func: ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
				a, b, err := evalTwoTextArgs("similarity_op", args)
				if err != nil {
					return dst, KindNull, false, err
				}
				return AppendBool(dst, float32(Similarity(a, b)) >= trgmDefaultSimilarityThreshold), KindBool, false, nil
			})},
			{Name: "similarity_dist", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalSimilarityDist)},
			{Name: "word_similarity", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalWordSimilarity)},
			{Name: "word_similarity_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBool, Strict: true, Volatility: VolatilityStable, Func: ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
				a, b, err := evalTwoTextArgs("word_similarity_op", args)
				if err != nil {
					return dst, KindNull, false, err
				}
				return AppendBool(dst, float32(WordSimilarity(a, b)) >= trgmDefaultWordSimilarityThreshold), KindBool, false, nil
			})},
			{Name: "word_similarity_commutator_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBool, Strict: true, Volatility: VolatilityStable, Func: ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
				a, b, err := evalTwoTextArgs("word_similarity_commutator_op", args)
				if err != nil {
					return dst, KindNull, false, err
				}
				return AppendBool(dst, float32(WordSimilarity(b, a)) >= trgmDefaultWordSimilarityThreshold), KindBool, false, nil
			})},
			{Name: "word_similarity_dist_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalWordSimilarityDist)},
			{Name: "word_similarity_dist_commutator_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalWordSimilarityDistComm)},
			{Name: "strict_word_similarity", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalStrictWordSimilarity)},
			{Name: "strict_word_similarity_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBool, Strict: true, Volatility: VolatilityStable, Func: ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
				a, b, err := evalTwoTextArgs("strict_word_similarity_op", args)
				if err != nil {
					return dst, KindNull, false, err
				}
				return AppendBool(dst, float32(StrictWordSimilarity(a, b)) >= trgmDefaultStrictWordSimilarityThreshold), KindBool, false, nil
			})},
			{Name: "strict_word_similarity_commutator_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBool, Strict: true, Volatility: VolatilityStable, Func: ScalarFuncFunc(func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
				a, b, err := evalTwoTextArgs("strict_word_similarity_commutator_op", args)
				if err != nil {
					return dst, KindNull, false, err
				}
				return AppendBool(dst, float32(StrictWordSimilarity(b, a)) >= trgmDefaultStrictWordSimilarityThreshold), KindBool, false, nil
			})},
			{Name: "strict_word_similarity_dist_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalStrictWordSimilarityDist)},
			{Name: "strict_word_similarity_dist_commutator_op", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalStrictWordSimilarityDistComm)},
			{Name: "show_trgm", MinArgs: 1, MaxArgs: 1, ReturnKind: KindText, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalShowTrgm)},
			{Name: "show_limit", MinArgs: 0, MaxArgs: 0, ReturnKind: KindFloat64, Strict: false, Volatility: VolatilityStable, Func: ScalarFuncFunc(func(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
				return AppendFloat64(dst, float64(trgmDefaultSimilarityThreshold)), KindFloat64, false, nil
			})},
			{Name: "set_limit", MinArgs: 1, MaxArgs: 1, ReturnKind: KindFloat64, Strict: true, Volatility: VolatilityVolatile, Func: ScalarFuncFunc(func(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
				return dst, KindNull, false, errInvalidArg("set_limit requires an active extension manager")
			})},
		},
		BatchFuncs: []BatchFuncDef{
			{Name: "similarity", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Func: BatchFuncFunc(evalBatchSimilarity)},
			{Name: "word_similarity", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Func: BatchFuncFunc(evalBatchWordSimilarity)},
			{Name: "strict_word_similarity", MinArgs: 2, MaxArgs: 2, ReturnKind: KindFloat64, Func: BatchFuncFunc(evalBatchStrictWordSimilarity)},
		},
	})
}
