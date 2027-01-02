package ext

import (
	"encoding/binary"
	"math/bits"
	"unicode"
	"unicode/utf8"
)

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211

	asciiHighBits uint64 = 0x8080808080808080
	swarAddA      uint64 = 0x3f3f3f3f3f3f3f3f // byte + 0x3f sets bit 7 iff byte >= 'A' (0x41)
	swarAddZ      uint64 = 0x2525252525252525 // byte + 0x25 sets bit 7 iff byte >= 'Z'+1 (0x5b)
)

// lowerASCII8 folds 8 pure-ASCII bytes (every byte < 0x80) to lowercase
// branchlessly in parallel.
func lowerASCII8(w uint64) uint64 {
	geA := (w + swarAddA) & asciiHighBits
	gtZ := (w + swarAddZ) & asciiHighBits
	upper := geA &^ gtZ
	return w | (upper >> 2)
}

func isAllASCII(b []byte) bool {
	i := 0
	for ; i+8 <= len(b); i += 8 {
		if binary.LittleEndian.Uint64(b[i:i+8])&asciiHighBits != 0 {
			return false
		}
	}
	for ; i < len(b); i++ {
		if b[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func lowerASCIIByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// foldLatin1Lead2 folds a 2-byte UTF-8 Latin-1 Supplement uppercase letter
// (U+00C0..U+00D6, U+00D8..U+00DE, encoded as 0xC3 0x80..0x9E excluding 0x97)
// without invoking utf8.DecodeRune or unicode.ToLower.
func foldLatin1Byte2(b1 byte) (byte, bool) {
	if b1 >= 0x80 && b1 <= 0x9E && b1 != 0x97 {
		return b1 | 0x20, true
	}
	if b1 >= 0xA0 && b1 <= 0xBE && b1 != 0xB7 {
		return b1, true
	}
	return b1, false
}

// CitextEq compares a and b case-insensitively with an 8-byte SWAR ASCII fast
// path and UTF-8 rune-level lowercase folding, doing 0 B/op, 0 allocs/op on
// all inputs.
func CitextEq(a, b []byte) bool {
	if len(a) == len(b) {
		i := 0
		for ; i+8 <= len(a); i += 8 {
			wa := binary.LittleEndian.Uint64(a[i : i+8])
			wb := binary.LittleEndian.Uint64(b[i : i+8])
			if (wa|wb)&asciiHighBits != 0 {
				return citextEqUTF8(a[i:], b[i:])
			}
			if wa == wb {
				continue
			}
			if lowerASCII8(wa) != lowerASCII8(wb) {
				return false
			}
		}
		for ; i < len(a); i++ {
			ca, cb := a[i], b[i]
			if (ca | cb) >= utf8.RuneSelf {
				return citextEqUTF8(a[i:], b[i:])
			}
			if ca == cb {
				continue
			}
			if lowerASCIIByte(ca) != lowerASCIIByte(cb) {
				return false
			}
		}
		return true
	}
	if isAllASCII(a) && isAllASCII(b) {
		return false
	}
	return citextEqUTF8(a, b)
}

func citextEqUTF8(a, b []byte) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		// Inline SWAR ASCII run skip when both sides have 8 ASCII bytes left.
		if ia+8 <= len(a) && ib+8 <= len(b) {
			wa := binary.LittleEndian.Uint64(a[ia : ia+8])
			wb := binary.LittleEndian.Uint64(b[ib : ib+8])
			if (wa|wb)&asciiHighBits == 0 {
				if wa != wb && lowerASCII8(wa) != lowerASCII8(wb) {
					return false
				}
				ia += 8
				ib += 8
				continue
			}
		}
		ca, cb := a[ia], b[ib]
		if ca < utf8.RuneSelf && cb < utf8.RuneSelf {
			if ca != cb && lowerASCIIByte(ca) != lowerASCIIByte(cb) {
				return false
			}
			ia++
			ib++
			continue
		}
		if ca == 0xC3 && cb == 0xC3 && ia+1 < len(a) && ib+1 < len(b) {
			fa, oka := foldLatin1Byte2(a[ia+1])
			fb, okb := foldLatin1Byte2(b[ib+1])
			if oka && okb {
				if fa != fb {
					return false
				}
				ia += 2
				ib += 2
				continue
			}
		}
		return citextCmpUTF8(a[ia:], b[ib:]) == 0
	}
	return ia == len(a) && ib == len(b)
}

// CitextCmp performs case-insensitive lexicographical comparison returning
// -1, 0, or +1 with an 8-byte SWAR ASCII fast path and UTF-8 rune-level
// lowercase folding. Executes with 0 B/op, 0 allocs/op on both ASCII and UTF-8.
func CitextCmp(a, b []byte) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for ; i+8 <= n; i += 8 {
		wa := binary.LittleEndian.Uint64(a[i : i+8])
		wb := binary.LittleEndian.Uint64(b[i : i+8])
		if (wa|wb)&asciiHighBits != 0 {
			return citextCmpUTF8(a[i:], b[i:])
		}
		if wa == wb {
			continue
		}
		la := lowerASCII8(wa)
		lb := lowerASCII8(wb)
		if la == lb {
			continue
		}
		// Little-endian: lowest differing byte is the first string index that differs.
		idx := bits.TrailingZeros64(la^lb) >> 3
		ba := byte(la >> uint(idx*8))
		bb := byte(lb >> uint(idx*8))
		if ba < bb {
			return -1
		}
		return 1
	}
	for ; i < n; i++ {
		ca, cb := a[i], b[i]
		if (ca | cb) >= utf8.RuneSelf {
			return citextCmpUTF8(a[i:], b[i:])
		}
		if ca == cb {
			continue
		}
		la := lowerASCIIByte(ca)
		lb := lowerASCIIByte(cb)
		if la < lb {
			return -1
		}
		if la > lb {
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func citextCmpUTF8(a, b []byte) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ca, cb := a[ia], b[ib]
		if ca < utf8.RuneSelf && cb < utf8.RuneSelf {
			if ca != cb {
				la := lowerASCIIByte(ca)
				lb := lowerASCIIByte(cb)
				if la < lb {
					return -1
				}
				if la > lb {
					return 1
				}
			}
			ia++
			ib++
			continue
		}
		if ca == 0xC3 && cb == 0xC3 && ia+1 < len(a) && ib+1 < len(b) {
			fa, oka := foldLatin1Byte2(a[ia+1])
			fb, okb := foldLatin1Byte2(b[ib+1])
			if oka && okb {
				if fa < fb {
					return -1
				}
				if fa > fb {
					return 1
				}
				ia += 2
				ib += 2
				continue
			}
		}
		var ra, rb rune
		var sa, sb int
		if ca < utf8.RuneSelf {
			ra, sa = rune(lowerASCIIByte(ca)), 1
		} else {
			ra, sa = utf8.DecodeRune(a[ia:])
			ra = unicode.ToLower(ra)
		}
		if cb < utf8.RuneSelf {
			rb, sb = rune(lowerASCIIByte(cb)), 1
		} else {
			rb, sb = utf8.DecodeRune(b[ib:])
			rb = unicode.ToLower(rb)
		}
		if ra < rb {
			return -1
		}
		if ra > rb {
			return 1
		}
		ia += sa
		ib += sb
	}
	if ia < len(a) {
		return 1
	}
	if ib < len(b) {
		return -1
	}
	return 0
}

// CitextHash computes a deterministic 64-bit FNV-1a hash of the case-folded
// form of a so that CitextEq(a, b) always implies CitextHash(a) == CitextHash(b).
// Uses an 8-byte SWAR ASCII fast path and executes with 0 B/op, 0 allocs/op.
func CitextHash(a []byte) int64 {
	return CitextHashSeed(a, 0)
}

// CitextHashSeed computes a seeded 64-bit FNV-1a hash of the case-folded form
// of a (used by PostgreSQL citext_hash_extended). Zero allocations.
func CitextHashSeed(a []byte, seed uint64) int64 {
	h := fnvOffset64 ^ seed
	i := 0
	for ; i+8 <= len(a); i += 8 {
		w := binary.LittleEndian.Uint64(a[i : i+8])
		if w&asciiHighBits != 0 {
			break
		}
		lw := lowerASCII8(w)
		h ^= lw & 0xff
		h *= fnvPrime64
		h ^= (lw >> 8) & 0xff
		h *= fnvPrime64
		h ^= (lw >> 16) & 0xff
		h *= fnvPrime64
		h ^= (lw >> 24) & 0xff
		h *= fnvPrime64
		h ^= (lw >> 32) & 0xff
		h *= fnvPrime64
		h ^= (lw >> 40) & 0xff
		h *= fnvPrime64
		h ^= (lw >> 48) & 0xff
		h *= fnvPrime64
		h ^= lw >> 56
		h *= fnvPrime64
	}
	for i < len(a) {
		c := a[i]
		if c < utf8.RuneSelf {
			h ^= uint64(lowerASCIIByte(c))
			h *= fnvPrime64
			i++
			continue
		}
		if c == 0xC3 && i+1 < len(a) {
			if f1, ok := foldLatin1Byte2(a[i+1]); ok {
				h ^= 0xC3
				h *= fnvPrime64
				h ^= uint64(f1)
				h *= fnvPrime64
				i += 2
				continue
			}
		}
		r, size := utf8.DecodeRune(a[i:])
		r = unicode.ToLower(r)
		var enc [utf8.UTFMax]byte
		n := utf8.EncodeRune(enc[:], r)
		for j := 0; j < n; j++ {
			h ^= uint64(enc[j])
			h *= fnvPrime64
		}
		i += size
	}
	return int64(h)
}

func appendCitextLower(dst, src []byte) []byte {
	i := 0
	for ; i+8 <= len(src); i += 8 {
		w := binary.LittleEndian.Uint64(src[i : i+8])
		if w&asciiHighBits != 0 {
			break
		}
		dst = binary.LittleEndian.AppendUint64(dst, lowerASCII8(w))
	}
	for i < len(src) {
		c := src[i]
		if c < utf8.RuneSelf {
			dst = append(dst, lowerASCIIByte(c))
			i++
			continue
		}
		if c == 0xC3 && i+1 < len(src) {
			if f1, ok := foldLatin1Byte2(src[i+1]); ok {
				dst = append(dst, 0xC3, f1)
				i += 2
				continue
			}
		}
		r, size := utf8.DecodeRune(src[i:])
		r = unicode.ToLower(r)
		dst = utf8.AppendRune(dst, r)
		i += size
	}
	return dst
}

// citextCmpPreFolded compares an arbitrary slice a against an already
// lowercase-folded slice foldedB with 0 allocs/op.
func citextCmpPreFolded(a, foldedB []byte) int {
	n := len(a)
	if len(foldedB) < n {
		n = len(foldedB)
	}
	i := 0
	for ; i+8 <= n; i += 8 {
		wa := binary.LittleEndian.Uint64(a[i : i+8])
		wb := binary.LittleEndian.Uint64(foldedB[i : i+8])
		if (wa|wb)&asciiHighBits != 0 {
			return citextCmpUTF8(a[i:], foldedB[i:])
		}
		if wa == wb {
			continue
		}
		la := lowerASCII8(wa)
		if la == wb {
			continue
		}
		idx := bits.TrailingZeros64(la^wb) >> 3
		ba := byte(la >> uint(idx*8))
		bb := byte(wb >> uint(idx*8))
		if ba < bb {
			return -1
		}
		return 1
	}
	for ; i < n; i++ {
		ca, cb := a[i], foldedB[i]
		if (ca | cb) >= utf8.RuneSelf {
			return citextCmpUTF8(a[i:], foldedB[i:])
		}
		if ca == cb {
			continue
		}
		la := lowerASCIIByte(ca)
		if la < cb {
			return -1
		}
		if la > cb {
			return 1
		}
	}
	if len(a) < len(foldedB) {
		return -1
	}
	if len(a) > len(foldedB) {
		return 1
	}
	return 0
}

func citextEqPreFolded(a, foldedB []byte) bool {
	if len(a) == len(foldedB) {
		i := 0
		for ; i+8 <= len(a); i += 8 {
			wa := binary.LittleEndian.Uint64(a[i : i+8])
			wb := binary.LittleEndian.Uint64(foldedB[i : i+8])
			if (wa|wb)&asciiHighBits != 0 {
				return citextEqUTF8(a[i:], foldedB[i:])
			}
			if wa == wb {
				continue
			}
			if lowerASCII8(wa) != wb {
				return false
			}
		}
		for ; i < len(a); i++ {
			ca, cb := a[i], foldedB[i]
			if (ca | cb) >= utf8.RuneSelf {
				return citextEqUTF8(a[i:], foldedB[i:])
			}
			if ca == cb {
				continue
			}
			if lowerASCIIByte(ca) != cb {
				return false
			}
		}
		return true
	}
	if isAllASCII(a) && isAllASCII(foldedB) {
		return false
	}
	return citextEqUTF8(a, foldedB)
}

type citextBoolKernel struct {
	op func(a, b []byte) bool
	// prefoldedOp runs when b is Broadcast and pre-folded once on stack.
	prefoldedOp func(a, foldedB []byte) bool
}

func (k *citextBoolKernel) Arity() int         { return 2 }
func (k *citextBoolKernel) InputKind(int) Kind { return KindText }
func (k *citextBoolKernel) ReturnKind() Kind   { return KindBool }
func (k *citextBoolKernel) Strict() bool       { return true }

func (k *citextBoolKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("citext comparator expects 2 text arguments")
	}
	return AppendBool(dst, k.op(args[0].Bytes, args[1].Bytes)), KindBool, false, nil
}

