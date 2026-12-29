package pinnedjoin

import (
	"bytes"
	"errors"
	"hash/maphash"
	"math/big"
	"math/bits"
	"strconv"
)

const (
	joinBuildEmpty           int32  = -1
	joinBuildBloomMinEntries        = 64
	joinBloomBits                   = 16
	joinBloomMaxBytes               = 1 << 20
	joinHashTrue             uint64 = 1
	joinHashFalse            uint64 = 2
)

var (
	errJoinTableFull = errors.New("pinnedjoin: hash table size overflow")
	joinBloomSalt    = [8]uint32{
		0x47b6137b, 0x44974d91, 0x8824ad5b, 0xa2b7289d,
		0x705495c7, 0x2df1424b, 0x9efc4947, 0x5c6bfb31,
	}
)

// ScalarKind classifies a join key scalar value.
type ScalarKind uint8

const (
	kindNull ScalarKind = iota
	kindBool
	kindNumber
	kindString
)

const (
	KindNull   = kindNull
	KindBool   = kindBool
	KindNumber = kindNumber
	KindString = kindString
)

// Scalar is a host-independent join key scalar.
type Scalar struct {
	kind  ScalarKind
	isInt bool
	bval  bool
	ival  int64
	num   []byte
	sval  string
	raw   []byte
}

// NewNullScalar returns a NULL join key.
func NewNullScalar() Scalar { return Scalar{kind: kindNull} }

// NewBoolScalar returns a boolean join key.
func NewBoolScalar(v bool) Scalar { return Scalar{kind: kindBool, bval: v} }

// NewIntScalar returns an exact int64 join key.
func NewIntScalar(v int64) Scalar { return Scalar{kind: kindNumber, isInt: true, ival: v} }

// NewNumberScalar returns a decimal number join key.
func NewNumberScalar(num []byte) Scalar { return Scalar{kind: kindNumber, num: num, raw: num} }

// NewStringScalar returns a string join key.
func NewStringScalar(s string) Scalar { return Scalar{kind: kindString, sval: s} }

func fillSlice[T any](dst []T, v T) {
	for i := range dst {
		dst[i] = v
	}
}

func joinBuildBuckets(n int) (int, error) {
	if n < 0 {
		return 0, errJoinTableFull
	}
	size := 8
	for size < n*2 {
		if size > int(^uint(0)>>2) {
			return 0, errJoinTableFull
		}
		size <<= 1
	}
	return size, nil
}

type joinBloomBlock [8]uint32

type joinBloom struct {
	blocks   []joinBloomBlock
	mask     uint32
	active   bool
	inserted uint64
}

func (b *joinBloom) init(expected int) {
	if expected <= 0 {
		*b = joinBloom{}
		return
	}
	wantBits := uint64(expected) * joinBloomBits
	blocks := int((wantBits + 255) / 256)
	if blocks < 1 {
		blocks = 1
	}
	pow := 1 << bits.Len(uint(blocks-1))
	maxBlocks := joinBloomMaxBytes / 32
	if pow > maxBlocks {
		pow = maxBlocks
	}
	b.blocks = make([]joinBloomBlock, pow)
	b.mask = uint32(pow - 1)
	b.active = true
	b.inserted = 0
}

func (b *joinBloom) reset(expected int) {
	b.init(expected)
}

func (b *joinBloom) insertBatch(hashes []uint64) {
	if !b.active {
		return
	}
	for _, h := range hashes {
		b.blocks[uint32(h>>32)&b.mask].insert(uint32(h))
	}
	b.inserted += uint64(len(hashes))
}

func (b *joinBloom) selectAdmitted(hashes []uint64, dst []uint32, _ any) []uint32 {
	if !b.active {
		dst = dst[:0]
		for i := range hashes {
			dst = append(dst, uint32(i))
		}
		return dst
	}
	dst = dst[:0]
	for i, h := range hashes {
		if b.blocks[uint32(h>>32)&b.mask].test(uint32(h)) {
			dst = append(dst, uint32(i))
		}
	}
	return dst
}

