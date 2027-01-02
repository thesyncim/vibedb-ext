package ext

import (
	"bytes"
	"encoding/binary"
	"unicode/utf8"
)

const (
	levStackLimit    = 255
	levMyersWords    = 4 // 4 * 64 = 256 pattern positions on stack (Tier 1)
	levMaxPooledCap  = 4096
	levMaxInputRunes = 65536
)

type levScratch struct {
	dp  []int
	ra  []rune
	rb  []rune
	peq []uint64
	pv  []uint64
	mv  []uint64
}

var levScratchPool = newScratchPool(func() *levScratch {
	return &levScratch{
		dp: make([]int, 0, 512),
		ra: make([]rune, 0, 512),
		rb: make([]rune, 0, 512),
	}
}, (*levScratch).resetForPool)

func (sc *levScratch) resetForPool() bool {
	sc.dp = reuseCap(sc.dp, levMaxPooledCap)
	sc.ra = reuseCap(sc.ra, levMaxPooledCap)
	sc.rb = reuseCap(sc.rb, levMaxPooledCap)
	sc.peq = reuseCap(sc.peq, levMaxPooledCap*4)
	sc.pv = reuseCap(sc.pv, levMaxPooledCap/64+1)
	sc.mv = reuseCap(sc.mv, levMaxPooledCap/64+1)
	return true
}

func (sc *levScratch) row(n int) []int {
	if cap(sc.dp) < n {
		sc.dp = make([]int, n)
	} else {
		sc.dp = sc.dp[:n]
	}
	return sc.dp
}

// Levenshtein computes the exact rune-level Levenshtein edit distance between
// UTF-8 strings a and b with 0 B/op, 0 allocs/op via Myers bit-parallel
// O(N*ceil(M/64)) on stack for inputs <= 256 positions (with pooled fallback
// for longer inputs).
func Levenshtein(a, b []byte) int {
	if bytes.Equal(a, b) {
		return 0
	}
	if isAllASCII(a) && isAllASCII(b) {
		return levenshteinASCIIUnit(a, b)
	}
	return levenshteinUTF8(a, b, 1, 1, 1)
}

// LevenshteinWeighted computes the weighted rune-level Levenshtein distance
// with custom insertion, deletion, and substitution costs.
func LevenshteinWeighted(a, b []byte, insCost, delCost, subCost int) int {
	if bytes.Equal(a, b) {
		return 0
	}
	if insCost == 1 && delCost == 1 && subCost == 1 {
		if isAllASCII(a) && isAllASCII(b) {
			return levenshteinASCIIUnit(a, b)
		}
		return levenshteinUTF8(a, b, 1, 1, 1)
	}
	if isAllASCII(a) && isAllASCII(b) {
		return levenshteinASCIIWeighted(a, b, insCost, delCost, subCost)
	}
	return levenshteinUTF8(a, b, insCost, delCost, subCost)
}

// trimLevASCII strips shared leading and trailing ASCII bytes using 8-byte
// word comparisons before scalar cleanup.
func trimLevASCII(a, b []byte) ([]byte, []byte) {
	i := 0
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i+8 <= n && binary.LittleEndian.Uint64(a[i:i+8]) == binary.LittleEndian.Uint64(b[i:i+8]) {
		i += 8
	}
	for i < n && a[i] == b[i] {
		i++
	}
	a = a[i:]
	b = b[i:]

	la, lb := len(a), len(b)
	for la >= 8 && lb >= 8 && binary.LittleEndian.Uint64(a[la-8:la]) == binary.LittleEndian.Uint64(b[lb-8:lb]) {
		la -= 8
		lb -= 8
	}
	for la > 0 && lb > 0 && a[la-1] == b[lb-1] {
		la--
		lb--
	}
	return a[:la], b[:lb]
}

