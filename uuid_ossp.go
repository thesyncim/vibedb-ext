package ext

import (
	"crypto/md5"
	crand "crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"hash"
	randv2 "math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thesyncim/vibemem/scratchlease"
)

// Standard RFC 4122 UUID namespace constants.
var (
	UUIDNamespaceDNS  = [16]byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	UUIDNamespaceURL  = [16]byte{0x6b, 0xa7, 0xb8, 0x11, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	UUIDNamespaceOID  = [16]byte{0x6b, 0xa7, 0xb8, 0x12, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
	UUIDNamespaceX500 = [16]byte{0x6b, 0xa7, 0xb8, 0x14, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}
)

const (
	uuidTextLen   = 36
	uuidNilString = "00000000-0000-0000-0000-000000000000"
	hexLower      = "0123456789abcdef"

	// Offset between Unix epoch (1970-01-01) and Gregorian/UUID epoch (1582-10-15)
	// in 100-nanosecond intervals.
	uuidEpochOffset100ns int64 = 122192928000000000
)

// chacha8LeasePool holds bounded ChaCha8 CSPRNG instances seeded from
// crypto/rand via vibemem's lock-free scratchlease.Pool (zero raw sync.Pool).
var chacha8LeasePool scratchlease.Pool[randv2.ChaCha8]

func acquireChaCha8() *randv2.ChaCha8 {
	if rng := chacha8LeasePool.Get(); rng != nil {
		return rng
	}
	var seed [32]byte
	if _, err := crand.Read(seed[:]); err != nil {
		panic("ext: crypto/rand failed to seed ChaCha8: " + err.Error())
	}
	return randv2.NewChaCha8(seed)
}

func releaseChaCha8(rng *randv2.ChaCha8) {
	chacha8LeasePool.Put(rng)
}

type sha1Scratch struct {
	h   hash.Hash
	ns  [16]byte
	sum [sha1.Size]byte
}

type md5Scratch struct {
	h   hash.Hash
	ns  [16]byte
	sum [md5.Size]byte
}

var (
	sha1LeasePool scratchlease.Pool[sha1Scratch]
	md5LeasePool  scratchlease.Pool[md5Scratch]
)

func acquireSHA1() *sha1Scratch {
	if s := sha1LeasePool.Get(); s != nil {
		return s
	}
	return &sha1Scratch{h: sha1.New()}
}

func releaseSHA1(s *sha1Scratch) {
	s.h.Reset()
	*s = sha1Scratch{h: s.h}
	sha1LeasePool.Put(s)
}

func acquireMD5() *md5Scratch {
	if s := md5LeasePool.Get(); s != nil {
		return s
	}
	return &md5Scratch{h: md5.New()}
}

func releaseMD5(s *md5Scratch) {
	s.h.Reset()
	*s = md5Scratch{h: s.h}
	md5LeasePool.Put(s)
}

// Monotonic clock state for RFC 4122 UUID v1/v1mc generation.
var (
	uuidV1InitOnce sync.Once
	uuidV1NodeID   [6]byte
	uuidV1ClockSeq uint32
	uuidV1LastTime atomic.Int64
)

func initUUIDV1State() {
	uuidV1InitOnce.Do(func() {
		var rnd [8]byte
		if _, err := crand.Read(rnd[:]); err != nil {
			panic("ext: crypto/rand failed to seed UUIDv1 state: " + err.Error())
		}
		copy(uuidV1NodeID[:], rnd[:6])
		// Per RFC 4122 §4.5, when using a randomly generated node ID, set the multicast bit.
		uuidV1NodeID[0] |= 0x01
		uuidV1ClockSeq = uint32(binary.BigEndian.Uint16(rnd[6:8]) & 0x3fff)
	})
}

func nextUUIDV1Timestamp() (uint64, uint16) {
	initUUIDV1State()
	now := time.Now().UnixNano()/100 + uuidEpochOffset100ns
	for {
		last := uuidV1LastTime.Load()
		next := now
		if next <= last {
			next = last + 1
		}
		if uuidV1LastTime.CompareAndSwap(last, next) {
			return uint64(next), uint16(uuidV1ClockSeq & 0x3fff)
		}
	}
}

// fillRandomBytes fills dst with cryptographically strong random bytes using a
// bounded ChaCha8 stream seeded from crypto/rand. Zero allocations per call.
func fillRandomBytes(dst []byte) {
	if len(dst) == 0 {
		return
	}
	rng := acquireChaCha8()
	i := 0
	for ; i+8 <= len(dst); i += 8 {
		binary.LittleEndian.PutUint64(dst[i:i+8], rng.Uint64())
	}
	if i < len(dst) {
		var tail [8]byte
		binary.LittleEndian.PutUint64(tail[:], rng.Uint64())
		copy(dst[i:], tail[:len(dst)-i])
	}
	releaseChaCha8(rng)
}

func appendUUIDv1WithNode(dst []byte, node [6]byte) []byte {
	ts, clkSeq := nextUUIDV1Timestamp()
	var raw [16]byte
	binary.BigEndian.PutUint32(raw[0:4], uint32(ts))
	binary.BigEndian.PutUint16(raw[4:6], uint16(ts>>32))
	binary.BigEndian.PutUint16(raw[6:8], uint16((ts>>48)&0x0fff)|0x1000) // version 1
	raw[8] = byte((clkSeq>>8)&0x3f) | 0x80                               // RFC 4122 variant 10xx
	raw[9] = byte(clkSeq)
	copy(raw[10:16], node[:])
	return appendUUIDHex(dst, raw)
}

// AppendUUIDv1 appends an RFC 4122 version 1 time-based UUID directly to dst
// with 0 B/op, 0 allocs/op.
func AppendUUIDv1(dst []byte) []byte {
	initUUIDV1State()
	return appendUUIDv1WithNode(dst, uuidV1NodeID)
}

// AppendUUIDv1MC appends an RFC 4122 version 1 time-based UUID with a fresh
// random multicast node ID (matching uuid-ossp uuid_generate_v1mc) directly
// to dst with 0 B/op, 0 allocs/op.
func AppendUUIDv1MC(dst []byte) []byte {
	var node [6]byte
	fillRandomBytes(node[:])
	node[0] |= 0x01 // multicast bit
	return appendUUIDv1WithNode(dst, node)
}

// AppendUUIDv3 appends a deterministic RFC 4122 version 3 (MD5) UUID for
// (ns, name) directly to dst with 0 B/op, 0 allocs/op.
func AppendUUIDv3(dst []byte, ns [16]byte, name []byte) []byte {
	var digest [md5.Size]byte
	if len(name) <= 240 {
		var buf [256]byte
		copy(buf[:16], ns[:])
		copy(buf[16:], name)
		digest = md5.Sum(buf[:16+len(name)])
	} else {
		s := acquireMD5()
		s.ns = ns
		_, _ = s.h.Write(s.ns[:])
		_, _ = s.h.Write(name)
		s.h.Sum(s.sum[:0])
		digest = s.sum
		releaseMD5(s)
	}
	var raw [16]byte
	copy(raw[:], digest[:16])
	raw[6] = (raw[6] & 0x0f) | 0x30 // version 3
	raw[8] = (raw[8] & 0x3f) | 0x80 // RFC 4122 variant 10xx
	return appendUUIDHex(dst, raw)
}

// AppendUUIDv4 appends a random RFC 4122 version 4 UUID (36 lowercase ASCII
// bytes) directly to dst with 0 B/op, 0 allocs/op.
func AppendUUIDv4(dst []byte) []byte {
	rng := acquireChaCha8()
	lo := rng.Uint64()
	hi := rng.Uint64()
	releaseChaCha8(rng)

	var raw [16]byte
	binary.LittleEndian.PutUint64(raw[0:8], lo)
	binary.LittleEndian.PutUint64(raw[8:16], hi)
	raw[6] = (raw[6] & 0x0f) | 0x40 // version 4
	raw[8] = (raw[8] & 0x3f) | 0x80 // RFC 4122 variant 10xx
	return appendUUIDHex(dst, raw)
}

// AppendUUIDv5 appends a deterministic RFC 4122 version 5 (SHA-1) UUID for
// (ns, name) directly to dst with 0 B/op, 0 allocs/op.
func AppendUUIDv5(dst []byte, ns [16]byte, name []byte) []byte {
	var digest [sha1.Size]byte
	if len(name) <= 240 {
		var buf [256]byte
		copy(buf[:16], ns[:])
		copy(buf[16:], name)
		digest = sha1.Sum(buf[:16+len(name)])
	} else {
		s := acquireSHA1()
		s.ns = ns
		_, _ = s.h.Write(s.ns[:])
		_, _ = s.h.Write(name)
		s.h.Sum(s.sum[:0])
		digest = s.sum
		releaseSHA1(s)
	}
	var raw [16]byte
	copy(raw[:], digest[:16])
	raw[6] = (raw[6] & 0x0f) | 0x50 // version 5
	raw[8] = (raw[8] & 0x3f) | 0x80 // RFC 4122 variant 10xx
	return appendUUIDHex(dst, raw)
}

// appendUUIDHex formats 16 raw UUID bytes into 36 lowercase hyphenated ASCII
// bytes appended to dst without allocating.
func appendUUIDHex(dst []byte, raw [16]byte) []byte {
	var out [uuidTextLen]byte
	out[0] = hexLower[raw[0]>>4]
	out[1] = hexLower[raw[0]&0x0f]
	out[2] = hexLower[raw[1]>>4]
	out[3] = hexLower[raw[1]&0x0f]
	out[4] = hexLower[raw[2]>>4]
	out[5] = hexLower[raw[2]&0x0f]
	out[6] = hexLower[raw[3]>>4]
	out[7] = hexLower[raw[3]&0x0f]
	out[8] = '-'
	out[9] = hexLower[raw[4]>>4]
	out[10] = hexLower[raw[4]&0x0f]
	out[11] = hexLower[raw[5]>>4]
	out[12] = hexLower[raw[5]&0x0f]
	out[13] = '-'
	out[14] = hexLower[raw[6]>>4]
	out[15] = hexLower[raw[6]&0x0f]
	out[16] = hexLower[raw[7]>>4]
	out[17] = hexLower[raw[7]&0x0f]
	out[18] = '-'
	out[19] = hexLower[raw[8]>>4]
	out[20] = hexLower[raw[8]&0x0f]
	out[21] = hexLower[raw[9]>>4]
	out[22] = hexLower[raw[9]&0x0f]
	out[23] = '-'
	out[24] = hexLower[raw[10]>>4]
	out[25] = hexLower[raw[10]&0x0f]
	out[26] = hexLower[raw[11]>>4]
	out[27] = hexLower[raw[11]&0x0f]
	out[28] = hexLower[raw[12]>>4]
	out[29] = hexLower[raw[12]&0x0f]
	out[30] = hexLower[raw[13]>>4]
	out[31] = hexLower[raw[13]&0x0f]
	out[32] = hexLower[raw[14]>>4]
	out[33] = hexLower[raw[14]&0x0f]
	out[34] = hexLower[raw[15]>>4]
	out[35] = hexLower[raw[15]&0x0f]
	return append(dst, out[:]...)
}

func hexVal(b byte) (byte, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	default:
		return 0, false
	}
}

// ParseUUID parses a canonical 36-byte hyphenated UUID, 32-byte compact hex
// UUID, 38-byte braced UUID, or raw 16-byte UUID without allocating.
func ParseUUID(arg Arg) ([16]byte, error) {
	var raw [16]byte
	if (arg.Kind == KindBytes || arg.Kind == KindUUID) && len(arg.Bytes) == 16 {
		copy(raw[:], arg.Bytes)
		return raw, nil
	}
	if arg.Kind != KindUUID && arg.Kind != KindText && arg.Kind != KindBytes {
		return raw, errInvalidText("invalid input syntax for type uuid")
	}
	b := arg.Bytes
	if len(b) == 38 && b[0] == '{' && b[37] == '}' {
		b = b[1:37]
	}
	switch len(b) {
	case 36:
		if b[8] != '-' || b[13] != '-' || b[18] != '-' || b[23] != '-' {
			return raw, errInvalidText("invalid input syntax for type uuid")
		}
		var pos = [16]int{0, 2, 4, 6, 9, 11, 14, 16, 19, 21, 24, 26, 28, 30, 32, 34}
		for i, p := range pos {
			hi, ok1 := hexVal(b[p])
			lo, ok2 := hexVal(b[p+1])
			if !ok1 || !ok2 {
				return raw, errInvalidText("invalid input syntax for type uuid")
			}
			raw[i] = (hi << 4) | lo
		}
		return raw, nil
	case 32:
		for i := 0; i < 16; i++ {
			hi, ok1 := hexVal(b[i*2])
			lo, ok2 := hexVal(b[i*2+1])
			if !ok1 || !ok2 {
				return raw, errInvalidText("invalid input syntax for type uuid")
			}
			raw[i] = (hi << 4) | lo
		}
		return raw, nil
	default:
		return raw, errInvalidText("invalid input syntax for type uuid")
	}
}

func evalUUIDGenerateV1(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	return AppendUUIDv1(dst), KindUUID, false, nil
}

func evalUUIDGenerateV1MC(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	return AppendUUIDv1MC(dst), KindUUID, false, nil
}

func evalUUIDGenerateV3(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 {
		return dst, KindNull, false, errInvalidArg("uuid_generate_v3 expects 2 arguments (namespace, name)")
	}
	ns, err := ParseUUID(args[0])
	if err != nil {
		return dst, KindNull, false, err
	}
	if args[1].Kind != KindText && args[1].Kind != KindBytes {
		return dst, KindNull, false, errInvalidArg("uuid_generate_v3 name argument must be text or bytes")
	}
	return AppendUUIDv3(dst, ns, args[1].Bytes), KindUUID, false, nil
}

func evalUUIDGenerateV4(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	return AppendUUIDv4(dst), KindUUID, false, nil
}

func evalUUIDGenerateV5(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 {
		return dst, KindNull, false, errInvalidArg("uuid_generate_v5 expects 2 arguments (namespace, name)")
	}
	ns, err := ParseUUID(args[0])
	if err != nil {
		return dst, KindNull, false, err
	}
	if args[1].Kind != KindText && args[1].Kind != KindBytes {
		return dst, KindNull, false, errInvalidArg("uuid_generate_v5 name argument must be text or bytes")
	}
	return AppendUUIDv5(dst, ns, args[1].Bytes), KindUUID, false, nil
}

func evalUUIDNil(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	return append(dst, uuidNilString...), KindUUID, false, nil
}

func evalUUIDNamespace(ns [16]byte) ScalarFuncFunc {
	return func(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
		return appendUUIDHex(dst, ns), KindUUID, false, nil
	}
}

func evalBatchUUIDGenerateV4(rows int, _ []BatchColumn, out *BatchOutput) error {
	out.ResetBytes(KindUUID, rows, rows*uuidTextLen)
	if rows == 0 {
		return nil
	}
	rng := acquireChaCha8()
	var raw [16]byte
	for i := 0; i < rows; i++ {
		binary.LittleEndian.PutUint64(raw[0:8], rng.Uint64())
		binary.LittleEndian.PutUint64(raw[8:16], rng.Uint64())
		raw[6] = (raw[6] & 0x0f) | 0x40
		raw[8] = (raw[8] & 0x3f) | 0x80
		out.Bytes = appendUUIDHex(out.Bytes, raw)
		out.Offsets[i+1] = int32(len(out.Bytes))
	}
	releaseChaCha8(rng)
	return nil
}

func registerUUIDOSSP() {
	defaultRegistry.MustRegister(&Extension{
		Name:        "uuid-ossp",
		Version:     "1.1",
		Comment:     "generate universally unique identifiers (UUIDs)",
		Schema:      "public",
		Relocatable: true,
		ScalarFuncs: []ScalarFuncDef{
			{
				Name:       "uuid_generate_v1",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityVolatile,
				Func:       ScalarFuncFunc(evalUUIDGenerateV1),
			},
			{
				Name:       "uuid_generate_v1mc",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityVolatile,
				Func:       ScalarFuncFunc(evalUUIDGenerateV1MC),
			},
			{
				Name:       "uuid_generate_v3",
				MinArgs:    2,
				MaxArgs:    2,
				ReturnKind: KindUUID,
				Strict:     true,
				Volatility: VolatilityImmutable,
				Func:       ScalarFuncFunc(evalUUIDGenerateV3),
			},
			{
				Name:       "uuid_generate_v4",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityVolatile,
				Func:       ScalarFuncFunc(evalUUIDGenerateV4),
			},
			{
				Name:       "uuid_generate_v5",
				MinArgs:    2,
				MaxArgs:    2,
				ReturnKind: KindUUID,
				Strict:     true,
				Volatility: VolatilityImmutable,
				Func:       ScalarFuncFunc(evalUUIDGenerateV5),
			},
			{
				Name:       "uuid_nil",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityImmutable,
				Func:       ScalarFuncFunc(evalUUIDNil),
			},
			{
				Name:       "uuid_ns_dns",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityImmutable,
				Func:       evalUUIDNamespace(UUIDNamespaceDNS),
			},
			{
				Name:       "uuid_ns_url",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityImmutable,
				Func:       evalUUIDNamespace(UUIDNamespaceURL),
			},
			{
				Name:       "uuid_ns_oid",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityImmutable,
				Func:       evalUUIDNamespace(UUIDNamespaceOID),
			},
			{
				Name:       "uuid_ns_x500",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Volatility: VolatilityImmutable,
				Func:       evalUUIDNamespace(UUIDNamespaceX500),
			},
		},
		BatchFuncs: []BatchFuncDef{
			{
				Name:       "uuid_generate_v4",
				MinArgs:    0,
				MaxArgs:    0,
				ReturnKind: KindUUID,
				Func:       BatchFuncFunc(evalBatchUUIDGenerateV4),
			},
		},
	})
}