func (k *citextBoolKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindText, rows) {
		return errInvalidArg("batch citext comparator expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetBool(rows)
	if b.Broadcast && k.prefoldedOp != nil && !b.IsNull(0) {
		var foldBuf [256]byte
		rawB := b.BytesAt(0)
		folded := foldBuf[:0]
		if len(rawB)*utf8.UTFMax <= len(foldBuf) || isAllASCII(rawB) && len(rawB) <= len(foldBuf) {
			folded = appendCitextLower(folded, rawB)
			for i := 0; i < rows; i++ {
				if a.IsNull(a.index(i)) {
					out.Nulls[i] = true
					continue
				}
				dst[i] = k.prefoldedOp(a.BytesAt(i), folded)
			}
			return nil
		}
	}
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) || b.IsNull(b.index(i)) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = k.op(a.BytesAt(i), b.BytesAt(i))
	}
	return nil
}

type citextCmpKernel struct{}

func (*citextCmpKernel) Arity() int         { return 2 }
func (*citextCmpKernel) InputKind(int) Kind { return KindText }
func (*citextCmpKernel) ReturnKind() Kind   { return KindInt64 }
func (*citextCmpKernel) Strict() bool       { return true }

func (*citextCmpKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("citext_cmp expects 2 text arguments")
	}
	return AppendInt64(dst, int64(CitextCmp(args[0].Bytes, args[1].Bytes))), KindInt64, false, nil
}

