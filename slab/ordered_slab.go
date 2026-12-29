package slab

import (
	"cmp"
	"encoding/binary"

	"github.com/thesyncim/vibejson/x/byteview"
)

func AppendSlabScalar(dst []byte, s Scalar) []byte {
	tag := byte(s.kind)
	switch s.kind {
	case kindNull:
		if s.raw != nil {
			tag |= slabFlagA
		}
		return append(dst, tag)
	case kindBool:
		if s.bval {
			tag |= slabFlagA
		}
		return append(dst, tag)
	case kindNumber:
		if s.isInt {
			tag |= slabFlagA
			if len(s.num) == 0 && len(s.raw) == 0 {
				return binary.AppendVarint(append(dst, tag), s.ival)
			}
		}
		if len(s.num) > 0 {
			tag |= slabFlagB
		}
		if len(s.raw) > 0 {
			if equalBytes(s.raw, s.num) {
				tag |= slabFlagD
			} else {
				tag |= slabFlagC
			}
		}
		dst = append(dst, tag)
		if tag&slabFlagA != 0 {
			dst = binary.AppendVarint(dst, s.ival)
		}
		if tag&slabFlagB != 0 {
			dst = binary.AppendUvarint(dst, uint64(len(s.num)))
			dst = append(dst, s.num...)
		}
		if tag&slabFlagC != 0 {
			dst = binary.AppendUvarint(dst, uint64(len(s.raw)))
			dst = append(dst, s.raw...)
		}
		return dst
	case kindString:
		if len(s.raw) == len(s.sval)+2 && s.raw[0] == '"' && s.raw[len(s.raw)-1] == '"' &&
			byteview.String(s.raw[1:len(s.raw)-1]) == s.sval {
			tag |= slabFlagA
			dst = append(dst, tag)
			dst = binary.AppendUvarint(dst, uint64(len(s.raw)))
			return append(dst, s.raw...)
		}
		if len(s.raw) > 0 {
			tag |= slabFlagB
		}
		dst = append(dst, tag)
		dst = binary.AppendUvarint(dst, uint64(len(s.sval)))
		dst = append(dst, s.sval...)
		if tag&slabFlagB != 0 {
			dst = binary.AppendUvarint(dst, uint64(len(s.raw)))
			dst = append(dst, s.raw...)
		}
		return dst
	case kindContainer:
		if len(s.sval) > 0 {
			tag |= slabFlagA
		}
		dst = append(dst, tag)
		dst = binary.AppendUvarint(dst, uint64(len(s.raw)))
		dst = append(dst, s.raw...)
		if tag&slabFlagA != 0 {
			dst = binary.AppendUvarint(dst, uint64(len(s.sval)))
			dst = append(dst, s.sval...)
		}
		return dst
	default:
		return append(dst, tag)
	}
}

func DecodeSlabScalar(b []byte, pos int) (Scalar, int) {
	tag := b[pos]
	pos++
	switch ScalarKind(tag & slabKindMask) {
	case kindNull:
		var raw []byte
		if tag&slabFlagA != 0 {
			raw = nullBytes
		}
		return Scalar{kind: kindNull, raw: raw}, pos
	case kindBool:
		bval := tag&slabFlagA != 0
		raw := falseBytes
		if bval {
			raw = trueBytes
		}
		return Scalar{kind: kindBool, bval: bval, raw: raw}, pos
	case kindNumber:
		s := Scalar{kind: kindNumber, isInt: tag&slabFlagA != 0}
		if s.isInt {
			ival, n := binary.Varint(b[pos:])
			s.ival = ival
			pos += n
		}
		if tag&slabFlagB != 0 {
			l, n := binary.Uvarint(b[pos:])
			pos += n
			s.num = b[pos : pos+int(l)]
			pos += int(l)
		}
		if tag&slabFlagD != 0 {
			s.raw = s.num
		} else if tag&slabFlagC != 0 {
			l, n := binary.Uvarint(b[pos:])
			pos += n
			s.raw = b[pos : pos+int(l)]
			pos += int(l)
		}
		return s, pos
	case kindString:
		if tag&slabFlagA != 0 {
			l, n := binary.Uvarint(b[pos:])
			pos += n
			raw := b[pos : pos+int(l)]
			pos += int(l)
			return Scalar{kind: kindString, sval: byteview.String(raw[1 : len(raw)-1]), raw: raw}, pos
		}
		l, n := binary.Uvarint(b[pos:])
		pos += n
		sval := byteview.String(b[pos : pos+int(l)])
		pos += int(l)
		var raw []byte
		if tag&slabFlagB != 0 {
			rl, rn := binary.Uvarint(b[pos:])
			pos += rn
			raw = b[pos : pos+int(rl)]
			pos += int(rl)
		}
		return Scalar{kind: kindString, sval: sval, raw: raw}, pos
	case kindContainer:
		l, n := binary.Uvarint(b[pos:])
		pos += n
		raw := b[pos : pos+int(l)]
		pos += int(l)
		var sval string
		if tag&slabFlagA != 0 {
			sl, sn := binary.Uvarint(b[pos:])
			pos += sn
			sval = byteview.String(b[pos : pos+int(sl)])
			pos += int(sl)
		}
		return Scalar{kind: kindContainer, raw: raw, sval: sval}, pos
	default:
		return Scalar{kind: kindNull}, pos
	}
}