// levenshteinASCIIUnit computes unit-cost edit distance on pure ASCII slices
// using Myers bit-parallel DP (single-word up to 64, stack 4-word up to 256).
func levenshteinASCIIUnit(a, b []byte) int {
	a, b = trimLevASCII(a, b)
	n, m := len(a), len(b)
	if n == 0 {
		return m
	}
	if m == 0 {
		return n
	}
	if m > n {
		a, b = b, a
		n, m = m, n
	}
	if m == 1 {
		if bytes.IndexByte(a, b[0]) >= 0 {
			return n - 1
		}
		return n
	}
	if m <= 64 {
		return myersASCII64(a, b)
	}
	if m <= levMyersWords*64 {
		return myersASCII256(a, b)
	}
	return levenshteinASCIIDPRow(a, b, 1, 1, 1)
}

// myersASCII64WithTable runs Myers' single-word bit-parallel algorithm using a
// caller-owned zeroed [128]uint64 table, clearing only the slots written for b
// before returning so batched loops avoid zeroing 1 KiB per row.
func myersASCII64WithTable(a, b []byte, peq *[128]uint64) int {
	for j := 0; j < len(b); j++ {
		peq[b[j]&0x7f] |= uint64(1) << uint(j)
	}
	score := myersASCII64Run(a, len(b), peq)
	for j := 0; j < len(b); j++ {
		peq[b[j]&0x7f] = 0
	}
	return score
}

func myersASCII64Run(a []byte, m int, peq *[128]uint64) int {
	pv := ^uint64(0)
	mv := uint64(0)
	score := m
	lastBit := uint64(1) << uint(m-1)
	for i := 0; i < len(a); i++ {
		eq := peq[a[i]&0x7f]
		xv := eq | mv
		xh := (((eq & pv) + pv) ^ pv) | eq
		ph := mv | ^(xh | pv)
		mh := pv & xh
		if ph&lastBit != 0 {
			score++
		} else if mh&lastBit != 0 {
			score--
		}
		ph = (ph << 1) | 1
		mh <<= 1
		pv = mh | ^(xv | ph)
		mv = ph & xv
	}
	return score
}

// myersASCII64 computes exact unit-cost Levenshtein distance for 1 <= len(b) <= 64
// using Myers' (1999) single-word bit-parallel algorithm on the stack (0 allocs/op).
func myersASCII64(a, b []byte) int {
	var peq [128]uint64
	for j := 0; j < len(b); j++ {
		peq[b[j]&0x7f] |= uint64(1) << uint(j)
	}
	return myersASCII64Run(a, len(b), &peq)
}

func levenshteinWithTable(a, b []byte, peq *[128]uint64) int {
	if bytes.Equal(a, b) {
		return 0
	}
	if isAllASCII(a) && isAllASCII(b) {
		a, b = trimLevASCII(a, b)
		n, m := len(a), len(b)
		if n == 0 {
			return m
		}
		if m == 0 {
			return n
		}
		if m > n {
			a, b = b, a
			n, m = m, n
		}
		if m == 1 {
			if bytes.IndexByte(a, b[0]) >= 0 {
				return n - 1
			}
			return n
		}
		if m <= 64 {
			return myersASCII64WithTable(a, b, peq)
		}
		if m <= levMyersWords*64 {
			return myersASCII256(a, b)
		}
		return levenshteinASCIIDPRow(a, b, 1, 1, 1)
	}
	return levenshteinUTF8(a, b, 1, 1, 1)
}

