package ext

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"
)

func TestPGCryptoOracleVectors(t *testing.T) {
	// SHA-224 digest verified against live PostgreSQL 18.6.
	d, err := AppendDigest(nil, []byte("hello"), []byte("sha224"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(d), "ea09ae9cc6768c50fcee903ed054556e5bfc8347907f12598aa24193"; got != want {
		t.Fatalf("sha224 digest = %s, want %s", got, want)
	}

	// Crypt vectors verified byte-for-byte against live PostgreSQL 18.6.
	cryptCases := []struct {
		name string
		pass string
		salt string
		want string
	}{
		{"bf_04", "secret", "$2a$04$abcdefghijklmnopqrstuu", "$2a$04$abcdefghijklmnopqrstuu2r9OfJnfCsdneAXAGHnS4UpFFP8WIrW"},
		{"bf_06", "Hello world!", "$2a$06$123456789012345678901u", "$2a$06$123456789012345678901u6O.1Tt.8ukzxj61f0mh31xMGhR/Z0mm"},
		{"md5", "secret", "$1$abcdefgh", "$1$abcdefgh$cHJi5PXp/ki/ktXzqlk6I1"},
		{"des", "secret", "ab", "abNANd1rDfiNc"},
		{"xdes", "secret", "_J9..aaaa", "_J9..aaaaCBJXOOHtPss"},
		{"sha256crypt", "secret", "$5$rounds=1000$abcdefghijklmnop", "$5$rounds=1000$abcdefghijklmnop$FzYoqjtuN.mjYqssIob4upmoKbZEpkdQMtytZuqNN/6"},
		{"sha512crypt", "secret", "$6$rounds=1000$abcdefghijklmnop", "$6$rounds=1000$abcdefghijklmnop$/ySzNKkDy6wawo9hTH6WxjPbiNMjvDjUNjja1ca1Iw8M6hvIP5521AJRYCq2LKFri/5fZ6KSUYfs/3ZzFVhh./"},
	}
	for _, tc := range cryptCases {
		got, err := AppendCrypt(nil, []byte(tc.pass), []byte(tc.salt))
		if err != nil {
			t.Errorf("%s error: %v", tc.name, err)
			continue
		}
		if string(got) != tc.want {
			t.Errorf("%s:\n got=%q\nwant=%q", tc.name, string(got), tc.want)
		}
	}

	// gen_salt all algorithms
	for _, tc := range []struct {
		alg     string
		hasIter bool
		iter    int64
		prefix  string
	}{
		{"bf", true, 4, "$2a$04$"},
		{"md5", false, 0, "$1$"},
		{"des", false, 0, ""},
		{"xdes", false, 0, "_"},
		{"sha256crypt", true, 1000, "$5$rounds=1000$"},
		{"sha512crypt", true, 1000, "$6$rounds=1000$"},
	} {
		salt, err := AppendGenSalt(nil, []byte(tc.alg), tc.hasIter, tc.iter)
		if err != nil {
			t.Errorf("gen_salt(%s) err: %v", tc.alg, err)
			continue
		}
		if tc.prefix != "" && !strings.HasPrefix(string(salt), tc.prefix) {
			t.Errorf("gen_salt(%s) = %q, want prefix %q", tc.alg, string(salt), tc.prefix)
		}
		h, err := AppendCrypt(nil, []byte("pw"), salt)
		if err != nil {
			t.Errorf("crypt(pw, gen_salt(%s)=%q) err: %v", tc.alg, string(salt), err)
			continue
		}
		h2, err := AppendCrypt(nil, []byte("pw"), h)
		if err != nil || !bytes.Equal(h, h2) {
			t.Errorf("crypt self-verify failed for %s: %q vs %q (%v)", tc.alg, string(h), string(h2), err)
		}
	}

	// Armor / Dearmor exact PG 18.6 parity.
	armored := AppendArmor(nil, []byte{1, 2, 3, 4, 5})
	wantArmor := "-----BEGIN PGP MESSAGE-----\n\nAQIDBAU=\n=HNqR\n-----END PGP MESSAGE-----\n"
	if string(armored) != wantArmor {
		t.Fatalf("armor mismatch:\n got=%q\nwant=%q", string(armored), wantArmor)
	}
	dearmored, err := AppendDearmor(nil, armored)
	if err != nil || !bytes.Equal(dearmored, []byte{1, 2, 3, 4, 5}) {
		t.Fatalf("dearmor mismatch: %x err=%v", dearmored, err)
	}

	// AES-CBC exact PG 18.6 parity.
	enc, err := AppendEncryptIV(nil, []byte("hello world"), []byte("0123456789abcdef"), nil, []byte("aes-cbc/pad:pkcs"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := hex.EncodeToString(enc), "8169bed4ef49a8874559c5b200daade7"; got != want {
		t.Fatalf("aes-cbc encrypt = %s, want %s", got, want)
	}
	dec, err := AppendDecryptIV(nil, enc, []byte("0123456789abcdef"), nil, []byte("aes-cbc/pad:pkcs"))
	if err != nil || string(dec) != "hello world" {
		t.Fatalf("aes-cbc decrypt = %q err=%v", string(dec), err)
	}

	// PGP symmetric roundtrip.
	msg, err := AppendPGPSymEncrypt(nil, []byte("secret msg"), []byte("pass123"), false)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := AppendPGPSymDecrypt(nil, msg, []byte("pass123"))
	if err != nil || string(pt) != "secret msg" {
		t.Fatalf("pgp_sym decrypt = %q err=%v", string(pt), err)
	}
	if _, err := AppendPGPSymDecrypt(nil, msg, []byte("wrong")); err == nil {
		t.Fatal("expected wrong key error")
	}
}

func TestUUIDV1AndV3OracleVectors(t *testing.T) {
	v3 := AppendUUIDv3(nil, UUIDNamespaceDNS, []byte("www.example.com"))
	if got, want := string(v3), "5df41881-3aed-3515-88a7-2f4a814cf09e"; got != want {
		t.Fatalf("uuid_v3 = %s, want %s", got, want)
	}
	v1a := string(AppendUUIDv1(nil))
	v1b := string(AppendUUIDv1(nil))
	if v1a == v1b || v1a[14] != '1' || v1b[14] != '1' {
		t.Fatalf("uuid_v1 invalid or duplicate: %q %q", v1a, v1b)
	}
	v1mc := string(AppendUUIDv1MC(nil))
	if v1mc[14] != '1' {
		t.Fatalf("uuid_v1mc invalid version: %q", v1mc)
	}
}

func TestE5ZeroAllocWarmPaths(t *testing.T) {
	dst := make([]byte, 0, 128)
	payload := []byte("VibeDB zero-alloc payload")
	key := []byte("secret-signing-key-32-bytes-1234")
	alg := []byte("sha256")
	dtBytes := []byte("2026-01-05 09:07:03.123456")
	fmtDT := []byte("YYYY-MM-DD HH24:MI:SS.US IYYY-\"W\"IW-ID")
	plan := CompileToCharPlan(fmtDT)
	dt, _ := ParseDateTime(dtBytes)
	num := PGNumberValue{Kind: PGNumberKindDecimal, Num: []byte("1234567.89")}

	// Warm caches.
	_, _ = AppendToChar(dst[:0], dtBytes, fmtDT)
	_, _ = AppendPGToCharNumber(dst[:0], num, "FM9,999,999.99")
	_, _ = AppendHMAC(dst[:0], payload, key, alg)
	_ = AppendUUIDv4(dst[:0])

	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"digest", func() { dst, _ = AppendDigest(dst[:0], payload, alg) }},
		{"hmac", func() { dst, _ = AppendHMAC(dst[:0], payload, key, alg) }},
		{"uuid_v1", func() { dst = AppendUUIDv1(dst[:0]) }},
		{"uuid_v1mc", func() { dst = AppendUUIDv1MC(dst[:0]) }},
		{"uuid_v3", func() { dst = AppendUUIDv3(dst[:0], UUIDNamespaceDNS, payload) }},
		{"uuid_v4", func() { dst = AppendUUIDv4(dst[:0]) }},
		{"uuid_v5", func() { dst = AppendUUIDv5(dst[:0], UUIDNamespaceDNS, payload) }},
		{"to_char_plan", func() { dst = plan.Append(dst[:0], dt) }},
		{"to_char_cached", func() { dst, _ = AppendToChar(dst[:0], dtBytes, fmtDT) }},
		{"to_char_num", func() { dst, _ = AppendPGToCharNumber(dst[:0], num, "FM9,999,999.99") }},
	} {
		allocs := testing.AllocsPerRun(200, tc.fn)
		if allocs != 0 {
			t.Errorf("%s warm allocs = %.2f, want 0", tc.name, allocs)
		}
	}
}