func (*citextCmpKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindText, rows) {
		return errInvalidArg("batch citext_cmp expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	dst := out.ResetInt64(rows)
	if b.Broadcast && !b.IsNull(0) {
		var foldBuf [256]byte
		rawB := b.BytesAt(0)
		if (isAllASCII(rawB) && len(rawB) <= len(foldBuf)) || len(rawB)*utf8.UTFMax <= len(foldBuf) {
			folded := appendCitextLower(foldBuf[:0], rawB)
			for i := 0; i < rows; i++ {
				if a.IsNull(a.index(i)) {
					out.Nulls[i] = true
					continue
				}
				dst[i] = int64(citextCmpPreFolded(a.BytesAt(i), folded))
			}
			return nil
		}
	}
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) || b.IsNull(b.index(i)) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = int64(CitextCmp(a.BytesAt(i), b.BytesAt(i)))
	}
	return nil
}

type citextHashKernel struct{}

func (*citextHashKernel) Arity() int         { return 1 }
func (*citextHashKernel) InputKind(int) Kind { return KindText }
func (*citextHashKernel) ReturnKind() Kind   { return KindInt64 }
func (*citextHashKernel) Strict() bool       { return true }

func (*citextHashKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 1 || args[0].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("citext_hash expects 1 text argument")
	}
	return AppendInt64(dst, CitextHash(args[0].Bytes)), KindInt64, false, nil
}