// myersASCII256 computes exact unit-cost Levenshtein distance for 65 <= len(b) <= 256
// using Myers' multi-word bit-parallel algorithm with stack [4]uint64 vectors.
func myersASCII256(a, b []byte) int {
	words := (len(b) + 63) >> 6
	var peq [128][levMyersWords]uint64
	for j := 0; j < len(b); j++ {
		peq[b[j]&0x7f][j>>6] |= uint64(1) << uint(j&63)
	}
	var pv, mv [levMyersWords]uint64
	for w := 0; w < words; w++ {
		pv[w] = ^uint64(0)
	}
	score := len(b)
	lastWord := words - 1
	lastBit := uint64(1) << uint((len(b)-1)&63)
	for i := 0; i < len(a); i++ {
		eqs := &peq[a[i]&0x7f]
		var addCarry, phCarry, mhCarry uint64
		phCarry = 1
		for w := 0; w < words; w++ {
			eq := eqs[w]
			p := pv[w]
			m := mv[w]
			xv := eq | m
			// Propagate (eq & p) + p carry across 64-bit words.
			ep := eq & p
			sum1 := ep + p
			c1 := uint64(0)
			if sum1 < ep {
				c1 = 1
			}
			sum2 := sum1 + addCarry
			c2 := uint64(0)
			if sum2 < sum1 {
				c2 = 1
			}
			addCarry = c1 | c2
			xh := (sum2 ^ p) | eq
			ph := m | ^(xh | p)
			mh := p & xh
			if w == lastWord {
				if ph&lastBit != 0 {
					score++
				} else if mh&lastBit != 0 {
					score--
				}
			}
			nextPhCarry := ph >> 63
			nextMhCarry := mh >> 63
			ph = (ph << 1) | phCarry
			mh = (mh << 1) | mhCarry
			phCarry = nextPhCarry
			mhCarry = nextMhCarry
			pv[w] = mh | ^(xv | ph)
			mv[w] = ph & xv
		}
	}
	return score
}

func levenshteinASCIIWeighted(a, b []byte, insCost, delCost, subCost int) int {
	a, b = trimLevASCII(a, b)
	n, m := len(a), len(b)
	if n == 0 {
		return m * insCost
	}
	if m == 0 {
		return n * delCost
	}
	if m > n {
		a, b = b, a
		n, m = m, n
		insCost, delCost = delCost, insCost
	}
	return levenshteinASCIIDPRow(a, b, insCost, delCost, subCost)
}

func levenshteinASCIIDPRow(a, b []byte, insCost, delCost, subCost int) int {
	n, m := len(a), len(b)
	var dp []int
	var sc *levScratch
	if m > levStackLimit {
		sc = levScratchPool.Get()
		dp = sc.row(m + 1)
	} else {
		var stack [levStackLimit + 1]int
		dp = stack[:]
	}
	for j := 0; j <= m; j++ {
		dp[j] = j * insCost
	}
	for i := 1; i <= n; i++ {
		ca := a[i-1]
		diag := dp[0]
		dp[0] = i * delCost
		left := dp[0]
		for j := 1; j <= m; j++ {
			up := dp[j]
			v := diag
			if ca != b[j-1] {
				v += subCost
			}
			if d := up + delCost; d < v {
				v = d
			}
			if ins := left + insCost; ins < v {
				v = ins
			}
			diag = up
			dp[j] = v
			left = v
		}
	}
	res := dp[m]
	if sc != nil {
		levScratchPool.Put(sc)
	}
	return res
}

func decodeRunesInto(dst []rune, s []byte) []rune {
	for i := 0; i < len(s); {
		if s[i] < utf8.RuneSelf {
			dst = append(dst, rune(s[i]))
			i++
			continue
		}
		r, sz := utf8.DecodeRune(s[i:])
		dst = append(dst, r)
		i += sz
	}
	return dst
}

func levenshteinUTF8(a, b []byte, insCost, delCost, subCost int) int {
	na := utf8.RuneCount(a)
	nb := utf8.RuneCount(b)
	if na <= levStackLimit && nb <= levStackLimit {
		var bufA [levStackLimit]rune
		var bufB [levStackLimit]rune
		ra := decodeRunesInto(bufA[:0], a)
		rb := decodeRunesInto(bufB[:0], b)
		return levenshteinRunes(ra, rb, insCost, delCost, subCost, nil)
	}
	sc := levScratchPool.Get()
	if cap(sc.ra) < na {
		sc.ra = make([]rune, 0, na)
	}
	if cap(sc.rb) < nb {
		sc.rb = make([]rune, 0, nb)
	}
	ra := decodeRunesInto(sc.ra[:0], a)
	rb := decodeRunesInto(sc.rb[:0], b)
	sc.ra = ra
	sc.rb = rb
	res := levenshteinRunes(ra, rb, insCost, delCost, subCost, sc)
	levScratchPool.Put(sc)
	return res
}