func skipSlabBytes(b []byte, pos int) int {
	l, n := binary.Uvarint(b[pos:])
	return pos + n + int(l)
}

func skipSlabNumberTail(b []byte, pos int, tag byte) int {
	if tag&slabFlagB != 0 {
		pos = skipSlabBytes(b, pos)
	}
	if tag&slabFlagC != 0 {
		pos = skipSlabBytes(b, pos)
	}
	return pos
}

func SkipSlabScalar(b []byte, pos int) int {
	tag := b[pos]
	pos++
	switch ScalarKind(tag & slabKindMask) {
	case kindNull, kindBool:
		return pos
	case kindNumber:
		if tag&slabFlagA != 0 {
			_, n := binary.Varint(b[pos:])
			pos += n
		}
		return skipSlabNumberTail(b, pos, tag)
	case kindString:
		pos = skipSlabBytes(b, pos)
		if tag&slabFlagA == 0 && tag&slabFlagB != 0 {
			pos = skipSlabBytes(b, pos)
		}
		return pos
	case kindContainer:
		pos = skipSlabBytes(b, pos)
		if tag&slabFlagA != 0 {
			pos = skipSlabBytes(b, pos)
		}
		return pos
	default:
		return pos
	}
}

func readSlabStringView(b []byte, pos int, tag byte) (string, int) {
	if tag&slabFlagA != 0 {
		l, n := binary.Uvarint(b[pos:])
		pos += n
		raw := b[pos : pos+int(l)]
		return byteview.String(raw[1 : len(raw)-1]), pos + int(l)
	}
	l, n := binary.Uvarint(b[pos:])
	pos += n
	sval := byteview.String(b[pos : pos+int(l)])
	pos += int(l)
	if tag&slabFlagB != 0 {
		pos = skipSlabBytes(b, pos)
	}
	return sval, pos
}

func dirCmp[T cmp.Ordered](a, b T, dir Direction) int {
	c := cmp.Compare(a, b)
	if dir.descending() {
		return -c
	}
	return c
}

func CompareSlabScalar(ab []byte, ap int, bb []byte, bp int, dir Direction) (int, int, int) {
	atag, btag := ab[ap], bb[bp]
	ak, bk := ScalarKind(atag&slabKindMask), ScalarKind(btag&slabKindMask)
	if ak == kindNull || bk == kindNull {
		if c := CompareOrderedNulls(ak == kindNull, bk == kindNull, dir); c != 0 {
			return c, 0, 0
		}
		return 0, ap + 1, bp + 1
	}
	if ak != bk {
		return dirCmp(ak, bk, dir), 0, 0
	}
	switch ak {
	case kindBool:
		av, bv := atag&slabFlagA != 0, btag&slabFlagA != 0
		if av == bv {
			return 0, ap + 1, bp + 1
		}
		return dirCmp(boolInt(av), boolInt(bv), dir), 0, 0
	case kindNumber:
		if atag&slabFlagA != 0 && btag&slabFlagA != 0 {
			ai, an := binary.Varint(ab[ap+1:])
			bi, bn := binary.Varint(bb[bp+1:])
			if ai != bi {
				return dirCmp(ai, bi, dir), 0, 0
			}
			return 0, skipSlabNumberTail(ab, ap+1+an, atag), skipSlabNumberTail(bb, bp+1+bn, btag)
		}
	case kindString:
		as, ap2 := readSlabStringView(ab, ap+1, atag)
		bs, bp2 := readSlabStringView(bb, bp+1, btag)
		if as == bs {
			return 0, ap2, bp2
		}
		return dirCmp(as, bs, dir), 0, 0
	}
	as, ap2 := DecodeSlabScalar(ab, ap)
	bs, bp2 := DecodeSlabScalar(bb, bp)
	return CompareOrderedScalar(as, bs, dir), ap2, bp2
}
