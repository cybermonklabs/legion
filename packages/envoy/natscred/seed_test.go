package natscred_test

import (
	"encoding/base32"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/cputest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

// HoldsSeed finds an nkey seed of any type, in every spelling a reader or a decoder takes for the
// same seed: whole or inside a longer value or base32 run, in either case, percent-encoded up to
// three times, padded, with its last character's unused bits changed (nkeys v0.4 reads that
// spelling), with '.', '-', '_' or whitespace inside it (nkeys v0.4 reads line breaks; DNS labels
// and groups split on the others). A value that is no seed is not found, and neither is any clean
// value of the same shapes.
func TestHoldsSeed(t *testing.T) {
	t.Parallel()
	// nats-io's vector: nkeys v0.4.15 README.md line 45, and its public key, line 49.
	const seed = "SUAKYRHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD43IZY"
	const publicKey = "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT"
	if !strings.HasSuffix(seed, "Y") {
		t.Fatal("the spelling row changes a final Y")
	}
	percentEncoded := func(text string) string {
		var b strings.Builder
		for i := range len(text) {
			fmt.Fprintf(&b, "%%%02X", text[i])
		}
		return b.String()
	}
	group := func(sep string, n int) string {
		var parts []string
		for i := 0; i < len(seed); i += n {
			parts = append(parts, seed[i:min(i+n, len(seed))])
		}
		return strings.Join(parts, sep)
	}
	const k = 29 // where a split row cuts the seed
	// encoded is the seed percent-encoded times times, as a URL nested in a URL encodes it again.
	encoded := func(times int) string {
		text := percentEncoded(seed)
		for range times - 1 {
			text = strings.ReplaceAll(text, "%", "%25")
		}
		return text
	}
	// nkeys v0.4's decoder, which nats-server 2.15.3 links, reads a seed whose third letter is 'A'
	// to 'D' (it masks the low three bits of the second byte), so a spelling with 'B' there and its
	// checksum recomputed is the same seed to it, and one with 'E' is none. nkeys v0.5.1, this
	// module's, refuses the 'B' spelling as well: HoldsSeed must find it without asking nkeys.
	thirdB, thirdE := respelled(t, seed, 'B'), respelled(t, seed, 'E')
	if prefix, raw, ok := nkeysV04Seed(thirdB); !ok || prefix != nkeys.PrefixByteUser || raw != seedBytes(t, seed) {
		t.Fatalf("nkeys v0.4 does not read the third-letter-B spelling as the seed: prefix %v, read %v", prefix, ok)
	}
	if _, _, ok := nkeysV04Seed(thirdE); ok {
		t.Fatal("nkeys v0.4 reads the third-letter-E spelling")
	}
	if _, _, err := nkeys.DecodeSeed([]byte(thirdB)); err == nil {
		t.Fatal("this module's nkeys reads the third-letter-B spelling; the row below no longer needs nkeys v0.4's reading")
	}
	rows := []struct {
		name string
		text string
		want bool
	}{
		{"the seed", seed, true},
		{"in a file path", "/tmp/example/" + seed, true},
		{"in a URL's path", "https://example.invalid/" + seed + "/x", true},
		{"in a URL's query", "https://example.invalid/?k=" + seed, true},
		{"in a URL's userinfo", "https://" + seed + "@example.invalid/", true},
		{"percent-encoded", "https://example.invalid/" + percentEncoded(seed), true},
		{"partly percent-encoded, beside a percent that encodes nothing", "%zz/" + seed[:10] + percentEncoded(seed[10:]), true},
		{"percent-encoded twice", "https://example.invalid/" + encoded(2), true},
		{"percent-encoded three times", "https://example.invalid/" + encoded(3), true},
		// HoldsSeed decodes at most three times, a documented limit.
		{"percent-encoded four times, past the decoding depth", "https://example.invalid/" + encoded(4), false},
		{"a spelling nkeys v0.4 reads, its third letter B", thirdB, true},
		{"its third letter E, which no nkeys reads", thirdE, false},
		{"inside a longer run of base32 letters", "AB" + seed + "CD", true},
		{"in an error message", "failed to get shared config profile, " + seed, true},
		{"lowercase", strings.ToLower(seed), true},
		{"mixed case", seed[:20] + strings.ToLower(seed[20:]), true},
		{"lowercase, percent-encoded", "https://example.invalid/" + percentEncoded(strings.ToLower(seed)), true},
		{"padded with = to a multiple of eight", seed + "======", true},
		{"another spelling of its last character, which nkeys v0.4 reads", strings.TrimSuffix(seed, "Y") + "Z", true},
		{"a line break inside, which nkeys v0.4 reads", seed[:k] + "\n" + seed[k:], true},
		{"CRLF inside, which nkeys v0.4 reads", seed[:k] + "\r\n" + seed[k:], true},
		{"wrapped every 16 characters", group("\n", 16), true},
		{"a trailing line break", seed + "\n", true},
		{"grouped by spaces", group(" ", 4), true},
		{"a tab inside", seed[:k] + "\t" + seed[k:], true},
		{"grouped by hyphens", group("-", 4), true},
		{"a proxy host:port, inside a longer base32 label", "AB" + seed + "CD.example.test:1055", true},
		{"a proxy host:port, lowercase", strings.ToLower(seed) + ".example.test:1055", true},
		{"a proxy host:port, percent-encoded", percentEncoded(seed) + ".example.test:1055", true},
		{"a proxy host:port, split across DNS labels", seed[:k] + "." + seed[k:] + ":1055", true},
		{"a proxy host:port, split by a hyphen", seed[:k] + "-" + seed[k:] + ".example.test:1055", true},
		{"a proxy host:port, split by an underscore", seed[:k] + "_" + seed[k:] + ".example.test:1055", true},
		{"a proxy host:port, split across DNS labels, lowercase", strings.ToLower(seed[:k]+"."+seed[k:]) + ":1055", true},
		// The README seed's bytes behind a seed's prefix of the account type, with a valid checksum.
		{"an account seed", "SAAKYRHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD443AI", true},
		{"truncated", seed[:57], false},
		{"one character changed", seed[:5] + "A" + seed[6:], false},
		// The same 32 bytes behind the prefix bytes (0, 0), with a valid checksum: no seed.
		{"a seed's bytes behind another prefix byte", "AAAKYRHVIOREXV7EUZTBHUHL7NUMHPMAS7QMDU3GTIUWEI5LDNOXD43I5I", false},
		{"a public key", publicKey, false},
		{"a region", "us-east-1", false},
		{"empty", "", false},
		{"a long base32 run that is no seed", strings.Repeat("SUAKYRHV", 20), false},
		{"a clean proxy host:port split across DNS labels", "abcdefgh.ijklmnop.example.test:1055", false},
		{"a clean proxy host:port split by hyphens and underscores", "socks-proxy_east-1.example.test:1055", false},
		{"a clean sentence", "failed to get shared config profile, example; set AWS_PROFILE", false},
		// Post-quantum seeds, nkeys v0.5.1's own vectors (testvectors/nkeys_pq_vectors.json).
		{"a post-quantum user seed", pqUserSeed, true},
		{"a post-quantum operator seed", "SOPQ5ADAMFRGGZDFMZTWQ2LKNNWG23TPOBYXE43UOV3HO6DZPJ5XY7L6P4X2W", true},
		{"a post-quantum curve seed", "SXPQWAEAQGBIHBEFQ2DYRCMKROGI3DUPSCIZFE4USWLJPGEZTKNZZHM6T6A26", true},
		{"a post-quantum seed in an error message", "failed to get shared config profile, " + pqUserSeed, true},
		{"a post-quantum seed, lowercase", strings.ToLower(pqUserSeed), true},
		{"a post-quantum seed, percent-encoded", "https://example.invalid/" + percentEncoded(pqUserSeed), true},
		{"a post-quantum proxy host:port, split across DNS labels", pqUserSeed[:30] + "." + pqUserSeed[30:] + ":1055", true},
		{"a post-quantum seed inside a longer run of base32 letters", "AB" + pqUserSeed + "CD", true},
		{"a post-quantum seed with its unused last bit set, which no nkeys reads", strings.TrimSuffix(pqUserSeed, "2") + "3", false},
		{"a post-quantum seed with reserved header bits set", "SUPQ2AIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAABLBK", false},
		{"a post-quantum seed truncated", pqUserSeed[:60], false},
		{"a post-quantum seed with one character changed", pqUserSeed[:10] + "A" + pqUserSeed[11:], false},
		{"a post-quantum public key", "UPQ2AFJB57GGNOLTGJMQYZHRMCD3JGIRRFBHMSRHJM3EQHVY4EYXQATD5DKOHI35FJPR5H", false},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			if got := natscred.HoldsSeed(row.text); got != row.want {
				t.Fatalf("HoldsSeed = %v, want %v", got, row.want)
			}
		})
	}
	// Seeds of every type nkeys knows, as nkeys.DecodeSeed takes them, 100 of each, and
	// post-quantum seeds of every type and algorithm nkeys v0.5.1 makes, 10 of each: ML-DSA-44, -65
	// and -87 for each of the five signing types, and X-Wing ML-DSA-44 for a curve key, 16 in all.
	// So the window checks' own letter and checksum tests are shown to keep every seed nkeys reads.
	type generator struct {
		name   string
		create func() (nkeys.KeyPair, error)
		count  int
	}
	generators := []generator{
		{"operator", nkeys.CreateOperator, 100}, {"server", nkeys.CreateServer, 100},
		{"cluster", nkeys.CreateCluster, 100}, {"account", nkeys.CreateAccount, 100},
		{"user", nkeys.CreateUser, 100}, {"curve", nkeys.CreateCurveKeys, 100},
	}
	for _, signer := range []struct {
		name   string
		prefix nkeys.PrefixByte
	}{
		{"operator", nkeys.PrefixByteOperator}, {"server", nkeys.PrefixByteServer},
		{"cluster", nkeys.PrefixByteCluster}, {"account", nkeys.PrefixByteAccount},
		{"user", nkeys.PrefixByteUser},
	} {
		for _, alg := range []nkeys.Alg{nkeys.AlgMLDSA44, nkeys.AlgMLDSA65, nkeys.AlgMLDSA87} {
			prefix := signer.prefix
			generators = append(generators, generator{alg.String() + " " + signer.name,
				func() (nkeys.KeyPair, error) { return nkeys.CreatePairWithAlg(prefix, alg) }, 10})
		}
	}
	generators = append(generators, generator{"X-Wing ML-DSA-44 curve",
		func() (nkeys.KeyPair, error) {
			return nkeys.CreatePairWithAlg(nkeys.PrefixByteCurve, nkeys.AlgXWingMLDSA44)
		}, 10})
	if len(generators) != 6+16 {
		t.Fatalf("%d generators, want the 6 classical types and the 16 post-quantum combinations", len(generators))
	}
	for _, g := range generators {
		t.Run("generated "+g.name+" seeds", func(t *testing.T) {
			for range g.count {
				kp, err := g.create()
				if err != nil {
					t.Fatalf("create %s: %v", g.name, err)
				}
				generated, err := kp.Seed()
				if err != nil {
					t.Fatalf("%s seed: %v", g.name, err)
				}
				if !natscred.HoldsSeed("value " + string(generated) + " end") {
					t.Fatalf("a generated %s seed is not found", g.name)
				}
			}
		})
	}

	// A seed whose last letter falls just before, at or just after the point where HoldsSeed's run
	// buffer, twice a post-quantum seed's length, moves its last letters to its start, after a run
	// of base32 letters that holds no seed; and the same run with the seed's last letter replaced by
	// a byte that ends the run, which holds none.
	for _, value := range []string{seed, pqUserSeed} {
		for end := 2*61 - 2; end <= 2*61+3; end++ {
			text := strings.Repeat("A", end-len(value)) + value
			if !natscred.HoldsSeed(text) {
				t.Errorf("a %d-letter seed ending at letter %d of its run is not found", len(value), end)
			}
			if natscred.HoldsSeed(text[:len(text)-1] + "#") {
				t.Errorf("the run with the %d-letter seed's last letter replaced is found (ending at %d)", len(value), end)
			}
		}
	}
}