func trimLevRunes(ra, rb []rune) ([]rune, []rune) {
	for len(ra) > 0 && len(rb) > 0 && ra[0] == rb[0] {
		ra = ra[1:]
		rb = rb[1:]
	}
	for len(ra) > 0 && len(rb) > 0 && ra[len(ra)-1] == rb[len(rb)-1] {
		ra = ra[:len(ra)-1]
		rb = rb[:len(rb)-1]
	}
	return ra, rb
}

// myersRunes64 computes exact unit-cost rune Levenshtein distance for
// 1 <= len(rb) <= 64 using a stack open-addressed rune->bitmask table (0 allocs/op).
func myersRunes64(ra, rb []rune) int {
	const tableSize = 128 // power of 2, load <= 0.5 for len(rb) <= 64
	const tableMask = tableSize - 1
	var keys [tableSize]rune
	var vals [tableSize]uint64
	var used [tableSize]bool
	for j := 0; j < len(rb); j++ {
		r := rb[j]
		slot := int((uint32(r) * 0x9e3779b1) & tableMask)
		for used[slot] && keys[slot] != r {
			slot = (slot + 1) & tableMask
		}
		used[slot] = true
		keys[slot] = r
		vals[slot] |= uint64(1) << uint(j)
	}
	pv := ^uint64(0)
	mv := uint64(0)
	score := len(rb)
	lastBit := uint64(1) << uint(len(rb)-1)
	for i := 0; i < len(ra); i++ {
		r := ra[i]
		slot := int((uint32(r) * 0x9e3779b1) & tableMask)
		var eq uint64
		for used[slot] {
			if keys[slot] == r {
				eq = vals[slot]
				break
			}
			slot = (slot + 1) & tableMask
		}
		xv := eq | mv
		xh := (((eq & pv) + pv) ^ pv) | eq
		ph := mv | ^(xh | pv)
		mh := pv & xh
		if ph&lastBit != 0 {
			score++
		} else if mh&lastBit != 0 {
			score--
		}
		ph = (ph << 1) | 1
		mh <<= 1
		pv = mh | ^(xv | ph)
		mv = ph & xv
	}
	return score
}

// sc is nil when both decoded inputs fit on the stack.
func levenshteinRunes(ra, rb []rune, insCost, delCost, subCost int, sc *levScratch) int {
	ra, rb = trimLevRunes(ra, rb)
	n, m := len(ra), len(rb)
	if n == 0 {
		return m * insCost
	}
	if m == 0 {
		return n * delCost
	}
	if m > n {
		ra, rb = rb, ra
		n, m = m, n
		insCost, delCost = delCost, insCost
	}
	if insCost == 1 && delCost == 1 && subCost == 1 {
		if m == 1 {
			target := rb[0]
			for i := 0; i < n; i++ {
				if ra[i] == target {
					return n - 1
				}
			}
			return n
		}
		if m <= 64 {
			return myersRunes64(ra, rb)
		}
	}
	var dp []int
	if sc != nil {
		dp = sc.row(m + 1)
	} else {
		var stack [levStackLimit + 1]int
		dp = stack[:]
	}
	for j := 0; j <= m; j++ {
		dp[j] = j * insCost
	}
	for i := 1; i <= n; i++ {
		ca := ra[i-1]
		diag := dp[0]
		dp[0] = i * delCost
		left := dp[0]
		for j := 1; j <= m; j++ {
			up := dp[j]
			v := diag
			if ca != rb[j-1] {
				v += subCost
			}
			if d := up + delCost; d < v {
				v = d
			}
			if ins := left + insCost; ins < v {
				v = ins
			}
			diag = up
			dp[j] = v
			left = v
		}
	}
	return dp[m]
}