func (*citextHashKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 1 || !inputs[0].ValidFor(KindText, rows) {
		return errInvalidArg("batch citext_hash expects 1 text column")
	}
	a := &inputs[0]
	dst := out.ResetInt64(rows)
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = CitextHash(a.BytesAt(i))
	}
	return nil
}

type citextHashExtendedKernel struct{}

func (*citextHashExtendedKernel) Arity() int { return 2 }
func (*citextHashExtendedKernel) InputKind(i int) Kind {
	if i == 1 {
		return KindInt64
	}
	return KindText
}
func (*citextHashExtendedKernel) ReturnKind() Kind { return KindInt64 }
func (*citextHashExtendedKernel) Strict() bool     { return true }

func (*citextHashExtendedKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindInt64 {
		return dst, KindNull, false, errInvalidArg("citext_hash_extended expects (text, int64)")
	}
	return AppendInt64(dst, CitextHashSeed(args[0].Bytes, uint64(args[1].Int64))), KindInt64, false, nil
}

func (*citextHashExtendedKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindInt64, rows) {
		return errInvalidArg("batch citext_hash_extended expects (text, int64)")
	}
	a, s := &inputs[0], &inputs[1]
	dst := out.ResetInt64(rows)
	for i := 0; i < rows; i++ {
		si := s.index(i)
		if a.IsNull(a.index(i)) || s.IsNull(si) {
			out.Nulls[i] = true
			continue
		}
		dst[i] = CitextHashSeed(a.BytesAt(i), uint64(s.Int64[si]))
	}
	return nil
}