func (blk *joinBloomBlock) insert(low uint32) {
	for i := range 8 {
		bit := (low * joinBloomSalt[i]) >> 27
		blk[i] |= 1 << bit
	}
}

func (blk *joinBloomBlock) test(low uint32) bool {
	for i := range 8 {
		bit := (low * joinBloomSalt[i]) >> 27
		if blk[i]&(1<<bit) == 0 {
			return false
		}
	}
	return true
}

func (b *joinBloom) add(h uint64) {
	if !b.active {
		return
	}
	b.blocks[uint32(h>>32)&b.mask].insert(uint32(h))
	b.inserted++
}

func (b *joinBloom) mayContain(h uint64) bool {
	if !b.active {
		return true
	}
	return b.blocks[uint32(h>>32)&b.mask].test(uint32(h))
}

func hashExactJoinInt64(seed maphash.Seed, v int64) uint64 {
	var h maphash.Hash
	h.SetSeed(seed)
	var buf [8]byte
	u := uint64(v)
	buf[0], buf[1], buf[2], buf[3] = byte(u), byte(u>>8), byte(u>>16), byte(u>>24)
	buf[4], buf[5], buf[6], buf[7] = byte(u>>32), byte(u>>40), byte(u>>48), byte(u>>56)
	h.WriteByte(byte(kindNumber))
	_, _ = h.Write(buf[:])
	return h.Sum64()
}

func hashInt64Chunk(seed maphash.Seed, keys []int64, hashes []uint64) {
	for i := range keys {
		hashes[i] = hashExactJoinInt64(seed, keys[i])
	}
}

func hashExactJoinNumber(seed maphash.Seed, raw []byte) uint64 {
	if v, ok := scalarExactInt64(Scalar{kind: kindNumber, num: raw}); ok {
		return hashExactJoinInt64(seed, v)
	}
	var h maphash.Hash
	h.SetSeed(seed)
	h.WriteByte(byte(kindNumber))
	var r big.Rat
	if _, ok := r.SetString(string(raw)); ok {
		_, _ = h.WriteString(r.RatString())
	} else {
		_, _ = h.Write(raw)
	}
	return h.Sum64()
}

func hashJoinValue(seed maphash.Seed, s Scalar) uint64 {
	switch s.kind {
	case kindBool:
		if s.bval {
			return joinHashTrue
		}
		return joinHashFalse
	case kindNumber:
		if s.isInt {
			return hashExactJoinInt64(seed, s.ival)
		}
		return hashExactJoinNumber(seed, s.num)
	case kindString:
		return maphash.String(seed, s.sval)
	default:
		return maphash.Bytes(seed, s.raw)
	}
}

func scalarExactInt64(s Scalar) (int64, bool) {
	if s.kind != kindNumber {
		return 0, false
	}
	if s.isInt {
		return s.ival, true
	}
	if len(s.num) == 0 {
		return 0, false
	}
	v, err := strconv.ParseInt(string(s.num), 10, 64)
	if err == nil {
		return v, true
	}
	var r big.Rat
	if _, ok := r.SetString(string(s.num)); ok && r.IsInt() && r.Num().IsInt64() {
		return r.Num().Int64(), true
	}
	return 0, false
}

func compareScalar(a, b Scalar) int {
	if a.kind != b.kind {
		if a.kind < b.kind {
			return -1
		}
		return 1
	}
	switch a.kind {
	case kindNull:
		return 0
	case kindBool:
		if a.bval == b.bval {
			return 0
		}
		if !a.bval {
			return -1
		}
		return 1
	case kindNumber:
		ai, aok := scalarExactInt64(a)
		bi, bok := scalarExactInt64(b)
		if aok && bok {
			switch {
			case ai < bi:
				return -1
			case ai > bi:
				return 1
			default:
				return 0
			}
		}
		var ar, br big.Rat
		_, okA := ar.SetString(string(a.num))
		_, okB := br.SetString(string(b.num))
		if okA && okB {
			return ar.Cmp(&br)
		}
		return bytes.Compare(a.num, b.num)
	case kindString:
		switch {
		case a.sval < b.sval:
			return -1
		case a.sval > b.sval:
			return 1
		default:
			return 0
		}
	default:
		return 0
	}
}