// LevenshteinLessEqual computes the exact edit distance if it is <= maxD, or
// returns maxD + 1 immediately once the banded DP proves distance > maxD.
// Matches PostgreSQL 18.6: when maxD < 0, the distance is unbounded and the
// exact distance is returned. Executes with 0 B/op, 0 allocs/op on strings
// <= 255 runes.
func LevenshteinLessEqual(a, b []byte, maxD int) int {
	if bytes.Equal(a, b) {
		return 0
	}
	if maxD < 0 {
		return Levenshtein(a, b)
	}
	if len(a) == 0 {
		return utf8.RuneCount(b)
	}
	if len(b) == 0 {
		return utf8.RuneCount(a)
	}
	if maxD == 0 {
		return 1
	}
	if isAllASCII(a) && isAllASCII(b) {
		return levenshteinLessEqualASCII(a, b, maxD)
	}
	return levenshteinLessEqualUTF8(a, b, maxD)
}

// LevenshteinLessEqualWeighted computes weighted edit distance bounded by maxD
// using banded Ukkonen early-exit DP. When maxD < 0, returns the exact weighted
// distance (matching PostgreSQL 18.6). When actual distance > maxD, returns a
// value > maxD (exact empty-string cost when either input is empty).
func LevenshteinLessEqualWeighted(a, b []byte, insCost, delCost, subCost, maxD int) int {
	if bytes.Equal(a, b) {
		return 0
	}
	if maxD < 0 {
		return LevenshteinWeighted(a, b, insCost, delCost, subCost)
	}
	if insCost == 1 && delCost == 1 && subCost == 1 {
		return LevenshteinLessEqual(a, b, maxD)
	}
	if len(a) == 0 {
		return utf8.RuneCount(b) * insCost
	}
	if len(b) == 0 {
		return utf8.RuneCount(a) * delCost
	}
	if maxD == 0 && insCost > 0 && delCost > 0 && subCost > 0 {
		return 1
	}
	if isAllASCII(a) && isAllASCII(b) {
		return levenshteinLessEqualWeightedASCII(a, b, insCost, delCost, subCost, maxD)
	}
	d := levenshteinUTF8(a, b, insCost, delCost, subCost)
	if d > maxD {
		return maxD + 1
	}
	return d
}

func levenshteinLessEqualWeightedASCII(a, b []byte, insCost, delCost, subCost, maxD int) int {
	a, b = trimLevASCII(a, b)
	n, m := len(a), len(b)
	if n == 0 {
		return m * insCost
	}
	if m == 0 {
		return n * delCost
	}
	if m > n {
		a, b = b, a
		n, m = m, n
		insCost, delCost = delCost, insCost
	}
	// If any cost is 0, band width cannot be bounded safely by maxD.
	if insCost == 0 || delCost == 0 {
		d := levenshteinASCIIDPRow(a, b, insCost, delCost, subCost)
		if d > maxD {
			return maxD + 1
		}
		return d
	}
	// Lower bound: turning n chars into m chars needs at least (n-m)*delCost.
	if (n-m)*delCost > maxD {
		return maxD + 1
	}
	// Conservative diagonal band half-width covering all optimal paths <= maxD.
	bandDel := maxD / delCost
	bandIns := maxD / insCost
	band := bandDel
	if bandIns > band {
		band = bandIns
	}
	if band >= m {
		d := levenshteinASCIIDPRow(a, b, insCost, delCost, subCost)
		if d > maxD {
			return maxD + 1
		}
		return d
	}
	var dp []int
	var sc *levScratch
	if m > levStackLimit {
		sc = levScratchPool.Get()
		dp = sc.row(m + 1)
	} else {
		var stack [levStackLimit + 1]int
		dp = stack[:]
	}
	inf := maxD + 1
	for j := 0; j <= m; j++ {
		cost := j * insCost
		if cost > maxD {
			dp[j] = inf
		} else {
			dp[j] = cost
		}
	}
	for i := 1; i <= n; i++ {
		ca := a[i-1]
		lo := i - band
		if lo < 1 {
			lo = 1
		}
		hi := i + band
		if hi > m {
			hi = m
		}
		var diag, left int
		if lo == 1 {
			diag = dp[0]
			c := i * delCost
			if c > maxD {
				dp[0] = inf
			} else {
				dp[0] = c
			}
			left = dp[0]
		} else {
			diag = dp[lo-1]
			dp[lo-1] = inf
			left = inf
		}
		rowMin := left
		for j := lo; j <= hi; j++ {
			up := dp[j]
			v := diag
			if ca != b[j-1] {
				v += subCost
			}
			if d := up + delCost; d < v {
				v = d
			}
			if ins := left + insCost; ins < v {
				v = ins
			}
			if v > inf {
				v = inf
			}
			diag = up
			dp[j] = v
			left = v
			if v < rowMin {
				rowMin = v
			}
		}
		if hi < m {
			dp[hi+1] = inf
		}
		if rowMin > maxD {
			if sc != nil {
				levScratchPool.Put(sc)
			}
			return maxD + 1
		}
	}
	res := dp[m]
	if sc != nil {
		levScratchPool.Put(sc)
	}
	if res > maxD {
		return maxD + 1
	}
	return res
}