type citextSelectKernel struct {
	pickLarger bool
}

func (k *citextSelectKernel) Arity() int         { return 2 }
func (k *citextSelectKernel) InputKind(int) Kind { return KindText }
func (k *citextSelectKernel) ReturnKind() Kind   { return KindText }
func (k *citextSelectKernel) Strict() bool       { return true }

func (k *citextSelectKernel) pick(a, b []byte) []byte {
	c := CitextCmp(a, b)
	if (k.pickLarger && c >= 0) || (!k.pickLarger && c <= 0) {
		return a
	}
	return b
}

func (k *citextSelectKernel) EvalInto(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 || args[0].Kind != KindText || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("citext min/max expects 2 text arguments")
	}
	return append(dst, k.pick(args[0].Bytes, args[1].Bytes)...), KindText, false, nil
}

func (k *citextSelectKernel) EvalBatch(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if rows < 0 || out == nil || len(inputs) != 2 ||
		!inputs[0].ValidFor(KindText, rows) || !inputs[1].ValidFor(KindText, rows) {
		return errInvalidArg("batch citext min/max expects 2 text columns")
	}
	a, b := &inputs[0], &inputs[1]
	out.ResetBytes(KindText, rows, len(a.Bytes))
	for i := 0; i < rows; i++ {
		if a.IsNull(a.index(i)) || b.IsNull(b.index(i)) {
			out.Nulls[i] = true
			out.Offsets[i+1] = int32(len(out.Bytes))
			continue
		}
		out.Bytes = append(out.Bytes, k.pick(a.BytesAt(i), b.BytesAt(i))...)
		out.Offsets[i+1] = int32(len(out.Bytes))
	}
	return nil
}

func registerCitext() {
	e := &Extension{
		Name:        "citext",
		Version:     "1.8",
		Comment:     "data type for case-insensitive character strings",
		Schema:      "public",
		Relocatable: true,
	}
	e.AddKernel("citext_eq", &citextBoolKernel{
		op:          CitextEq,
		prefoldedOp: citextEqPreFolded,
	}, VolatilityImmutable)
	e.AddKernel("citext_ne", &citextBoolKernel{
		op:          func(a, b []byte) bool { return !CitextEq(a, b) },
		prefoldedOp: func(a, fb []byte) bool { return !citextEqPreFolded(a, fb) },
	}, VolatilityImmutable)
	e.AddKernel("citext_lt", &citextBoolKernel{
		op:          func(a, b []byte) bool { return CitextCmp(a, b) < 0 },
		prefoldedOp: func(a, fb []byte) bool { return citextCmpPreFolded(a, fb) < 0 },
	}, VolatilityImmutable)
	e.AddKernel("citext_le", &citextBoolKernel{
		op:          func(a, b []byte) bool { return CitextCmp(a, b) <= 0 },
		prefoldedOp: func(a, fb []byte) bool { return citextCmpPreFolded(a, fb) <= 0 },
	}, VolatilityImmutable)
	e.AddKernel("citext_gt", &citextBoolKernel{
		op:          func(a, b []byte) bool { return CitextCmp(a, b) > 0 },
		prefoldedOp: func(a, fb []byte) bool { return citextCmpPreFolded(a, fb) > 0 },
	}, VolatilityImmutable)
	e.AddKernel("citext_ge", &citextBoolKernel{
		op:          func(a, b []byte) bool { return CitextCmp(a, b) >= 0 },
		prefoldedOp: func(a, fb []byte) bool { return citextCmpPreFolded(a, fb) >= 0 },
	}, VolatilityImmutable)
	e.AddKernel("citext_cmp", &citextCmpKernel{}, VolatilityImmutable)
	e.AddKernel("citext_hash", &citextHashKernel{}, VolatilityImmutable)
	e.AddKernel("citext_hash_extended", &citextHashExtendedKernel{}, VolatilityImmutable)
	e.AddKernel("citext_smaller", &citextSelectKernel{pickLarger: false}, VolatilityImmutable)
	e.AddKernel("citext_larger", &citextSelectKernel{pickLarger: true}, VolatilityImmutable)
	defaultRegistry.MustRegister(e)
}
