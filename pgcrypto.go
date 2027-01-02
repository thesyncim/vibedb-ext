package ext

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"hash"
	"strconv"
	"strings"

	"github.com/thesyncim/vibemem/scratchlease"
)

const (
	pgcryptoMaxRandomBytes = 1024

	bfDefaultCost        = 6
	bfMinCost            = 4
	bfMaxCost            = 31
	sha256DefaultRounds  = 5000
	sha256MinRounds      = 1000
	sha256MaxRounds      = 999999999
	xdesDefaultIterCount = 725
	xdesMaxIterCount     = 16777215

	bcryptB64 = "./ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	cryptB64  = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

type hmacAlg uint8

const (
	algUnknown hmacAlg = iota
	algMD5
	algSHA1
	algSHA224
	algSHA256
	algSHA384
	algSHA512
)

func parseHashAlg(b []byte) hmacAlg {
	switch {
	case equalFoldASCIIBytes(b, "sha256"):
		return algSHA256
	case equalFoldASCIIBytes(b, "sha512"):
		return algSHA512
	case equalFoldASCIIBytes(b, "sha384"):
		return algSHA384
	case equalFoldASCIIBytes(b, "sha224"):
		return algSHA224
	case equalFoldASCIIBytes(b, "sha1"):
		return algSHA1
	case equalFoldASCIIBytes(b, "md5"):
		return algMD5
	default:
		return algUnknown
	}
}

func equalFoldASCIIBytes(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i := 0; i < len(lower); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

// hmacScratch keeps the hash.Hash instance and RFC 2104 pad/digest arrays on a
// single pooled struct so passing slices to the hash.Hash interface never
// causes stack escapes or per-call heap allocations.
type hmacScratch struct {
	h      hash.Hash
	kBlock [128]byte
	ipad   [128]byte
	opad   [128]byte
	inner  [64]byte
	outer  [64]byte
	// Extra scratch for zero-alloc RFC 2898 PBKDF2-HMAC-SHA256.
	saltBuf [128]byte
	u       [32]byte
	t       [32]byte
}

// Retain the hash and clear all key, salt and digest buffers together after each operation.
func (s *hmacScratch) resetForPool() bool {
	s.h.Reset()
	*s = hmacScratch{h: s.h}
	return true
}

// hmacLeasePool wraps vibemem's lock-free scratchlease.Pool (zero raw sync.Pool).
type hmacLeasePool struct {
	pool    scratchlease.Pool[hmacScratch]
	newHash func() hash.Hash
}

func newHMACPool(newHash func() hash.Hash) hmacLeasePool {
	return hmacLeasePool{newHash: newHash}
}

func (p *hmacLeasePool) Get() *hmacScratch {
	if s := p.pool.Get(); s != nil {
		return s
	}
	return &hmacScratch{h: p.newHash()}
}

func (p *hmacLeasePool) Put(s *hmacScratch) {
	if s == nil {
		return
	}
	if !s.resetForPool() {
		return
	}
	p.pool.Put(s)
}

var (
	hmacMD5Pool    = newHMACPool(md5.New)
	hmacSHA1Pool   = newHMACPool(sha1.New)
	hmacSHA224Pool = newHMACPool(sha256.New224)
	hmacSHA256Pool = newHMACPool(sha256.New)
	hmacSHA384Pool = newHMACPool(sha512.New384)
	hmacSHA512Pool = newHMACPool(sha512.New)
)

// AppendDigest appends the raw cryptographic digest of data for alg
// ("md5", "sha1", "sha224", "sha256", "sha384", "sha512") into dst with 0 B/op, 0 allocs/op.
func AppendDigest(dst, data, alg []byte) ([]byte, error) {
	switch parseHashAlg(alg) {
	case algMD5:
		sum := md5.Sum(data)
		return append(dst, sum[:]...), nil
	case algSHA1:
		sum := sha1.Sum(data)
		return append(dst, sum[:]...), nil
	case algSHA224:
		sum := sha256.Sum224(data)
		return append(dst, sum[:]...), nil
	case algSHA256:
		sum := sha256.Sum256(data)
		return append(dst, sum[:]...), nil
	case algSHA384:
		sum := sha512.Sum384(data)
		return append(dst, sum[:]...), nil
	case algSHA512:
		sum := sha512.Sum512(data)
		return append(dst, sum[:]...), nil
	default:
		return dst, errInvalidArg("cannot use digest algorithm: unsupported hash type")
	}
}

// AppendHMAC appends the RFC 2104 HMAC of data under key for alg into dst
// with 0 B/op, 0 allocs/op.
func AppendHMAC(dst, data, key, alg []byte) ([]byte, error) {
	var (
		pool      *hmacLeasePool
		blockSize int
		digestLen int
	)
	switch parseHashAlg(alg) {
	case algMD5:
		pool, blockSize, digestLen = &hmacMD5Pool, md5.BlockSize, md5.Size
	case algSHA1:
		pool, blockSize, digestLen = &hmacSHA1Pool, sha1.BlockSize, sha1.Size
	case algSHA224:
		pool, blockSize, digestLen = &hmacSHA224Pool, sha256.BlockSize, sha256.Size224
	case algSHA256:
		pool, blockSize, digestLen = &hmacSHA256Pool, sha256.BlockSize, sha256.Size
	case algSHA384:
		pool, blockSize, digestLen = &hmacSHA384Pool, sha512.BlockSize, sha512.Size384
	case algSHA512:
		pool, blockSize, digestLen = &hmacSHA512Pool, sha512.BlockSize, sha512.Size
	default:
		return dst, errInvalidArg("cannot use hmac algorithm: unsupported hash type")
	}

	s := pool.Get()
	s.computeHMAC(data, key, blockSize, digestLen)
	dst = append(dst, s.outer[:digestLen]...)
	pool.Put(s)
	return dst, nil
}

func (s *hmacScratch) prepareKey(key []byte, blockSize, digestLen int) {
	clear(s.kBlock[:blockSize])
	if len(key) > blockSize {
		s.h.Reset()
		_, _ = s.h.Write(key)
		s.h.Sum(s.kBlock[:0])
	} else {
		copy(s.kBlock[:], key)
	}
	for i := 0; i < blockSize; i++ {
		s.ipad[i] = s.kBlock[i] ^ 0x36
		s.opad[i] = s.kBlock[i] ^ 0x5c
	}
}

func (s *hmacScratch) computeHMACWithPreparedKey(data []byte, blockSize, digestLen int) {
	s.h.Reset()
	_, _ = s.h.Write(s.ipad[:blockSize])
	_, _ = s.h.Write(data)
	s.h.Sum(s.inner[:0])

	s.h.Reset()
	_, _ = s.h.Write(s.opad[:blockSize])
	_, _ = s.h.Write(s.inner[:digestLen])
	s.h.Sum(s.outer[:0])
}

func (s *hmacScratch) computeHMAC(data, key []byte, blockSize, digestLen int) {
	s.prepareKey(key, blockSize, digestLen)
	s.computeHMACWithPreparedKey(data, blockSize, digestLen)
}

// PBKDF2HMACSHA256 derives a key of len(out) <= 32 bytes using RFC 2898
// PBKDF2-HMAC-SHA256 with 0 B/op, 0 allocs/op.
func PBKDF2HMACSHA256(out, password, salt []byte, iterations int) error {
	if iterations < 1 {
		return errInvalidArg("pbkdf2 iteration count must be >= 1")
	}
	if len(out) == 0 || len(out) > sha256.Size {
		return errInvalidArg("pbkdf2 key length must be between 1 and 32 bytes")
	}
	if len(salt)+4 > len((*hmacScratch)(nil).saltBuf) {
		return errInvalidArg("pbkdf2 salt exceeds maximum supported length")
	}
	s := hmacSHA256Pool.Get()
	s.prepareKey(password, sha256.BlockSize, sha256.Size)

	n := copy(s.saltBuf[:], salt)
	binary.BigEndian.PutUint32(s.saltBuf[n:n+4], 1)

	s.computeHMACWithPreparedKey(s.saltBuf[:n+4], sha256.BlockSize, sha256.Size)
	copy(s.u[:], s.outer[:sha256.Size])
	copy(s.t[:], s.outer[:sha256.Size])

	for iter := 1; iter < iterations; iter++ {
		s.computeHMACWithPreparedKey(s.u[:], sha256.BlockSize, sha256.Size)
		copy(s.u[:], s.outer[:sha256.Size])
		for j := 0; j < sha256.Size; j++ {
			s.t[j] ^= s.u[j]
		}
	}
	copy(out, s.t[:len(out)])

	hmacSHA256Pool.Put(s)
	return nil
}

// encodeCustomBase64 encodes src bytes using the 64-byte alphabet into dst
// without padding, matching bcrypt base64 lengths.
func encodeCustomBase64(dst, src []byte, alphabet string) []byte {
	i := 0
	for ; i+3 <= len(src); i += 3 {
		v := uint32(src[i])<<16 | uint32(src[i+1])<<8 | uint32(src[i+2])
		dst = append(dst,
			alphabet[(v>>18)&0x3f],
			alphabet[(v>>12)&0x3f],
			alphabet[(v>>6)&0x3f],
			alphabet[v&0x3f],
		)
	}
	rem := len(src) - i
	if rem == 1 {
		v := uint32(src[i]) << 4
		dst = append(dst,
			alphabet[(v>>6)&0x3f],
			alphabet[v&0x3f],
		)
	} else if rem == 2 {
		v := uint32(src[i])<<10 | uint32(src[i+1])<<2
		dst = append(dst,
			alphabet[(v>>12)&0x3f],
			alphabet[(v>>6)&0x3f],
			alphabet[v&0x3f],
		)
	}
	return dst
}

func decodeBcryptB64(dst, src []byte) ([]byte, bool) {
	var dec [256]int8
	for i := range dec {
		dec[i] = -1
	}
	for i := 0; i < len(bcryptB64); i++ {
		dec[bcryptB64[i]] = int8(i)
	}
	i := 0
	for i+1 < len(src) {
		c1 := dec[src[i]]
		c2 := dec[src[i+1]]
		if c1 < 0 || c2 < 0 {
			return nil, false
		}
		dst = append(dst, byte((c1<<2)|((c2&0x30)>>4)))
		i += 2
		if i >= len(src) {
			break
		}
		c3 := dec[src[i]]
		if c3 < 0 {
			return nil, false
		}
		dst = append(dst, byte(((c2&0x0f)<<4)|((c3&0x3c)>>2)))
		i++
		if i >= len(src) {
			break
		}
		c4 := dec[src[i]]
		if c4 < 0 {
			return nil, false
		}
		dst = append(dst, byte(((c3&0x03)<<6)|c4))
		i++
	}
	return dst, true
}

func encodeBcryptB64(dst, src []byte) []byte {
	return encodeCustomBase64(dst, src, bcryptB64)
}

func appendCryptB64_24(dst []byte, b2, b1, b0 byte, n int) []byte {
	w := uint32(b2)<<16 | uint32(b1)<<8 | uint32(b0)
	for i := 0; i < n; i++ {
		dst = append(dst, cryptB64[w&0x3f])
		w >>= 6
	}
	return dst
}

// --- Real Blowfish bcrypt ($2a$/$2b$) matching PostgreSQL pgcrypto ----------

var bfPiWords = [18 + 4*256]uint32{

	0x243f6a88, 0x85a308d3, 0x13198a2e, 0x03707344, 0xa4093822, 0x299f31d0, 0x082efa98, 0xec4e6c89,
	0x452821e6, 0x38d01377, 0xbe5466cf, 0x34e90c6c, 0xc0ac29b7, 0xc97c50dd, 0x3f84d5b5, 0xb5470917,
	0x9216d5d9, 0x8979fb1b, 0xd1310ba6, 0x98dfb5ac, 0x2ffd72db, 0xd01adfb7, 0xb8e1afed, 0x6a267e96,
	0xba7c9045, 0xf12c7f99, 0x24a19947, 0xb3916cf7, 0x0801f2e2, 0x858efc16, 0x636920d8, 0x71574e69,
	0xa458fea3, 0xf4933d7e, 0x0d95748f, 0x728eb658, 0x718bcd58, 0x82154aee, 0x7b54a41d, 0xc25a59b5,
	0x9c30d539, 0x2af26013, 0xc5d1b023, 0x286085f0, 0xca417918, 0xb8db38ef, 0x8e79dcb0, 0x603a180e,
	0x6c9e0e8b, 0xb01e8a3e, 0xd71577c1, 0xbd314b27, 0x78af2fda, 0x55605c60, 0xe65525f3, 0xaa55ab94,
	0x57489862, 0x63e81440, 0x55ca396a, 0x2aab10b6, 0xb4cc5c34, 0x1141e8ce, 0xa15486af, 0x7c72e993,
	0xb3ee1411, 0x636fbc2a, 0x2ba9c55d, 0x741831f6, 0xce5c3e16, 0x9b87931e, 0xafd6ba33, 0x6c24cf5c,
	0x7a325381, 0x28958677, 0x3b8f4898, 0x6b4bb9af, 0xc4bfe81b, 0x66282193, 0x61d809cc, 0xfb21a991,
	0x487cac60, 0x5dec8032, 0xef845d5d, 0xe98575b1, 0xdc262302, 0xeb651b88, 0x23893e81, 0xd396acc5,
	0x0f6d6ff3, 0x83f44239, 0x2e0b4482, 0xa4842004, 0x69c8f04a, 0x9e1f9b5e, 0x21c66842, 0xf6e96c9a,
	0x670c9c61, 0xabd388f0, 0x6a51a0d2, 0xd8542f68, 0x960fa728, 0xab5133a3, 0x6eef0b6c, 0x137a3be4,
	0xba3bf050, 0x7efb2a98, 0xa1f1651d, 0x39af0176, 0x66ca593e, 0x82430e88, 0x8cee8619, 0x456f9fb4,
	0x7d84a5c3, 0x3b8b5ebe, 0xe06f75d8, 0x85c12073, 0x401a449f, 0x56c16aa6, 0x4ed3aa62, 0x363f7706,
	0x1bfedf72, 0x429b023d, 0x37d0d724, 0xd00a1248, 0xdb0fead3, 0x49f1c09b, 0x075372c9, 0x80991b7b,
	0x25d479d8, 0xf6e8def7, 0xe3fe501a, 0xb6794c3b, 0x976ce0bd, 0x04c006ba, 0xc1a94fb6, 0x409f60c4,
	0x5e5c9ec2, 0x196a2463, 0x68fb6faf, 0x3e6c53b5, 0x1339b2eb, 0x3b52ec6f, 0x6dfc511f, 0x9b30952c,
	0xcc814544, 0xaf5ebd09, 0xbee3d004, 0xde334afd, 0x660f2807, 0x192e4bb3, 0xc0cba857, 0x45c8740f,
	0xd20b5f39, 0xb9d3fbdb, 0x5579c0bd, 0x1a60320a, 0xd6a100c6, 0x402c7279, 0x679f25fe, 0xfb1fa3cc,
	0x8ea5e9f8, 0xdb3222f8, 0x3c7516df, 0xfd616b15, 0x2f501ec8, 0xad0552ab, 0x323db5fa, 0xfd238760,
	0x53317b48, 0x3e00df82, 0x9e5c57bb, 0xca6f8ca0, 0x1a87562e, 0xdf1769db, 0xd542a8f6, 0x287effc3,
	0xac6732c6, 0x8c4f5573, 0x695b27b0, 0xbbca58c8, 0xe1ffa35d, 0xb8f011a0, 0x10fa3d98, 0xfd2183b8,
	0x4afcb56c, 0x2dd1d35b, 0x9a53e479, 0xb6f84565, 0xd28e49bc, 0x4bfb9790, 0xe1ddf2da, 0xa4cb7e33,
	0x62fb1341, 0xcee4c6e8, 0xef20cada, 0x36774c01, 0xd07e9efe, 0x2bf11fb4, 0x95dbda4d, 0xae909198,
	0xeaad8e71, 0x6b93d5a0, 0xd08ed1d0, 0xafc725e0, 0x8e3c5b2f, 0x8e7594b7, 0x8ff6e2fb, 0xf2122b64,
	0x8888b812, 0x900df01c, 0x4fad5ea0, 0x688fc31c, 0xd1cff191, 0xb3a8c1ad, 0x2f2f2218, 0xbe0e1777,
	0xea752dfe, 0x8b021fa1, 0xe5a0cc0f, 0xb56f74e8, 0x18acf3d6, 0xce89e299, 0xb4a84fe0, 0xfd13e0b7,
	0x7cc43b81, 0xd2ada8d9, 0x165fa266, 0x80957705, 0x93cc7314, 0x211a1477, 0xe6ad2065, 0x77b5fa86,
	0xc75442f5, 0xfb9d35cf, 0xebcdaf0c, 0x7b3e89a0, 0xd6411bd3, 0xae1e7e49, 0x00250e2d, 0x2071b35e,
	0x226800bb, 0x57b8e0af, 0x2464369b, 0xf009b91e, 0x5563911d, 0x59dfa6aa, 0x78c14389, 0xd95a537f,
	0x207d5ba2, 0x02e5b9c5, 0x83260376, 0x6295cfa9, 0x11c81968, 0x4e734a41, 0xb3472dca, 0x7b14a94a,
	0x1b510052, 0x9a532915, 0xd60f573f, 0xbc9bc6e4, 0x2b60a476, 0x81e67400, 0x08ba6fb5, 0x571be91f,
	0xf296ec6b, 0x2a0dd915, 0xb6636521, 0xe7b9f9b6, 0xff34052e, 0xc5855664, 0x53b02d5d, 0xa99f8fa1,
	0x08ba4799, 0x6e85076a, 0x4b7a70e9, 0xb5b32944, 0xdb75092e, 0xc4192623, 0xad6ea6b0, 0x49a7df7d,
	0x9cee60b8, 0x8fedb266, 0xecaa8c71, 0x699a17ff, 0x5664526c, 0xc2b19ee1, 0x193602a5, 0x75094c29,
	0xa0591340, 0xe4183a3e, 0x3f54989a, 0x5b429d65, 0x6b8fe4d6, 0x99f73fd6, 0xa1d29c07, 0xefe830f5,
	0x4d2d38e6, 0xf0255dc1, 0x4cdd2086, 0x8470eb26, 0x6382e9c6, 0x021ecc5e, 0x09686b3f, 0x3ebaefc9,
	0x3c971814, 0x6b6a70a1, 0x687f3584, 0x52a0e286, 0xb79c5305, 0xaa500737, 0x3e07841c, 0x7fdeae5c,
	0x8e7d44ec, 0x5716f2b8, 0xb03ada37, 0xf0500c0d, 0xf01c1f04, 0x0200b3ff, 0xae0cf51a, 0x3cb574b2,
	0x25837a58, 0xdc0921bd, 0xd19113f9, 0x7ca92ff6, 0x94324773, 0x22f54701, 0x3ae5e581, 0x37c2dadc,
	0xc8b57634, 0x9af3dda7, 0xa9446146, 0x0fd0030e, 0xecc8c73e, 0xa4751e41, 0xe238cd99, 0x3bea0e2f,
	0x3280bba1, 0x183eb331, 0x4e548b38, 0x4f6db908, 0x6f420d03, 0xf60a04bf, 0x2cb81290, 0x24977c79,
	0x5679b072, 0xbcaf89af, 0xde9a771f, 0xd9930810, 0xb38bae12, 0xdccf3f2e, 0x5512721f, 0x2e6b7124,
	0x501adde6, 0x9f84cd87, 0x7a584718, 0x7408da17, 0xbc9f9abc, 0xe94b7d8c, 0xec7aec3a, 0xdb851dfa,
	0x63094366, 0xc464c3d2, 0xef1c1847, 0x3215d908, 0xdd433b37, 0x24c2ba16, 0x12a14d43, 0x2a65c451,
	0x50940002, 0x133ae4dd, 0x71dff89e, 0x10314e55, 0x81ac77d6, 0x5f11199b, 0x043556f1, 0xd7a3c76b,
	0x3c11183b, 0x5924a509, 0xf28fe6ed, 0x97f1fbfa, 0x9ebabf2c, 0x1e153c6e, 0x86e34570, 0xeae96fb1,
	0x860e5e0a, 0x5a3e2ab3, 0x771fe71c, 0x4e3d06fa, 0x2965dcb9, 0x99e71d0f, 0x803e89d6, 0x5266c825,
	0x2e4cc978, 0x9c10b36a, 0xc6150eba, 0x94e2ea78, 0xa5fc3c53, 0x1e0a2df4, 0xf2f74ea7, 0x361d2b3d,
	0x1939260f, 0x19c27960, 0x5223a708, 0xf71312b6, 0xebadfe6e, 0xeac31f66, 0xe3bc4595, 0xa67bc883,
	0xb17f37d1, 0x018cff28, 0xc332ddef, 0xbe6c5aa5, 0x65582185, 0x68ab9802, 0xeecea50f, 0xdb2f953b,
	0x2aef7dad, 0x5b6e2f84, 0x1521b628, 0x29076170, 0xecdd4775, 0x619f1510, 0x13cca830, 0xeb61bd96,
	0x0334fe1e, 0xaa0363cf, 0xb5735c90, 0x4c70a239, 0xd59e9e0b, 0xcbaade14, 0xeecc86bc, 0x60622ca7,
	0x9cab5cab, 0xb2f3846e, 0x648b1eaf, 0x19bdf0ca, 0xa02369b9, 0x655abb50, 0x40685a32, 0x3c2ab4b3,
	0x319ee9d5, 0xc021b8f7, 0x9b540b19, 0x875fa099, 0x95f7997e, 0x623d7da8, 0xf837889a, 0x97e32d77,
	0x11ed935f, 0x16681281, 0x0e358829, 0xc7e61fd6, 0x96dedfa1, 0x7858ba99, 0x57f584a5, 0x1b227263,
	0x9b83c3ff, 0x1ac24696, 0xcdb30aeb, 0x532e3054, 0x8fd948e4, 0x6dbc3128, 0x58ebf2ef, 0x34c6ffea,
	0xfe28ed61, 0xee7c3c73, 0x5d4a14d9, 0xe864b7e3, 0x42105d14, 0x203e13e0, 0x45eee2b6, 0xa3aaabea,
	0xdb6c4f15, 0xfacb4fd0, 0xc742f442, 0xef6abbb5, 0x654f3b1d, 0x41cd2105, 0xd81e799e, 0x86854dc7,
	0xe44b476a, 0x3d816250, 0xcf62a1f2, 0x5b8d2646, 0xfc8883a0, 0xc1c7b6a3, 0x7f1524c3, 0x69cb7492,
	0x47848a0b, 0x5692b285, 0x095bbf00, 0xad19489d, 0x1462b174, 0x23820e00, 0x58428d2a, 0x0c55f5ea,
	0x1dadf43e, 0x233f7061, 0x3372f092, 0x8d937e41, 0xd65fecf1, 0x6c223bdb, 0x7cde3759, 0xcbee7460,
	0x4085f2a7, 0xce77326e, 0xa6078084, 0x19f8509e, 0xe8efd855, 0x61d99735, 0xa969a7aa, 0xc50c06c2,
	0x5a04abfc, 0x800bcadc, 0x9e447a2e, 0xc3453484, 0xfdd56705, 0x0e1e9ec9, 0xdb73dbd3, 0x105588cd,
	0x675fda79, 0xe3674340, 0xc5c43465, 0x713e38d8, 0x3d28f89e, 0xf16dff20, 0x153e21e7, 0x8fb03d4a,
	0xe6e39f2b, 0xdb83adf7, 0xe93d5a68, 0x948140f7, 0xf64c261c, 0x94692934, 0x411520f7, 0x7602d4f7,
	0xbcf46b2e, 0xd4a20068, 0xd4082471, 0x3320f46a, 0x43b7d4b7, 0x500061af, 0x1e39f62e, 0x97244546,
	0x14214f74, 0xbf8b8840, 0x4d95fc1d, 0x96b591af, 0x70f4ddd3, 0x66a02f45, 0xbfbc09ec, 0x03bd9785,
	0x7fac6dd0, 0x31cb8504, 0x96eb27b3, 0x55fd3941, 0xda2547e6, 0xabca0a9a, 0x28507825, 0x530429f4,
	0x0a2c86da, 0xe9b66dfb, 0x68dc1462, 0xd7486900, 0x680ec0a4, 0x27a18dee, 0x4f3ffea2, 0xe887ad8c,
	0xb58ce006, 0x7af4d6b6, 0xaace1e7c, 0xd3375fec, 0xce78a399, 0x406b2a42, 0x20fe9e35, 0xd9f385b9,
	0xee39d7ab, 0x3b124e8b, 0x1dc9faf7, 0x4b6d1856, 0x26a36631, 0xeae397b2, 0x3a6efa74, 0xdd5b4332,
	0x6841e7f7, 0xca7820fb, 0xfb0af54e, 0xd8feb397, 0x454056ac, 0xba489527, 0x55533a3a, 0x20838d87,
	0xfe6ba9b7, 0xd096954b, 0x55a867bc, 0xa1159a58, 0xcca92963, 0x99e1db33, 0xa62a4a56, 0x3f3125f9,
	0x5ef47e1c, 0x9029317c, 0xfdf8e802, 0x04272f70, 0x80bb155c, 0x05282ce3, 0x95c11548, 0xe4c66d22,
	0x48c1133f, 0xc70f86dc, 0x07f9c9ee, 0x41041f0f, 0x404779a4, 0x5d886e17, 0x325f51eb, 0xd59bc0d1,
	0xf2bcc18f, 0x41113564, 0x257b7834, 0x602a9c60, 0xdff8e8a3, 0x1f636c1b, 0x0e12b4c2, 0x02e1329e,
	0xaf664fd1, 0xcad18115, 0x6b2395e0, 0x333e92e1, 0x3b240b62, 0xeebeb922, 0x85b2a20e, 0xe6ba0d99,
	0xde720c8c, 0x2da2f728, 0xd0127845, 0x95b794fd, 0x647d0862, 0xe7ccf5f0, 0x5449a36f, 0x877d48fa,
	0xc39dfd27, 0xf33e8d1e, 0x0a476341, 0x992eff74, 0x3a6f6eab, 0xf4f8fd37, 0xa812dc60, 0xa1ebddf8,
	0x991be14c, 0xdb6e6b0d, 0xc67b5510, 0x6d672c37, 0x2765d43b, 0xdcd0e804, 0xf1290dc7, 0xcc00ffa3,
	0xb5390f92, 0x690fed0b, 0x667b9ffb, 0xcedb7d9c, 0xa091cf0b, 0xd9155ea3, 0xbb132f88, 0x515bad24,
	0x7b9479bf, 0x763bd6eb, 0x37392eb3, 0xcc115979, 0x8026e297, 0xf42e312d, 0x6842ada7, 0xc66a2b3b,
	0x12754ccc, 0x782ef11c, 0x6a124237, 0xb79251e7, 0x06a1bbe6, 0x4bfb6350, 0x1a6b1018, 0x11caedfa,
	0x3d25bdd8, 0xe2e1c3c9, 0x44421659, 0x0a121386, 0xd90cec6e, 0xd5abea2a, 0x64af674e, 0xda86a85f,
	0xbebfe988, 0x64e4c3fe, 0x9dbc8057, 0xf0f7c086, 0x60787bf8, 0x6003604d, 0xd1fd8346, 0xf6381fb0,
	0x7745ae04, 0xd736fccc, 0x83426b33, 0xf01eab71, 0xb0804187, 0x3c005e5f, 0x77a057be, 0xbde8ae24,
	0x55464299, 0xbf582e61, 0x4e58f48f, 0xf2ddfda2, 0xf474ef38, 0x8789bdc2, 0x5366f9c3, 0xc8b38e74,
	0xb475f255, 0x46fcd9b9, 0x7aeb2661, 0x8b1ddf84, 0x846a0e79, 0x915f95e2, 0x466e598e, 0x20b45770,
	0x8cd55591, 0xc902de4c, 0xb90bace1, 0xbb8205d0, 0x11a86248, 0x7574a99e, 0xb77f19b6, 0xe0a9dc09,
	0x662d09a1, 0xc4324633, 0xe85a1f02, 0x09f0be8c, 0x4a99a025, 0x1d6efe10, 0x1ab93d1d, 0x0ba5a4df,
	0xa186f20f, 0x2868f169, 0xdcb7da83, 0x573906fe, 0xa1e2ce9b, 0x4fcd7f52, 0x50115e01, 0xa70683fa,
	0xa002b5c4, 0x0de6d027, 0x9af88c27, 0x773f8641, 0xc3604c06, 0x61a806b5, 0xf0177a28, 0xc0f586e0,
	0x006058aa, 0x30dc7d62, 0x11e69ed7, 0x2338ea63, 0x53c2dd94, 0xc2c21634, 0xbbcbee56, 0x90bcb6de,
	0xebfc7da1, 0xce591d76, 0x6f05e409, 0x4b7c0188, 0x39720a3d, 0x7c927c24, 0x86e3725f, 0x724d9db9,
	0x1ac15bb4, 0xd39eb8fc, 0xed545578, 0x08fca5b5, 0xd83d7cd3, 0x4dad0fc4, 0x1e50ef5e, 0xb161e6f8,
	0xa28514d9, 0x6c51133c, 0x6fd5c7e7, 0x56e14ec4, 0x362abfce, 0xddc6c837, 0xd79a3234, 0x92638212,
	0x670efa8e, 0x406000e0, 0x3a39ce37, 0xd3faf5cf, 0xabc27737, 0x5ac52d1b, 0x5cb0679e, 0x4fa33742,
	0xd3822740, 0x99bc9bbe, 0xd5118e9d, 0xbf0f7315, 0xd62d1c7e, 0xc700c47b, 0xb78c1b6b, 0x21a19045,
	0xb26eb1be, 0x6a366eb4, 0x5748ab2f, 0xbc946e79, 0xc6a376d2, 0x6549c2c8, 0x530ff8ee, 0x468dde7d,
	0xd5730a1d, 0x4cd04dc6, 0x2939bbdb, 0xa9ba4650, 0xac9526e8, 0xbe5ee304, 0xa1fad5f0, 0x6a2d519a,
	0x63ef8ce2, 0x9a86ee22, 0xc089c2b8, 0x43242ef6, 0xa51e03aa, 0x9cf2d0a4, 0x83c061ba, 0x9be96a4d,
	0x8fe51550, 0xba645bd6, 0x2826a2f9, 0xa73a3ae1, 0x4ba99586, 0xef5562e9, 0xc72fefd3, 0xf752f7da,
	0x3f046f69, 0x77fa0a59, 0x80e4a915, 0x87b08601, 0x9b09e6ad, 0x3b3ee593, 0xe990fd5a, 0x9e34d797,
	0x2cf0b7d9, 0x022b8b51, 0x96d5ac3a, 0x017da67d, 0xd1cf3ed6, 0x7c7d2d28, 0x1f9f25cf, 0xadf2b89b,
	0x5ad6b472, 0x5a88f54c, 0xe029ac71, 0xe019a5e6, 0x47b0acfd, 0xed93fa9b, 0xe8d3c48d, 0x283b57cc,
	0xf8d56629, 0x79132e28, 0x785f0191, 0xed756055, 0xf7960e44, 0xe3d35e8c, 0x15056dd4, 0x88f46dba,
	0x03a16125, 0x0564f0bd, 0xc3eb9e15, 0x3c9057a2, 0x97271aec, 0xa93a072a, 0x1b3f6d9b, 0x1e6321f5,
	0xf59c66fb, 0x26dcf319, 0x7533d928, 0xb155fdf5, 0x03563482, 0x8aba3cbb, 0x28517711, 0xc20ad9f8,
	0xabcc5167, 0xccad925f, 0x4de81751, 0x3830dc8e, 0x379d5862, 0x9320f991, 0xea7a90c2, 0xfb3e7bce,
	0x5121ce64, 0x774fbe32, 0xa8b6e37e, 0xc3293d46, 0x48de5369, 0x6413e680, 0xa2ae0810, 0xdd6db224,
	0x69852dfd, 0x09072166, 0xb39a460a, 0x6445c0dd, 0x586cdecf, 0x1c20c8ae, 0x5bbef7dd, 0x1b588d40,
	0xccd2017f, 0x6bb4e3bb, 0xdda26a7e, 0x3a59ff45, 0x3e350a44, 0xbcb4cdd5, 0x72eacea8, 0xfa6484bb,
	0x8d6612ae, 0xbf3c6f47, 0xd29be463, 0x542f5d9e, 0xaec2771b, 0xf64e6370, 0x740e0d8d, 0xe75b1357,
	0xf8721671, 0xaf537d5d, 0x4040cb08, 0x4eb4e2cc, 0x34d2466a, 0x0115af84, 0xe1b00428, 0x95983a1d,
	0x06b89fb4, 0xce6ea048, 0x6f3f3b82, 0x3520ab82, 0x011a1d4b, 0x277227f8, 0x611560b1, 0xe7933fdc,
	0xbb3a792b, 0x344525bd, 0xa08839e1, 0x51ce794b, 0x2f32c9b7, 0xa01fbac9, 0xe01cc87e, 0xbcc7d1f6,
	0xcf0111c3, 0xa1e8aac7, 0x1a908749, 0xd44fbd9a, 0xd0dadecb, 0xd50ada38, 0x0339c32a, 0xc6913667,
	0x8df9317c, 0xe0b12b4f, 0xf79e59b7, 0x43f5bb3a, 0xf2d519ff, 0x27d9459c, 0xbf97222c, 0x15e6fc2a,
	0x0f91fc71, 0x9b941525, 0xfae59361, 0xceb69ceb, 0xc2a86459, 0x12baa8d1, 0xb6c1075e, 0xe3056a0c,
	0x10d25065, 0xcb03a442, 0xe0ec6e0e, 0x1698db3b, 0x4c98a0be, 0x3278e964, 0x9f1f9532, 0xe0d392df,
	0xd3a0342b, 0x8971f21e, 0x1b0a7441, 0x4ba3348c, 0xc5be7120, 0xc37632d8, 0xdf359f8d, 0x9b992f2e,
	0xe60b6f47, 0x0fe3f11d, 0xe54cda54, 0x1edad891, 0xce6279cf, 0xcd3e7e6f, 0x1618b166, 0xfd2c1d05,
	0x848fd2c5, 0xf6fb2299, 0xf523f357, 0xa6327623, 0x93a83531, 0x56cccd02, 0xacf08162, 0x5a75ebb5,
	0x6e163697, 0x88d273cc, 0xde966292, 0x81b949d0, 0x4c50901b, 0x71c65614, 0xe6c6c7bd, 0x327a140a,
	0x45e1d006, 0xc3f27b9a, 0xc9aa53fd, 0x62a80f00, 0xbb25bfe2, 0x35bdd2f6, 0x71126905, 0xb2040222,
	0xb6cbcf7c, 0xcd769c2b, 0x53113ec0, 0x1640e3d3, 0x38abbd60, 0x2547adf0, 0xba38209c, 0xf746ce76,
	0x77afa1c5, 0x20756060, 0x85cbfe4e, 0x8ae88dd8, 0x7aaaf9b0, 0x4cf9aa7e, 0x1948c25c, 0x02fb8a8c,
	0x01c36ae4, 0xd6ebe1f9, 0x90d4f869, 0xa65cdea0, 0x3f09252d, 0xc208e69f, 0xb74e6132, 0xce77e25b,
	0x578fdfe3, 0x3ac372e6,
}

type bfState struct {
	p [18]uint32
	s [4][256]uint32
}

func (c *bfState) init() {
	copy(c.p[:], bfPiWords[:18])
	for i := 0; i < 4; i++ {
		copy(c.s[i][:], bfPiWords[18+i*256:18+(i+1)*256])
	}
}

func (c *bfState) encipher(l, r uint32) (uint32, uint32) {
	p := &c.p
	s0, s1, s2, s3 := &c.s[0], &c.s[1], &c.s[2], &c.s[3]
	for i := 0; i < 16; i += 2 {
		l ^= p[i]
		r ^= ((s0[l>>24] + s1[(l>>16)&0xff]) ^ s2[(l>>8)&0xff]) + s3[l&0xff]
		r ^= p[i+1]
		l ^= ((s0[r>>24] + s1[(r>>16)&0xff]) ^ s2[(r>>8)&0xff]) + s3[r&0xff]
	}
	return r ^ p[17], l ^ p[16]
}

func bfStream2Word(data []byte, off *int) uint32 {
	n := len(data)
	o := *off
	var w uint32
	for i := 0; i < 4; i++ {
		w = (w << 8) | uint32(data[o])
		o++
		if o >= n {
			o = 0
		}
	}
	*off = o
	return w
}

func (c *bfState) expand0State(key []byte) {
	keyOff := 0
	for i := 0; i < 18; i++ {
		c.p[i] ^= bfStream2Word(key, &keyOff)
	}
	var l, r uint32
	for i := 0; i < 18; i += 2 {
		l, r = c.encipher(l, r)
		c.p[i], c.p[i+1] = l, r
	}
	for i := 0; i < 4; i++ {
		for j := 0; j < 256; j += 2 {
			l, r = c.encipher(l, r)
			c.s[i][j], c.s[i][j+1] = l, r
		}
	}
}

func (c *bfState) expandState(data, key []byte) {
	keyOff, dataOff := 0, 0
	for i := 0; i < 18; i++ {
		c.p[i] ^= bfStream2Word(key, &keyOff)
	}
	var l, r uint32
	for i := 0; i < 18; i += 2 {
		l ^= bfStream2Word(data, &dataOff)
		r ^= bfStream2Word(data, &dataOff)
		l, r = c.encipher(l, r)
		c.p[i], c.p[i+1] = l, r
	}
	for i := 0; i < 4; i++ {
		for j := 0; j < 256; j += 2 {
			l ^= bfStream2Word(data, &dataOff)
			r ^= bfStream2Word(data, &dataOff)
			l, r = c.encipher(l, r)
			c.s[i][j], c.s[i][j+1] = l, r
		}
	}
}

func appendBcrypt(dst, password, salt []byte) ([]byte, error) {
	if len(salt) < 29 || salt[0] != '$' || salt[1] != '2' || (salt[2] != 'a' && salt[2] != 'b') || salt[3] != '$' || salt[6] != '$' {
		return dst, errInvalidArg("invalid bcrypt salt format")
	}
	d1, d2 := salt[4], salt[5]
	if d1 < '0' || d1 > '9' || d2 < '0' || d2 > '9' {
		return dst, errInvalidArg("invalid bcrypt salt cost")
	}
	cost := int(d1-'0')*10 + int(d2-'0')
	if cost < bfMinCost || cost > bfMaxCost {
		return dst, errInvalidArg("invalid bcrypt salt cost")
	}
	var rawSaltBuf [24]byte
	rawSalt, ok := decodeBcryptB64(rawSaltBuf[:0], salt[7:29])
	if !ok || len(rawSalt) < 16 {
		return dst, errInvalidArg("invalid bcrypt salt encoding")
	}
	rawSalt = rawSalt[:16]

	// $2a$/$2b$ includes the trailing NUL byte and caps at 72 bytes.
	var keyBuf [73]byte
	kLen := len(password)
	if kLen > 72 {
		kLen = 72
	}
	copy(keyBuf[:kLen], password[:kLen])
	keyBuf[kLen] = 0
	key := keyBuf[:kLen+1]

	var st bfState
	st.init()
	st.expandState(rawSalt, key)
	rounds := 1 << uint(cost)
	for i := 0; i < rounds; i++ {
		st.expand0State(key)
		st.expand0State(rawSalt)
	}
	// "OrpheanBeholderScryDoubt" as 6 big-endian uint32 words.
	cdata := [6]uint32{0x4f727068, 0x65616e42, 0x65686f6c, 0x64657253, 0x63727944, 0x6f756274}
	for i := 0; i < 64; i++ {
		for j := 0; j < 6; j += 2 {
			cdata[j], cdata[j+1] = st.encipher(cdata[j], cdata[j+1])
		}
	}
	var cbytes [24]byte
	for i := 0; i < 6; i++ {
		binary.BigEndian.PutUint32(cbytes[i*4:i*4+4], cdata[i])
	}
	dst = append(dst, salt[:29]...)
	return encodeBcryptB64(dst, cbytes[:23]), nil
}

// --- Real MD5 crypt(3) ($1$) matching PostgreSQL pgcrypto -----------------

func appendMD5Crypt(dst, password, salt []byte) ([]byte, error) {
	rest := salt[3:]
	if end := indexByte(rest, '$'); end >= 0 {
		rest = rest[:end]
	}
	if len(rest) > 8 {
		rest = rest[:8]
	}
	magic := []byte("$1$")

	s0 := hmacMD5Pool.Get()
	s1 := hmacMD5Pool.Get()
	defer func() {
		hmacMD5Pool.Put(s0)
		hmacMD5Pool.Put(s1)
	}()
	ctx := s0.h
	ctx1 := s1.h
	ctx.Reset()
	_, _ = ctx.Write(password)
	_, _ = ctx.Write(magic)
	_, _ = ctx.Write(rest)

	ctx1.Reset()
	_, _ = ctx1.Write(password)
	_, _ = ctx1.Write(rest)
	_, _ = ctx1.Write(password)
	ctx1.Sum(s1.inner[:0])
	final := s1.inner[:16]

	for pl := len(password); pl > 0; pl -= 16 {
		n := pl
		if n > 16 {
			n = 16
		}
		_, _ = ctx.Write(final[:n])
	}
	s0.kBlock[0] = 0
	for i := len(password); i != 0; i >>= 1 {
		if i&1 != 0 {
			_, _ = ctx.Write(s0.kBlock[:1])
		} else if len(password) > 0 {
			_, _ = ctx.Write(password[:1])
		}
	}
	ctx.Sum(s0.outer[:0])
	copy(final, s0.outer[:16])

	for i := 0; i < 1000; i++ {
		ctx1.Reset()
		if i&1 != 0 {
			_, _ = ctx1.Write(password)
		} else {
			_, _ = ctx1.Write(final)
		}
		if i%3 != 0 {
			_, _ = ctx1.Write(rest)
		}
		if i%7 != 0 {
			_, _ = ctx1.Write(password)
		}
		if i&1 != 0 {
			_, _ = ctx1.Write(final)
		} else {
			_, _ = ctx1.Write(password)
		}
		ctx1.Sum(s1.outer[:0])
		copy(final, s1.outer[:16])
	}

	dst = append(dst, magic...)
	dst = append(dst, rest...)
	dst = append(dst, '$')
	dst = appendCryptB64_24(dst, final[0], final[6], final[12], 4)
	dst = appendCryptB64_24(dst, final[1], final[7], final[13], 4)
	dst = appendCryptB64_24(dst, final[2], final[8], final[14], 4)
	dst = appendCryptB64_24(dst, final[3], final[9], final[15], 4)
	dst = appendCryptB64_24(dst, final[4], final[10], final[5], 4)
	dst = appendCryptB64_24(dst, 0, 0, final[11], 2)
	return dst, nil
}

// --- Real SHA-256 ($5$) & SHA-512 ($6$) crypt(3) (Ulrich Drepper spec) ------

func appendSHACrypt(dst, password, salt []byte, is512 bool) ([]byte, error) {
	prefix := "$5$"
	digestLen := sha256.Size
	pool := &hmacSHA256Pool
	if is512 {
		prefix = "$6$"
		digestLen = sha512.Size
		pool = &hmacSHA512Pool
	}
	rest := salt[3:]
	rounds := sha256DefaultRounds
	hasRounds := false
	if len(rest) > 7 && hasPrefixBytes(rest, "rounds=") {
		dollar := indexByte(rest, '$')
		if dollar <= 7 {
			return dst, errInvalidArg("invalid sha crypt salt")
		}
		parsed, ok := parseUintASCII(rest[7:dollar])
		if !ok {
			return dst, errInvalidArg("invalid sha crypt rounds")
		}
		if parsed < sha256MinRounds {
			parsed = sha256MinRounds
		}
		if parsed > sha256MaxRounds {
			parsed = sha256MaxRounds
		}
		rounds = int(parsed)
		hasRounds = true
		rest = rest[dollar+1:]
	}
	if end := indexByte(rest, '$'); end >= 0 {
		rest = rest[:end]
	}
	if len(rest) > 16 {
		rest = rest[:16]
	}

	s0 := pool.Get()
	s1 := pool.Get()
	defer func() {
		pool.Put(s0)
		pool.Put(s1)
	}()
	ctx := s0.h
	altCtx := s1.h
	altResult := s0.inner[:digestLen]
	tempResult := s1.inner[:digestLen]

	ctx.Reset()
	_, _ = ctx.Write(password)
	_, _ = ctx.Write(rest)

	altCtx.Reset()
	_, _ = altCtx.Write(password)
	_, _ = altCtx.Write(rest)
	_, _ = altCtx.Write(password)
	altCtx.Sum(altResult[:0])

	for cnt := len(password); cnt > 0; cnt -= digestLen {
		n := cnt
		if n > digestLen {
			n = digestLen
		}
		_, _ = ctx.Write(altResult[:n])
	}
	for cnt := len(password); cnt > 0; cnt >>= 1 {
		if cnt&1 != 0 {
			_, _ = ctx.Write(altResult[:digestLen])
		} else {
			_, _ = ctx.Write(password)
		}
	}
	ctx.Sum(s0.outer[:0])
	copy(altResult, s0.outer[:digestLen])

	altCtx.Reset()
	for range len(password) {
		_, _ = altCtx.Write(password)
	}
	altCtx.Sum(tempResult[:0])

	var pBytes []byte
	if len(password) <= len(s0.saltBuf) {
		pBytes = s0.saltBuf[:0]
	} else {
		pBytes = make([]byte, 0, len(password))
	}
	for cnt := len(password); cnt > 0; cnt -= digestLen {
		n := cnt
		if n > digestLen {
			n = digestLen
		}
		pBytes = append(pBytes, tempResult[:n]...)
	}

	altCtx.Reset()
	for i := 0; i < 16+int(altResult[0]); i++ {
		_, _ = altCtx.Write(rest)
	}
	altCtx.Sum(tempResult[:0])

	sBytes := s1.saltBuf[:0]
	for cnt := len(rest); cnt > 0; cnt -= digestLen {
		n := cnt
		if n > digestLen {
			n = digestLen
		}
		sBytes = append(sBytes, tempResult[:n]...)
	}

	for i := 0; i < rounds; i++ {
		ctx.Reset()
		if i&1 != 0 {
			_, _ = ctx.Write(pBytes)
		} else {
			_, _ = ctx.Write(altResult)
		}
		if i%3 != 0 {
			_, _ = ctx.Write(sBytes)
		}
		if i%7 != 0 {
			_, _ = ctx.Write(pBytes)
		}
		if i&1 != 0 {
			_, _ = ctx.Write(altResult)
		} else {
			_, _ = ctx.Write(pBytes)
		}
		ctx.Sum(s0.outer[:0])
		copy(altResult, s0.outer[:digestLen])
	}

	dst = append(dst, prefix...)
	if hasRounds {
		dst = append(dst, "rounds="...)
		dst = strconv.AppendInt(dst, int64(rounds), 10)
		dst = append(dst, '$')
	}
	dst = append(dst, rest...)
	dst = append(dst, '$')
	if !is512 {
		dst = appendCryptB64_24(dst, altResult[0], altResult[10], altResult[20], 4)
		dst = appendCryptB64_24(dst, altResult[21], altResult[1], altResult[11], 4)
		dst = appendCryptB64_24(dst, altResult[12], altResult[22], altResult[2], 4)
		dst = appendCryptB64_24(dst, altResult[3], altResult[13], altResult[23], 4)
		dst = appendCryptB64_24(dst, altResult[24], altResult[4], altResult[14], 4)
		dst = appendCryptB64_24(dst, altResult[15], altResult[25], altResult[5], 4)
		dst = appendCryptB64_24(dst, altResult[6], altResult[16], altResult[26], 4)
		dst = appendCryptB64_24(dst, altResult[27], altResult[7], altResult[17], 4)
		dst = appendCryptB64_24(dst, altResult[18], altResult[28], altResult[8], 4)
		dst = appendCryptB64_24(dst, altResult[9], altResult[19], altResult[29], 4)
		dst = appendCryptB64_24(dst, 0, altResult[31], altResult[30], 3)
	} else {
		dst = appendCryptB64_24(dst, altResult[0], altResult[21], altResult[42], 4)
		dst = appendCryptB64_24(dst, altResult[22], altResult[43], altResult[1], 4)
		dst = appendCryptB64_24(dst, altResult[44], altResult[2], altResult[23], 4)
		dst = appendCryptB64_24(dst, altResult[3], altResult[24], altResult[45], 4)
		dst = appendCryptB64_24(dst, altResult[25], altResult[46], altResult[4], 4)
		dst = appendCryptB64_24(dst, altResult[47], altResult[5], altResult[26], 4)
		dst = appendCryptB64_24(dst, altResult[6], altResult[27], altResult[48], 4)
		dst = appendCryptB64_24(dst, altResult[28], altResult[49], altResult[7], 4)
		dst = appendCryptB64_24(dst, altResult[50], altResult[8], altResult[29], 4)
		dst = appendCryptB64_24(dst, altResult[9], altResult[30], altResult[51], 4)
		dst = appendCryptB64_24(dst, altResult[31], altResult[52], altResult[10], 4)
		dst = appendCryptB64_24(dst, altResult[53], altResult[11], altResult[32], 4)
		dst = appendCryptB64_24(dst, altResult[12], altResult[33], altResult[54], 4)
		dst = appendCryptB64_24(dst, altResult[34], altResult[55], altResult[13], 4)
		dst = appendCryptB64_24(dst, altResult[56], altResult[14], altResult[35], 4)
		dst = appendCryptB64_24(dst, altResult[15], altResult[36], altResult[57], 4)
		dst = appendCryptB64_24(dst, altResult[37], altResult[58], altResult[16], 4)
		dst = appendCryptB64_24(dst, altResult[59], altResult[17], altResult[38], 4)
		dst = appendCryptB64_24(dst, altResult[18], altResult[39], altResult[60], 4)
		dst = appendCryptB64_24(dst, altResult[40], altResult[61], altResult[19], 4)
		dst = appendCryptB64_24(dst, altResult[62], altResult[20], altResult[41], 4)
		dst = appendCryptB64_24(dst, 0, 0, altResult[63], 2)
	}
	return dst, nil
}

// --- Real Unix DES & Extended DES (xdes) crypt(3) ---------------------------

func cryptB64Val(b byte) int {
	switch {
	case b >= '.' && b <= '9':
		return int(b - '.')
	case b >= 'A' && b <= 'Z':
		return int(b - 'A' + 12)
	case b >= 'a' && b <= 'z':
		return int(b - 'a' + 38)
	default:
		return 0
	}
}

var (
	desPC1 = [56]uint8{
		57, 49, 41, 33, 25, 17, 9, 1, 58, 50, 42, 34, 26, 18,
		10, 2, 59, 51, 43, 35, 27, 19, 11, 3, 60, 52, 44, 36,
		63, 55, 47, 39, 31, 23, 15, 7, 62, 54, 46, 38, 30, 22,
		14, 6, 61, 53, 45, 37, 29, 21, 13, 5, 28, 20, 12, 4,
	}
	desPC2 = [48]uint8{
		14, 17, 11, 24, 1, 5, 3, 28, 15, 6, 21, 10,
		23, 19, 12, 4, 26, 8, 16, 7, 27, 20, 13, 2,
		41, 52, 31, 37, 47, 55, 30, 40, 51, 45, 33, 48,
		44, 49, 39, 56, 34, 53, 46, 42, 50, 36, 29, 32,
	}
	desShifts = [16]uint8{1, 1, 2, 2, 2, 2, 2, 2, 1, 2, 2, 2, 2, 2, 2, 1}
	desE      = [48]uint8{
		32, 1, 2, 3, 4, 5, 4, 5, 6, 7, 8, 9,
		8, 9, 10, 11, 12, 13, 12, 13, 14, 15, 16, 17,
		16, 17, 18, 19, 20, 21, 20, 21, 22, 23, 24, 25,
		24, 25, 26, 27, 28, 29, 28, 29, 30, 31, 32, 1,
	}
	desP = [32]uint8{
		16, 7, 20, 21, 29, 12, 28, 17, 1, 15, 23, 26, 5, 18, 31, 10,
		2, 8, 24, 14, 32, 27, 3, 9, 19, 13, 30, 6, 22, 11, 4, 25,
	}
	desFP = [64]uint8{
		40, 8, 48, 16, 56, 24, 64, 32, 39, 7, 47, 15, 55, 23, 63, 31,
		38, 6, 46, 14, 54, 22, 62, 30, 37, 5, 45, 13, 53, 21, 61, 29,
		36, 4, 44, 12, 52, 20, 60, 28, 35, 3, 43, 11, 51, 19, 59, 27,
		34, 2, 42, 10, 50, 18, 58, 26, 33, 1, 41, 9, 49, 17, 57, 25,
	}
	desSBoxes = [8][64]uint8{
		{14, 4, 13, 1, 2, 15, 11, 8, 3, 10, 6, 12, 5, 9, 0, 7, 0, 15, 7, 4, 14, 2, 13, 1, 10, 6, 12, 11, 9, 5, 3, 8, 4, 1, 14, 8, 13, 6, 2, 11, 15, 12, 9, 7, 3, 10, 5, 0, 15, 12, 8, 2, 4, 9, 1, 7, 5, 11, 3, 14, 10, 0, 6, 13},
		{15, 1, 8, 14, 6, 11, 3, 4, 9, 7, 2, 13, 12, 0, 5, 10, 3, 13, 4, 7, 15, 2, 8, 14, 12, 0, 1, 10, 6, 9, 11, 5, 0, 14, 7, 11, 10, 4, 13, 1, 5, 8, 12, 6, 9, 3, 2, 15, 13, 8, 10, 1, 3, 15, 4, 2, 11, 6, 7, 12, 0, 5, 14, 9},
		{10, 0, 9, 14, 6, 3, 15, 5, 1, 13, 12, 7, 11, 4, 2, 8, 13, 7, 0, 9, 3, 4, 6, 10, 2, 8, 5, 14, 12, 11, 15, 1, 13, 6, 4, 9, 8, 15, 3, 0, 11, 1, 2, 12, 5, 10, 14, 7, 1, 10, 13, 0, 6, 9, 8, 7, 4, 15, 14, 3, 11, 5, 2, 12},
		{7, 13, 14, 3, 0, 6, 9, 10, 1, 2, 8, 5, 11, 12, 4, 15, 13, 8, 11, 5, 6, 15, 0, 3, 4, 7, 2, 12, 1, 10, 14, 9, 10, 6, 9, 0, 12, 11, 7, 13, 15, 1, 3, 14, 5, 2, 8, 4, 3, 15, 0, 6, 10, 1, 13, 8, 9, 4, 5, 11, 12, 7, 2, 14},
		{2, 12, 4, 1, 7, 10, 11, 6, 8, 5, 3, 15, 13, 0, 14, 9, 14, 11, 2, 12, 4, 7, 13, 1, 5, 0, 15, 10, 3, 9, 8, 6, 4, 2, 1, 11, 10, 13, 7, 8, 15, 9, 12, 5, 6, 3, 0, 14, 11, 8, 12, 7, 1, 14, 2, 13, 6, 15, 0, 9, 10, 4, 5, 3},
		{12, 1, 10, 15, 9, 2, 6, 8, 0, 13, 3, 4, 14, 7, 5, 11, 10, 15, 4, 2, 7, 12, 9, 5, 6, 1, 13, 14, 0, 11, 3, 8, 9, 14, 15, 5, 2, 8, 12, 3, 7, 0, 4, 10, 1, 13, 11, 6, 4, 3, 2, 12, 9, 5, 15, 10, 11, 14, 1, 7, 6, 0, 8, 13},
		{4, 11, 2, 14, 15, 0, 8, 13, 3, 12, 9, 7, 5, 10, 6, 1, 13, 0, 11, 7, 4, 9, 1, 10, 14, 3, 5, 12, 2, 15, 8, 6, 1, 4, 11, 13, 12, 3, 7, 14, 10, 15, 6, 8, 0, 5, 9, 2, 6, 11, 13, 8, 1, 4, 10, 7, 9, 5, 0, 15, 14, 2, 3, 12},
		{13, 2, 8, 4, 6, 15, 11, 1, 10, 9, 3, 14, 5, 0, 12, 7, 1, 15, 13, 8, 10, 3, 7, 4, 12, 5, 6, 11, 0, 14, 9, 2, 7, 11, 4, 1, 9, 12, 14, 2, 0, 6, 10, 13, 15, 3, 5, 8, 2, 1, 14, 7, 4, 10, 8, 13, 15, 12, 9, 0, 3, 5, 6, 11},
	}
)

func desKeySchedule(key uint64) [16]uint64 {
	var c, d uint32
	for i := 0; i < 28; i++ {
		c = (c << 1) | uint32((key>>(64-desPC1[i]))&1)
		d = (d << 1) | uint32((key>>(64-desPC1[i+28]))&1)
	}
	var ks [16]uint64
	for r := 0; r < 16; r++ {
		sh := desShifts[r]
		c = ((c << sh) | (c >> (28 - sh))) & 0x0fffffff
		d = ((d << sh) | (d >> (28 - sh))) & 0x0fffffff
		cd := (uint64(c) << 28) | uint64(d)
		var sub uint64
		for i := 0; i < 48; i++ {
			sub = (sub << 1) | ((cd >> (56 - desPC2[i])) & 1)
		}
		ks[r] = sub
	}
	return ks
}

func desCryptRaw(ks [16]uint64, salt uint32, iters int) uint64 {
	var l, r uint32
	var eSalted [48]uint8
	for i := 0; i < 24; i++ {
		if (salt>>uint(i))&1 != 0 {
			eSalted[i] = desE[i+24]
			eSalted[i+24] = desE[i]
		} else {
			eSalted[i] = desE[i]
			eSalted[i+24] = desE[i+24]
		}
	}
	for iter := 0; iter < iters; iter++ {
		for round := 0; round < 16; round++ {
			var er uint64
			for i := 0; i < 48; i++ {
				er = (er << 1) | uint64((r>>(32-eSalted[i]))&1)
			}
			er ^= ks[round]
			var sOut uint32
			for s := 0; s < 8; s++ {
				chunk := (er >> uint(42-s*6)) & 0x3f
				idx := ((chunk & 0x20) | ((chunk & 1) << 4) | ((chunk >> 1) & 0x0f))
				sOut = (sOut << 4) | uint32(desSBoxes[s][idx])
			}
			var f uint32
			for i := 0; i < 32; i++ {
				f = (f << 1) | ((sOut >> (32 - desP[i])) & 1)
			}
			l, r = r, l^f
		}
		l, r = r, l
	}
	rl := (uint64(l) << 32) | uint64(r)
	var out uint64
	for i := 0; i < 64; i++ {
		out = (out << 1) | ((rl >> (64 - desFP[i])) & 1)
	}
	return out
}

func appendDESCryptBlock(dst []byte, out uint64) []byte {
	for i := 0; i < 11; i++ {
		shift := 58 - i*6
		var v uint64
		if shift >= 0 {
			v = (out >> uint(shift)) & 0x3f
		} else {
			v = (out << uint(-shift)) & 0x3f
		}
		dst = append(dst, cryptB64[v])
	}
	return dst
}

func appendDESCrypt(dst, password, salt []byte) ([]byte, error) {
	if len(salt) >= 9 && salt[0] == '_' {
		// Extended DES (BSDi): _<4-char iter><4-char salt>
		count := cryptB64Val(salt[1]) | (cryptB64Val(salt[2]) << 6) | (cryptB64Val(salt[3]) << 12) | (cryptB64Val(salt[4]) << 18)
		sVal := uint32(cryptB64Val(salt[5]) | (cryptB64Val(salt[6]) << 6) | (cryptB64Val(salt[7]) << 12) | (cryptB64Val(salt[8]) << 18))
		var key uint64
		if len(password) <= 8 {
			for i := 0; i < len(password); i++ {
				key |= uint64(password[i]&0x7f) << uint(57-i*8)
			}
		} else {
			pos := 0
			for pos < len(password) {
				var blk uint64
				for i := 0; i < 8 && pos < len(password); i++ {
					blk |= uint64(password[pos]&0x7f) << uint(57-i*8)
					pos++
				}
				key ^= blk
				ks := desKeySchedule(key)
				key = desCryptRaw(ks, 0, 1)
				// Mask parity bits per BSDi xdes spec.
				var masked uint64
				for i := 0; i < 8; i++ {
					b := (key >> uint(56-i*8)) & 0xfe
					masked |= b << uint(56-i*8)
				}
				key = masked
			}
		}
		ks := desKeySchedule(key)
		out := desCryptRaw(ks, sVal, count)
		dst = append(dst, salt[:9]...)
		return appendDESCryptBlock(dst, out), nil
	}
	if len(salt) < 2 {
		return dst, errInvalidArg("invalid des salt")
	}
	sVal := uint32(cryptB64Val(salt[0]) | (cryptB64Val(salt[1]) << 6))
	var key uint64
	for i := 0; i < 8 && i < len(password); i++ {
		key |= uint64(password[i]&0x7f) << uint(57-i*8)
	}
	ks := desKeySchedule(key)
	out := desCryptRaw(ks, sVal, 25)
	dst = append(dst, salt[:2]...)
	return appendDESCryptBlock(dst, out), nil
}

// --- OpenPGP ASCII Armor / Dearmor (RFC 4880 CRC24) -------------------------

func openPGPCRC24(data []byte) uint32 {
	const initCRC uint32 = 0x00b704ce
	const poly uint32 = 0x01864cfb
	crc := initCRC
	for _, b := range data {
		crc ^= uint32(b) << 16
		for i := 0; i < 8; i++ {
			crc <<= 1
			if crc&0x01000000 != 0 {
				crc ^= poly
			}
		}
	}
	return crc & 0x00ffffff
}

// AppendArmor encodes raw bytes in PostgreSQL pgcrypto OpenPGP ASCII armor format.
func AppendArmor(dst, data []byte) []byte {
	dst = append(dst, "-----BEGIN PGP MESSAGE-----\n\n"...)
	enc := base64.StdEncoding.EncodeToString(data)
	for i := 0; i < len(enc); i += 76 {
		end := i + 76
		if end > len(enc) {
			end = len(enc)
		}
		dst = append(dst, enc[i:end]...)
		dst = append(dst, '\n')
	}
	crc := openPGPCRC24(data)
	var crcBytes [3]byte
	crcBytes[0] = byte(crc >> 16)
	crcBytes[1] = byte(crc >> 8)
	crcBytes[2] = byte(crc)
	dst = append(dst, '=')
	dst = append(dst, base64.StdEncoding.EncodeToString(crcBytes[:])...)
	dst = append(dst, "\n-----END PGP MESSAGE-----\n"...)
	return dst
}

// AppendDearmor decodes OpenPGP ASCII armor back into raw bytes and verifies CRC24.
func AppendDearmor(dst, text []byte) ([]byte, error) {
	lines := strings.Split(string(text), "\n")
	inBody := false
	headerDone := false
	var b64 bytes.Buffer
	var crcLine string
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if !inBody {
			if strings.HasPrefix(line, "-----BEGIN ") {
				inBody = true
			}
			continue
		}
		if !headerDone {
			if strings.TrimSpace(line) == "" {
				headerDone = true
			}
			continue
		}
		if strings.HasPrefix(line, "-----END ") {
			break
		}
		if strings.HasPrefix(line, "=") {
			crcLine = line[1:]
			continue
		}
		b64.WriteString(strings.TrimSpace(line))
	}
	if !inBody {
		return dst, errInvalidArg("Wrong PGP armor header")
	}
	raw, err := base64.StdEncoding.DecodeString(b64.String())
	if err != nil {
		return dst, errInvalidArg("Corrupt ascii-armor")
	}
	if crcLine != "" {
		gotCRC, err := base64.StdEncoding.DecodeString(strings.TrimSpace(crcLine))
		if err != nil || len(gotCRC) != 3 {
			return dst, errInvalidArg("Corrupt ascii-armor checksum")
		}
		want := openPGPCRC24(raw)
		if gotCRC[0] != byte(want>>16) || gotCRC[1] != byte(want>>8) || gotCRC[2] != byte(want) {
			return dst, errInvalidArg("CRC error")
		}
	}
	return append(dst, raw...), nil
}

// --- AES-CBC/ECB encrypt/decrypt (PG pgcrypto compatible) -------------------

func normalizeAESKey(key []byte) [32]byte {
	var out [32]byte
	copy(out[:], key)
	return out
}

func aesKeyLen(n int) int {
	switch {
	case n <= 16:
		return 16
	case n <= 24:
		return 24
	default:
		return 32
	}
}

func parseCipherSpec(spec []byte) (mode string, padPKCS bool, err error) {
	s := strings.ToLower(strings.TrimSpace(string(spec)))
	parts := strings.Split(s, "/")
	if len(parts) == 0 || parts[0] == "" {
		return "", false, errInvalidArg("invalid cipher specification")
	}
	mode = parts[0]
	padPKCS = true
	for _, opt := range parts[1:] {
		if opt == "pad:none" {
			padPKCS = false
		} else if opt == "pad:pkcs" {
			padPKCS = true
		} else {
			return "", false, errInvalidArg("unsupported cipher option: " + opt)
		}
	}
	switch mode {
	case "aes", "aes-cbc":
		return "aes-cbc", padPKCS, nil
	case "aes-ecb":
		return "aes-ecb", padPKCS, nil
	default:
		return "", false, errInvalidArg("unsupported cipher: " + mode)
	}
}

// AppendEncryptIV implements PostgreSQL pgcrypto encrypt_iv/encrypt (AES-CBC/ECB).
func AppendEncryptIV(dst, data, key, iv, spec []byte) ([]byte, error) {
	mode, padPKCS, err := parseCipherSpec(spec)
	if err != nil {
		return dst, err
	}
	kBuf := normalizeAESKey(key)
	block, err := aes.NewCipher(kBuf[:aesKeyLen(len(key))])
	if err != nil {
		return dst, err
	}
	bs := block.BlockSize()
	plain := data
	var padded []byte
	if padPKCS {
		pad := bs - (len(data) % bs)
		padded = make([]byte, len(data)+pad)
		copy(padded, data)
		for i := len(data); i < len(padded); i++ {
			padded[i] = byte(pad)
		}
		plain = padded
	} else if len(data)%bs != 0 {
		return dst, errInvalidArg("data size must be a multiple of block size")
	}
	start := len(dst)
	dst = append(dst, make([]byte, len(plain))...)
	out := dst[start:]
	if mode == "aes-cbc" {
		var ivBuf [aes.BlockSize]byte
		copy(ivBuf[:], iv)
		cipher.NewCBCEncrypter(block, ivBuf[:]).CryptBlocks(out, plain)
	} else {
		for i := 0; i < len(plain); i += bs {
			block.Encrypt(out[i:i+bs], plain[i:i+bs])
		}
	}
	return dst, nil
}

// AppendDecryptIV implements PostgreSQL pgcrypto decrypt_iv/decrypt (AES-CBC/ECB).
func AppendDecryptIV(dst, data, key, iv, spec []byte) ([]byte, error) {
	mode, padPKCS, err := parseCipherSpec(spec)
	if err != nil {
		return dst, err
	}
	kBuf := normalizeAESKey(key)
	block, err := aes.NewCipher(kBuf[:aesKeyLen(len(key))])
	if err != nil {
		return dst, err
	}
	bs := block.BlockSize()
	if len(data)%bs != 0 {
		return dst, errInvalidArg("decrypt error: invalid block size")
	}
	plain := make([]byte, len(data))
	if mode == "aes-cbc" {
		var ivBuf [aes.BlockSize]byte
		copy(ivBuf[:], iv)
		cipher.NewCBCDecrypter(block, ivBuf[:]).CryptBlocks(plain, data)
	} else {
		for i := 0; i < len(data); i += bs {
			block.Decrypt(plain[i:i+bs], data[i:i+bs])
		}
	}
	if padPKCS {
		if len(plain) == 0 {
			return dst, errInvalidArg("decrypt error: empty padded plaintext")
		}
		pad := int(plain[len(plain)-1])
		if pad < 1 || pad > bs || pad > len(plain) {
			return dst, errInvalidArg("decrypt error: invalid PKCS padding")
		}
		for i := len(plain) - pad; i < len(plain); i++ {
			if plain[i] != byte(pad) {
				return dst, errInvalidArg("decrypt error: invalid PKCS padding")
			}
		}
		plain = plain[:len(plain)-pad]
	}
	return append(dst, plain...), nil
}

// --- RFC 4880 pgp_sym_encrypt / pgp_sym_decrypt (AES-128 + Iterated SHA-1 S2K) ---

func s2kIteratedSHA1(keyOut, pass, salt []byte, countByte byte) {
	count := (16 + int(countByte&15)) << ((countByte >> 4) + 6)
	total := len(salt) + len(pass)
	if total == 0 {
		return
	}
	h := sha1.New()
	rem := count
	for rem > 0 {
		if rem >= len(salt) {
			_, _ = h.Write(salt)
			rem -= len(salt)
		} else {
			_, _ = h.Write(salt[:rem])
			rem = 0
			break
		}
		if rem >= len(pass) {
			_, _ = h.Write(pass)
			rem -= len(pass)
		} else {
			_, _ = h.Write(pass[:rem])
			rem = 0
		}
	}
	var sum [sha1.Size]byte
	h.Sum(sum[:0])
	copy(keyOut, sum[:])
}

func appendPGPNewLen(dst []byte, n int) []byte {
	switch {
	case n < 192:
		return append(dst, byte(n))
	case n < 8384:
		v := n - 192
		return append(dst, byte((v>>8)+192), byte(v))
	default:
		return append(dst, 255, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
}

func readPGPPacket(src []byte) (tag byte, body, rest []byte, ok bool) {
	if len(src) < 2 || src[0]&0x80 == 0 {
		return 0, nil, nil, false
	}
	hdr := src[0]
	if hdr&0x40 != 0 {
		// New format packet.
		tag = hdr & 0x3f
		p := 1
		var l int
		switch {
		case src[p] < 192:
			l = int(src[p])
			p++
		case src[p] < 224:
			if p+1 >= len(src) {
				return 0, nil, nil, false
			}
			l = ((int(src[p]) - 192) << 8) + int(src[p+1]) + 192
			p += 2
		case src[p] == 255:
			if p+4 >= len(src) {
				return 0, nil, nil, false
			}
			l = int(binary.BigEndian.Uint32(src[p+1 : p+5]))
			p += 5
		default:
			return 0, nil, nil, false
		}
		if l < 0 || p+l > len(src) {
			return 0, nil, nil, false
		}
		return tag, src[p : p+l], src[p+l:], true
	}
	// Old format packet.
	tag = (hdr >> 2) & 0x0f
	lenType := hdr & 0x03
	p := 1
	var l int
	switch lenType {
	case 0:
		l = int(src[p])
		p++
	case 1:
		if p+1 >= len(src) {
			return 0, nil, nil, false
		}
		l = int(binary.BigEndian.Uint16(src[p : p+2]))
		p += 2
	case 2:
		if p+3 >= len(src) {
			return 0, nil, nil, false
		}
		l = int(binary.BigEndian.Uint32(src[p : p+4]))
		p += 4
	case 3:
		l = len(src) - p
	}
	if l < 0 || p+l > len(src) {
		return 0, nil, nil, false
	}
	return tag, src[p : p+l], src[p+l:], true
}

// AppendPGPSymEncrypt produces an RFC 4880 SKESK(tag 3) + SEIPD(tag 18) AES-128 message.
func AppendPGPSymEncrypt(dst, data, pass []byte, binaryData bool) ([]byte, error) {
	var salt [8]byte
	fillRandomBytes(salt[:])
	const countByte byte = 0x60 // 65536 iterations
	var key [16]byte
	s2kIteratedSHA1(key[:], pass, salt[:], countByte)

	// Packet 1: SKESK (tag 3, new format 0xC3): ver=4, cipher=AES128(7), s2k=iterated(3), hash=SHA1(2), salt[8], countByte.
	dst = append(dst, 0xc3, 13, 4, 7, 3, 2)
	dst = append(dst, salt[:]...)
	dst = append(dst, countByte)

	// Build plaintext: 16 random prefix + repeated last 2 bytes + Literal Data packet + MDC packet.
	var prefix [18]byte
	fillRandomBytes(prefix[:16])
	prefix[16], prefix[17] = prefix[14], prefix[15]

	litMode := byte('t')
	if binaryData {
		litMode = 'b'
	}
	litBodyLen := 6 + len(data)
	plain := make([]byte, 0, 18+2+5+litBodyLen+22)
	plain = append(plain, prefix[:]...)
	plain = append(plain, 0xcb) // tag 11 new format
	plain = appendPGPNewLen(plain, litBodyLen)
	plain = append(plain, litMode, 0, 0, 0, 0, 0)
	plain = append(plain, data...)
	plain = append(plain, 0xd3, 0x14) // tag 19 MDC header, len 20
	mdc := sha1.Sum(plain)
	plain = append(plain, mdc[:]...)

	block, err := aes.NewCipher(key[:])
	if err != nil {
		return dst, err
	}
	var zeroIV [aes.BlockSize]byte
	enc := make([]byte, len(plain))
	cipher.NewCFBEncrypter(block, zeroIV[:]).XORKeyStream(enc, plain)

	// Packet 2: SEIPD (tag 18, new format 0xD2): ver=1 + encrypted bytes.
	dst = append(dst, 0xd2)
	dst = appendPGPNewLen(dst, 1+len(enc))
	dst = append(dst, 1)
	dst = append(dst, enc...)
	return dst, nil
}

// AppendPGPSymDecrypt decrypts an RFC 4880 SKESK + SEIPD message (AES-128/192/256, SHA-1/SHA-256).
func AppendPGPSymDecrypt(dst, msg, pass []byte) ([]byte, error) {
	tag, skesk, rest, ok := readPGPPacket(msg)
	if !ok || tag != 3 || len(skesk) < 4 || skesk[0] != 4 {
		return dst, errInvalidArg("Wrong key or corrupt data")
	}
	cipherAlg := skesk[1]
	keyLen := 0
	switch cipherAlg {
	case 7:
		keyLen = 16
	case 8:
		keyLen = 24
	case 9:
		keyLen = 32
	default:
		return dst, errInvalidArg("Unsupported symmetric cipher algorithm")
	}
	var key [32]byte
	s2kType := skesk[2]
	hashAlg := skesk[3]
	if hashAlg != 2 {
		return dst, errInvalidArg("Unsupported S2K hash algorithm")
	}
	switch s2kType {
	case 0:
		sum := sha1.Sum(pass)
		copy(key[:keyLen], sum[:])
	case 1:
		if len(skesk) < 12 {
			return dst, errInvalidArg("Wrong key or corrupt data")
		}
		h := sha1.New()
		_, _ = h.Write(skesk[4:12])
		_, _ = h.Write(pass)
		copy(key[:keyLen], h.Sum(nil))
	case 3:
		if len(skesk) < 13 {
			return dst, errInvalidArg("Wrong key or corrupt data")
		}
		s2kIteratedSHA1(key[:keyLen], pass, skesk[4:12], skesk[12])
	default:
		return dst, errInvalidArg("Unsupported S2K type")
	}

	tag2, seipd, _, ok := readPGPPacket(rest)
	if !ok || tag2 != 18 || len(seipd) < 1+18+22 || seipd[0] != 1 {
		return dst, errInvalidArg("Wrong key or corrupt data")
	}
	block, err := aes.NewCipher(key[:keyLen])
	if err != nil {
		return dst, err
	}
	var zeroIV [aes.BlockSize]byte
	plain := make([]byte, len(seipd)-1)
	cipher.NewCFBDecrypter(block, zeroIV[:]).XORKeyStream(plain, seipd[1:])
	if plain[14] != plain[16] || plain[15] != plain[17] {
		return dst, errInvalidArg("Wrong key or corrupt data")
	}
	mdcOff := len(plain) - 22
	if plain[mdcOff] != 0xd3 || plain[mdcOff+1] != 0x14 {
		return dst, errInvalidArg("Corrupt data: missing MDC")
	}
	gotMDC := sha1.Sum(plain[:mdcOff+2])
	if subtle.ConstantTimeCompare(gotMDC[:], plain[mdcOff+2:]) != 1 {
		return dst, errInvalidArg("Wrong key or corrupt data")
	}
	litTag, litBody, _, ok := readPGPPacket(plain[18:mdcOff])
	if !ok || litTag != 11 || len(litBody) < 6 {
		return dst, errInvalidArg("Corrupt literal data packet")
	}
	nameLen := int(litBody[1])
	if 2+nameLen+4 > len(litBody) {
		return dst, errInvalidArg("Corrupt literal data packet")
	}
	return append(dst, litBody[2+nameLen+4:]...), nil
}

// --- gen_salt and crypt dispatch --------------------------------------------

// AppendGenSalt generates a crypt-compatible salt for 'bf', 'md5', 'des', 'xdes',
// 'sha256crypt'/'sha256', or 'sha512crypt'/'sha512' directly into dst.
func AppendGenSalt(dst, alg []byte, hasIter bool, iter int64) ([]byte, error) {
	switch {
	case equalFoldASCIIBytes(alg, "bf"):
		cost := int64(bfDefaultCost)
		if hasIter {
			cost = iter
		}
		if cost < bfMinCost || cost > bfMaxCost {
			return dst, errInvalidArg("gen_salt: Incorrect number of rounds")
		}
		var rnd [16]byte
		fillRandomBytes(rnd[:])
		dst = append(dst, '$', '2', 'a', '$', byte('0'+cost/10), byte('0'+cost%10), '$')
		return encodeBcryptB64(dst, rnd[:]), nil

	case equalFoldASCIIBytes(alg, "md5"):
		var rnd [6]byte
		fillRandomBytes(rnd[:])
		dst = append(dst, '$', '1', '$')
		dst = appendCryptB64_24(dst, rnd[2], rnd[1], rnd[0], 4)
		dst = appendCryptB64_24(dst, rnd[5], rnd[4], rnd[3], 4)
		return dst, nil

	case equalFoldASCIIBytes(alg, "des"):
		var rnd [2]byte
		fillRandomBytes(rnd[:])
		return append(dst, cryptB64[rnd[0]&0x3f], cryptB64[rnd[1]&0x3f]), nil

	case equalFoldASCIIBytes(alg, "xdes"):
		count := int64(xdesDefaultIterCount)
		if hasIter {
			count = iter
		}
		if count < 1 || count > xdesMaxIterCount || count%2 == 0 {
			return dst, errInvalidArg("gen_salt: Incorrect number of rounds")
		}
		var rnd [3]byte
		fillRandomBytes(rnd[:])
		dst = append(dst, '_')
		dst = append(dst,
			cryptB64[count&0x3f],
			cryptB64[(count>>6)&0x3f],
			cryptB64[(count>>12)&0x3f],
			cryptB64[(count>>18)&0x3f],
		)
		return appendCryptB64_24(dst, rnd[2], rnd[1], rnd[0], 4), nil

	case equalFoldASCIIBytes(alg, "sha256"), equalFoldASCIIBytes(alg, "sha256crypt"):
		rounds := int64(sha256DefaultRounds)
		if hasIter {
			rounds = iter
		}
		if rounds < sha256MinRounds || rounds > sha256MaxRounds {
			return dst, errInvalidArg("gen_salt: Incorrect number of rounds")
		}
		var rnd [12]byte
		fillRandomBytes(rnd[:])
		dst = append(dst, "$5$rounds="...)
		dst = strconv.AppendInt(dst, rounds, 10)
		dst = append(dst, '$')
		return encodeCustomBase64(dst, rnd[:], cryptB64), nil

	case equalFoldASCIIBytes(alg, "sha512"), equalFoldASCIIBytes(alg, "sha512crypt"):
		rounds := int64(sha256DefaultRounds)
		if hasIter {
			rounds = iter
		}
		if rounds < sha256MinRounds || rounds > sha256MaxRounds {
			return dst, errInvalidArg("gen_salt: Incorrect number of rounds")
		}
		var rnd [12]byte
		fillRandomBytes(rnd[:])
		dst = append(dst, "$6$rounds="...)
		dst = strconv.AppendInt(dst, rounds, 10)
		dst = append(dst, '$')
		return encodeCustomBase64(dst, rnd[:], cryptB64), nil

	default:
		return dst, errInvalidArg("Unknown crypt algorithm")
	}
}

// AppendCrypt computes a PostgreSQL pgcrypto-compatible password hash for
// bcrypt ($2a$/$2b$), md5 ($1$), sha256crypt ($5$), sha512crypt ($6$), xdes (_...),
// and traditional des (2-char salt).
func AppendCrypt(dst, password, salt []byte) ([]byte, error) {
	switch {
	case len(salt) >= 29 && salt[0] == '$' && salt[1] == '2' && (salt[2] == 'a' || salt[2] == 'b') && salt[3] == '$' && salt[6] == '$':
		return appendBcrypt(dst, password, salt)
	case len(salt) >= 4 && salt[0] == '$' && salt[1] == '1' && salt[2] == '$':
		return appendMD5Crypt(dst, password, salt)
	case len(salt) >= 4 && salt[0] == '$' && salt[1] == '5' && salt[2] == '$':
		return appendSHACrypt(dst, password, salt, false)
	case len(salt) >= 4 && salt[0] == '$' && salt[1] == '6' && salt[2] == '$':
		return appendSHACrypt(dst, password, salt, true)
	case len(salt) >= 9 && salt[0] == '_':
		return appendDESCrypt(dst, password, salt)
	case len(salt) >= 2 && salt[0] != '$':
		return appendDESCrypt(dst, password, salt)
	default:
		return dst, errInvalidArg("invalid salt format for crypt")
	}
}

func indexByte(b []byte, c byte) int {
	for i := 0; i < len(b); i++ {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func parseUintASCII(b []byte) (int64, bool) {
	if len(b) == 0 || len(b) > 12 {
		return 0, false
	}
	var v int64
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	return v, true
}

// --- Scalar & Batch evaluators ----------------------------------------------

func evalDigest(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 {
		return dst, KindNull, false, errInvalidArg("digest expects 2 arguments (data, type)")
	}
	if (args[0].Kind != KindBytes && args[0].Kind != KindText) || args[1].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("digest expects (bytes|text, text)")
	}
	out, err := AppendDigest(dst, args[0].Bytes, args[1].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func evalHMAC(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 3 {
		return dst, KindNull, false, errInvalidArg("hmac expects 3 arguments (data, key, type)")
	}
	if (args[0].Kind != KindBytes && args[0].Kind != KindText) ||
		(args[1].Kind != KindBytes && args[1].Kind != KindText) ||
		args[2].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("hmac expects (bytes|text, bytes|text, text)")
	}
	out, err := AppendHMAC(dst, args[0].Bytes, args[1].Bytes, args[2].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func evalGenRandomBytes(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 1 || args[0].Kind != KindInt64 {
		return dst, KindNull, false, errInvalidArg("gen_random_bytes expects 1 integer argument")
	}
	n := args[0].Int64
	if n < 1 || n > pgcryptoMaxRandomBytes {
		return dst, KindNull, false, errInvalidArg("gen_random_bytes length must be between 1 and 1024")
	}
	start := len(dst)
	need := start + int(n)
	if cap(dst) < need {
		grown := make([]byte, need)
		copy(grown, dst)
		dst = grown
	} else {
		dst = dst[:need]
	}
	fillRandomBytes(dst[start:need])
	return dst, KindBytes, false, nil
}

func evalGenRandomUUID(dst []byte, _ []Arg) ([]byte, Kind, bool, error) {
	return AppendUUIDv4(dst), KindUUID, false, nil
}

func evalGenSalt(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) < 1 || len(args) > 2 || args[0].Kind != KindText {
		return dst, KindNull, false, errInvalidArg("gen_salt expects (type [, iter_count])")
	}
	hasIter := false
	var iter int64
	if len(args) == 2 {
		if args[1].Kind != KindInt64 {
			return dst, KindNull, false, errInvalidArg("gen_salt iter_count must be an integer")
		}
		hasIter = true
		iter = args[1].Int64
	}
	out, err := AppendGenSalt(dst, args[0].Bytes, hasIter, iter)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindText, false, nil
}

func evalCrypt(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 2 ||
		(args[0].Kind != KindText && args[0].Kind != KindBytes) ||
		(args[1].Kind != KindText && args[1].Kind != KindBytes) {
		return dst, KindNull, false, errInvalidArg("crypt expects (password text, salt text)")
	}
	out, err := AppendCrypt(dst, args[0].Bytes, args[1].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindText, false, nil
}

func evalArmor(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) < 1 || (args[0].Kind != KindBytes && args[0].Kind != KindText) {
		return dst, KindNull, false, errInvalidArg("armor expects (bytea)")
	}
	return AppendArmor(dst, args[0].Bytes), KindText, false, nil
}

func evalDearmor(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 1 || (args[0].Kind != KindText && args[0].Kind != KindBytes) {
		return dst, KindNull, false, errInvalidArg("dearmor expects (text)")
	}
	out, err := AppendDearmor(dst, args[0].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func evalEncrypt(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 3 {
		return dst, KindNull, false, errInvalidArg("encrypt expects 3 arguments (data, key, type)")
	}
	out, err := AppendEncryptIV(dst, args[0].Bytes, args[1].Bytes, nil, args[2].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func decodePGHexBytea(b []byte) ([]byte, bool) {
	if len(b) < 2 || b[0] != '\\' || (b[1] != 'x' && b[1] != 'X') {
		return b, false
	}
	h := b[2:]
	if len(h)%2 != 0 {
		return b, false
	}
	out := make([]byte, len(h)/2)
	for i := 0; i < len(out); i++ {
		hi, ok1 := hexVal(h[i*2])
		lo, ok2 := hexVal(h[i*2+1])
		if !ok1 || !ok2 {
			return b, false
		}
		out[i] = (hi << 4) | lo
	}
	return out, true
}

func evalDecrypt(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 3 {
		return dst, KindNull, false, errInvalidArg("decrypt expects 3 arguments (data, key, type)")
	}
	data := args[0].Bytes
	if args[0].Kind == KindText {
		data, _ = decodePGHexBytea(data)
	}
	out, err := AppendDecryptIV(dst, data, args[1].Bytes, nil, args[2].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func evalEncryptIV(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 4 {
		return dst, KindNull, false, errInvalidArg("encrypt_iv expects 4 arguments (data, key, iv, type)")
	}
	out, err := AppendEncryptIV(dst, args[0].Bytes, args[1].Bytes, args[2].Bytes, args[3].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func evalDecryptIV(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
	if len(args) != 4 {
		return dst, KindNull, false, errInvalidArg("decrypt_iv expects 4 arguments (data, key, iv, type)")
	}
	data := args[0].Bytes
	if args[0].Kind == KindText {
		data, _ = decodePGHexBytea(data)
	}
	out, err := AppendDecryptIV(dst, data, args[1].Bytes, args[2].Bytes, args[3].Bytes)
	if err != nil {
		return dst, KindNull, false, err
	}
	return out, KindBytes, false, nil
}

func evalPGPSymEncrypt(binaryData bool) ScalarFuncFunc {
	return func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
		if len(args) < 2 || len(args) > 3 {
			return dst, KindNull, false, errInvalidArg("pgp_sym_encrypt expects (data, psw [, options])")
		}
		out, err := AppendPGPSymEncrypt(dst, args[0].Bytes, args[1].Bytes, binaryData)
		if err != nil {
			return dst, KindNull, false, err
		}
		return out, KindBytes, false, nil
	}
}

func evalPGPSymDecrypt(kind Kind) ScalarFuncFunc {
	return func(dst []byte, args []Arg) ([]byte, Kind, bool, error) {
		if len(args) < 2 || len(args) > 3 {
			return dst, KindNull, false, errInvalidArg("pgp_sym_decrypt expects (msg, psw [, options])")
		}
		msg := args[0].Bytes
		if args[0].Kind == KindText {
			msg, _ = decodePGHexBytea(msg)
		}
		out, err := AppendPGPSymDecrypt(dst, msg, args[1].Bytes)
		if err != nil {
			return dst, KindNull, false, err
		}
		return out, kind, false, nil
	}
}

func evalBatchDigest(rows int, inputs []BatchColumn, out *BatchOutput) error {
	if len(inputs) != 2 {
		return errInvalidArg("batch digest expects 2 input columns (data, type)")
	}
	dataCol := &inputs[0]
	algCol := &inputs[1]
	var fixedAlg hmacAlg
	if algCol.Broadcast && !algCol.IsNull(0) {
		fixedAlg = parseHashAlg(algCol.BytesAt(0))
		if fixedAlg == algUnknown {
			return errInvalidArg("cannot use digest algorithm: unsupported hash type")
		}
	}
	estPerRow := 32
	switch fixedAlg {
	case algSHA512:
		estPerRow = 64
	case algSHA384:
		estPerRow = 48
	case algSHA224:
		estPerRow = 28
	case algMD5:
		estPerRow = 16
	}
	out.ResetBytes(KindBytes, rows, rows*estPerRow)
	for i := 0; i < rows; i++ {
		if dataCol.IsNull(i) || algCol.IsNull(i) {
			out.Nulls[i] = true
			out.Offsets[i+1] = int32(len(out.Bytes))
			continue
		}
		alg := fixedAlg
		if alg == algUnknown {
			alg = parseHashAlg(algCol.BytesAt(i))
		}
		rowData := dataCol.BytesAt(i)
		switch alg {
		case algMD5:
			sum := md5.Sum(rowData)
			out.Bytes = append(out.Bytes, sum[:]...)
		case algSHA1:
			sum := sha1.Sum(rowData)
			out.Bytes = append(out.Bytes, sum[:]...)
		case algSHA224:
			sum := sha256.Sum224(rowData)
			out.Bytes = append(out.Bytes, sum[:]...)
		case algSHA256:
			sum := sha256.Sum256(rowData)
			out.Bytes = append(out.Bytes, sum[:]...)
		case algSHA384:
			sum := sha512.Sum384(rowData)
			out.Bytes = append(out.Bytes, sum[:]...)
		case algSHA512:
			sum := sha512.Sum512(rowData)
			out.Bytes = append(out.Bytes, sum[:]...)
		default:
			return errInvalidArg("cannot use digest algorithm: unsupported hash type")
		}
		out.Offsets[i+1] = int32(len(out.Bytes))
	}
	return nil
}

func registerPgcrypto() {
	defaultRegistry.MustRegister(&Extension{
		Name:        "pgcrypto",
		Version:     "1.3",
		Comment:     "cryptographic functions",
		Schema:      "public",
		Relocatable: true,
		ScalarFuncs: []ScalarFuncDef{
			{Name: "digest", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalDigest)},
			{Name: "hmac", MinArgs: 3, MaxArgs: 3, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalHMAC)},
			{Name: "gen_random_bytes", MinArgs: 1, MaxArgs: 1, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityVolatile, Func: ScalarFuncFunc(evalGenRandomBytes)},
			{Name: "gen_random_uuid", MinArgs: 0, MaxArgs: 0, ReturnKind: KindUUID, Volatility: VolatilityVolatile, Func: ScalarFuncFunc(evalGenRandomUUID)},
			{Name: "gen_salt", MinArgs: 1, MaxArgs: 2, ReturnKind: KindText, Strict: true, Volatility: VolatilityVolatile, Func: ScalarFuncFunc(evalGenSalt)},
			{Name: "crypt", MinArgs: 2, MaxArgs: 2, ReturnKind: KindText, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalCrypt)},
			{Name: "armor", MinArgs: 1, MaxArgs: 3, ReturnKind: KindText, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalArmor)},
			{Name: "dearmor", MinArgs: 1, MaxArgs: 1, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalDearmor)},
			{Name: "encrypt", MinArgs: 3, MaxArgs: 3, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalEncrypt)},
			{Name: "decrypt", MinArgs: 3, MaxArgs: 3, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalDecrypt)},
			{Name: "encrypt_iv", MinArgs: 4, MaxArgs: 4, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalEncryptIV)},
			{Name: "decrypt_iv", MinArgs: 4, MaxArgs: 4, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: ScalarFuncFunc(evalDecryptIV)},
			{Name: "pgp_sym_encrypt", MinArgs: 2, MaxArgs: 3, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityVolatile, Func: evalPGPSymEncrypt(false)},
			{Name: "pgp_sym_encrypt_bytea", MinArgs: 2, MaxArgs: 3, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityVolatile, Func: evalPGPSymEncrypt(true)},
			{Name: "pgp_sym_decrypt", MinArgs: 2, MaxArgs: 3, ReturnKind: KindText, Strict: true, Volatility: VolatilityImmutable, Func: evalPGPSymDecrypt(KindText)},
			{Name: "pgp_sym_decrypt_bytea", MinArgs: 2, MaxArgs: 3, ReturnKind: KindBytes, Strict: true, Volatility: VolatilityImmutable, Func: evalPGPSymDecrypt(KindBytes)},
		},
		BatchFuncs: []BatchFuncDef{
			{Name: "digest", MinArgs: 2, MaxArgs: 2, ReturnKind: KindBytes, Func: BatchFuncFunc(evalBatchDigest)},
		},
	})
}