func levenshteinLessEqualASCII(a, b []byte, maxD int) int {
	a, b = trimLevASCII(a, b)
	n, m := len(a), len(b)
	if n == 0 {
		return m
	}
	if m == 0 {
		return n
	}
	if maxD == 1 {
		if n == 1 && m == 1 {
			return 1
		}
		return 2
	}
	diff := n - m
	if diff < 0 {
		diff = -diff
	}
	if diff > maxD {
		return maxD + 1
	}
	if m > n {
		a, b = b, a
		n, m = m, n
	}
	if m <= 64 && maxD >= m/2 {
		d := myersASCII64(a, b)
		if d > maxD {
			return maxD + 1
		}
		return d
	}
	if m <= levStackLimit && maxD < 65534 {
		inf := uint16(maxD + 1)
		var dp [levStackLimit + 1]uint16
		for j := 0; j <= m; j++ {
			if j <= maxD {
				dp[j] = uint16(j)
			} else {
				dp[j] = inf
			}
		}
		for i := 1; i <= n; i++ {
			ca := a[i-1]
			lo := i - maxD
			if lo < 1 {
				lo = 1
			}
			hi := i + maxD
			if hi > m {
				hi = m
			}
			var diag, left uint16
			if lo == 1 {
				diag = dp[0]
				if i <= maxD {
					dp[0] = uint16(i)
				} else {
					dp[0] = inf
				}
				left = dp[0]
			} else {
				diag = dp[lo-1]
				dp[lo-1] = inf
				left = inf
			}
			rowMin := left
			for j := lo; j <= hi; j++ {
				up := dp[j]
				v := diag
				if ca != b[j-1] {
					v++
				}
				if d := up + 1; d < v {
					v = d
				}
				if ins := left + 1; ins < v {
					v = ins
				}
				if v > inf {
					v = inf
				}
				diag = up
				dp[j] = v
				left = v
				if v < rowMin {
					rowMin = v
				}
			}
			if int(rowMin) > maxD {
				return maxD + 1
			}
		}
		if int(dp[m]) > maxD {
			return maxD + 1
		}
		return int(dp[m])
	}
	// Longer inputs fall back to banded pooled DP.
	sc := levScratchPool.Get()
	dp := sc.row(m + 1)
	inf := maxD + 1
	for j := 0; j <= m; j++ {
		if j <= maxD {
			dp[j] = j
		} else {
			dp[j] = inf
		}
	}
	for i := 1; i <= n; i++ {
		ca := a[i-1]
		lo := i - maxD
		if lo < 1 {
			lo = 1
		}
		hi := i + maxD
		if hi > m {
			hi = m
		}
		var diag, left int
		if lo == 1 {
			diag = dp[0]
			if i <= maxD {
				dp[0] = i
			} else {
				dp[0] = inf
			}
			left = dp[0]
		} else {
			diag = dp[lo-1]
			dp[lo-1] = inf
			left = inf
		}
		rowMin := left
		for j := lo; j <= hi; j++ {
			up := dp[j]
			v := diag
			if ca != b[j-1] {
				v++
			}
			if d := up + 1; d < v {
				v = d
			}
			if ins := left + 1; ins < v {
				v = ins
			}
			if v > inf {
				v = inf
			}
			diag = up
			dp[j] = v
			left = v
			if v < rowMin {
				rowMin = v
			}
		}
		if rowMin > maxD {
			levScratchPool.Put(sc)
			return maxD + 1
		}
	}
	res := dp[m]
	levScratchPool.Put(sc)
	if res > maxD {
		return maxD + 1
	}
	return res
}