// pqUserSeed is nkeys v0.5.1's ML-DSA-44 user seed vector (README.md line 91,
// testvectors/nkeys_pq_vectors.json ml-dsa-44-user).
const pqUserSeed = "SUPQ2ABAEERCGJBFEYTSQKJKFMWC2LRPGAYTEMZUGU3DOOBZHI5TYPJ6H6KR2"

// nkeysV04Seed reads text as nkeys v0.4.16's DecodeSeed does (strkey.go:133-192): base32 with no
// padding, which skips line breaks and ignores the unused bits of the last letter, a CRC-16/XMODEM
// little-endian over the last two bytes, the seed prefix in the first byte's top five bits, and a
// public prefix in the next eight bits with their low three masked away, then 32 bytes of seed.
func nkeysV04Seed(text string) (nkeys.PrefixByte, [32]byte, bool) {
	var seed [32]byte
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(text)
	if err != nil || len(raw) != 36 || crc16(raw[:34]) != uint16(raw[34])|uint16(raw[35])<<8 {
		return 0, seed, false
	}
	prefix := nkeys.PrefixByte((raw[0]&7)<<5 | (raw[1]&248)>>3)
	if nkeys.PrefixByte(raw[0]&248) != nkeys.PrefixByteSeed || !slices.Contains([]nkeys.PrefixByte{
		nkeys.PrefixByteOperator, nkeys.PrefixByteServer, nkeys.PrefixByteCluster,
		nkeys.PrefixByteAccount, nkeys.PrefixByteUser, nkeys.PrefixByteCurve,
	}, prefix) {
		return 0, seed, false
	}
	copy(seed[:], raw[2:34])
	return prefix, seed, true
}

// seedBytes is the 32 seed bytes of a canonical seed, as this module's nkeys decodes them.
func seedBytes(t *testing.T, seed string) [32]byte {
	t.Helper()
	_, raw, err := nkeys.DecodeSeed([]byte(seed))
	if err != nil || len(raw) != 32 {
		t.Fatalf("decode %s: %v", seed, err)
	}
	return [32]byte(raw)
}

// crc16 is the CRC-16/XMODEM nkeys appends to a key's bytes.
func crc16(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// respelled is seed with its third letter set to letter and its checksum recomputed.
func respelled(t *testing.T, seed string, letter byte) string {
	t.Helper()
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding)
	raw, err := b32.DecodeString(seed)
	if err != nil || len(raw) != 36 {
		t.Fatalf("decode %d bytes: %v", len(raw), err)
	}
	// The third letter is the second byte's bits 5 to 1.
	value := byte(strings.IndexByte("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", letter))
	raw[1] = raw[1]&^0x3e | value<<1
	// CRC-16/XMODEM over all but the last two bytes, which hold it little-endian, as nkeys writes.
	var crc uint16
	for _, b := range raw[:34] {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	raw[34], raw[35] = byte(crc), byte(crc>>8)
	return b32.EncodeToString(raw)
}

// fill is unit repeated to n bytes.
func fill(unit string, n int) string { return strings.Repeat(unit, n/len(unit)+1)[:n] }

// costInputs are values of size bytes that once cost HoldsSeed the most: a '%' nested size/2
// times, base32 joined by dashes that starts like a seed, the densest windows that start like one
// (every third letter), those windows again beside nested '%' so every decoding rescans them, and
// ordinary text.
func costInputs(size int) []struct{ name, text string } {
	return []struct{ name, text string }{
		{"a percent sign nested half the value's length times", "%" + fill("25", size-1)},
		{"dash-joined base32 that starts like a seed", fill("s-u-", size)},
		{"a window that starts like a seed every third letter", fill("s-u-a-", size)},
		{"those windows beside nested percent signs", fill("SUA", size/2) + "%" + fill("25", size/2-1)},
		{"a window that starts like a post-quantum seed every sixth letter", fill("SUPQ2A", size)},
		{"ordinary text", fill("the quick brown fox jumps over the lazy dog, so it was said. ", size)},
	}
}

// The growth TestHoldsSeedCostIsLinear reads, as pmdoc's timed row reads its own
// (timed_row_test.go): each input at costLarge bytes and at costLarge/costScale, the small one
// costScale times, each side costSamples times, the least of each side its work (cputest.Growth).
// costBound is three times the growth of a linear cost.
const (
	costScale   = 16
	costBound   = 3 * costScale
	costSamples = 3
	costLarge   = 1 << 20
)

// HoldsSeed's cost is linear in its input: the work of an input at 16 times the length grows about
// 16 times, under costBound, where a quadratic cost grows about 256 times (the recursive decoding
// this replaced took 8.9 s at 32 KiB, and 51 s under the race detector, four times as long per
// doubling). The work is the CPU time of the thread HoldsSeed runs on (cputest.Growth), which
// leaves out every moment a busy runner keeps that thread off a core, and the bound is a ratio of
// two measures of one machine, so a constant factor that slows every step cancels. A bound on one
// read's wall time measured the runner instead: under the race detector, beside this package's
// other parallel rows, on an arm64 runner at load 46, the 1 MiB read of the windows beside nested
// percent signs passed a 10 s bound (run 50154658680), linear as it is. The full input is 1 MiB,
// not less: a cost that rescans from each 16 KiB offset grew only 32.5 times at 256 KiB on the
// nested percent signs, under the bound, and at 1 MiB grew more than 48 times on every input. The
// measures run on a goroutine the row waits for with testwait.Receive, whose one bound is the test
// binary's deadline less its margin, so a quadratic cost, which would take hours at 1 MiB, fails
// by this row's name rather than at the package's timeout.
func TestHoldsSeedCostIsLinear(t *testing.T) {
	t.Parallel()
	small, large := costInputs(costLarge/costScale), costInputs(costLarge)
	for i := range small {
		t.Run(small[i].name, func(t *testing.T) {
			t.Parallel()
			type cost struct {
				found                bool
				growth               float64
				smallWork, largeWork time.Duration
			}
			measured := make(chan cost, 1)
			go func() {
				found := natscred.HoldsSeed(small[i].text) || natscred.HoldsSeed(large[i].text)
				growth, smallWork, largeWork := cputest.Growth(costSamples, costScale,
					cputest.Again(func() { natscred.HoldsSeed(small[i].text) }),
					cputest.Again(func() { natscred.HoldsSeed(large[i].text) }))
				measured <- cost{found, growth, smallWork, largeWork}
			}()
			got := testwait.Receive(t, fmt.Sprintf("HoldsSeed's CPU time on %d and %d bytes", len(small[i].text), len(large[i].text)), measured)
			if got.found {
				t.Fatalf("HoldsSeed found a seed in a value of %d or %d bytes that holds none", len(small[i].text), len(large[i].text))
			}
			t.Logf("%d bytes %d times %v, %d bytes once %v: %.1f times, at most %d",
				len(small[i].text), costScale, got.smallWork, len(large[i].text), got.largeWork, got.growth, costBound)
			if got.growth >= costBound {
				t.Fatalf("HoldsSeed's work grew %.1f times, from %v for %d reads of %d bytes to %v for one read of %d, want less than %d times: a linear cost grows about %d times, a quadratic one %d",
					got.growth, got.smallWork, costScale, len(small[i].text), got.largeWork, len(large[i].text), costBound, costScale, costScale*costScale)
			}
		})
	}
}