func levenshteinLessEqualUTF8(a, b []byte, maxD int) int {
	na := utf8.RuneCount(a)
	nb := utf8.RuneCount(b)
	if na == 0 {
		return nb
	}
	if nb == 0 {
		return na
	}
	diff := na - nb
	if diff < 0 {
		diff = -diff
	}
	if diff > maxD {
		return maxD + 1
	}
	if na <= levStackLimit && nb <= levStackLimit {
		var bufA [levStackLimit]rune
		var bufB [levStackLimit]rune
		ra := decodeRunesInto(bufA[:0], a)
		rb := decodeRunesInto(bufB[:0], b)
		return levenshteinLessEqualRunes(ra, rb, maxD)
	}
	d := levenshteinUTF8(a, b, 1, 1, 1)
	if d > maxD {
		return maxD + 1
	}
	return d
}

func levenshteinLessEqualRunes(ra, rb []rune, maxD int) int {
	ra, rb = trimLevRunes(ra, rb)
	n, m := len(ra), len(rb)
	if n == 0 {
		return m
	}
	if m == 0 {
		return n
	}
	if maxD == 1 {
		if n == 1 && m == 1 {
			return 1
		}
		return 2
	}
	diff := n - m
	if diff < 0 {
		diff = -diff
	}
	if diff > maxD {
		return maxD + 1
	}
	if m > n {
		ra, rb = rb, ra
		n, m = m, n
	}
	if m <= 64 && maxD >= m/2 {
		d := myersRunes64(ra, rb)
		if d > maxD {
			return maxD + 1
		}
		return d
	}
	inf := uint16(maxD + 1)
	if maxD >= 65534 {
		d := levenshteinRunes(ra, rb, 1, 1, 1, nil)
		if d > maxD {
			return maxD + 1
		}
		return d
	}
	var dp [levStackLimit + 1]uint16
	for j := 0; j <= m; j++ {
		if j <= maxD {
			dp[j] = uint16(j)
		} else {
			dp[j] = inf
		}
	}
	for i := 1; i <= n; i++ {
		ca := ra[i-1]
		lo := i - maxD
		if lo < 1 {
			lo = 1
		}
		hi := i + maxD
		if hi > m {
			hi = m
		}
		var diag, left uint16
		if lo == 1 {
			diag = dp[0]
			if i <= maxD {
				dp[0] = uint16(i)
			} else {
				dp[0] = inf
			}
			left = dp[0]
		} else {
			diag = dp[lo-1]
			dp[lo-1] = inf
			left = inf
		}
		rowMin := left
		for j := lo; j <= hi; j++ {
			up := dp[j]
			v := diag
			if ca != rb[j-1] {
				v++
			}
			if d := up + 1; d < v {
				v = d
			}
			if ins := left + 1; ins < v {
				v = ins
			}
			if v > inf {
				v = inf
			}
			diag = up
			dp[j] = v
			left = v
			if v < rowMin {
				rowMin = v
			}
		}
		if int(rowMin) > maxD {
			return maxD + 1
		}
	}
	if int(dp[m]) > maxD {
		return maxD + 1
	}
	return int(dp[m])
}
