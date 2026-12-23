package natscred

import (
	"strings"

	"github.com/nats-io/nkeys"
)

// seedTextLength is an nkey seed's length as nkeys spells it: two prefix bytes, the 32-byte
// ed25519 seed and a CRC-16 checksum, 36 bytes, as unpadded base32.
const seedTextLength = 58

// pqSeedTextLength is a post-quantum nkey seed's length as nkeys v0.5 spells it: four header
// bytes, the 32-byte seed and a CRC-16 checksum, 38 bytes, as unpadded base32 (nkeys v0.5.1
// strkey.go:448, maxEncodedSeedLen).
const pqSeedTextLength = 61

// maxPercentDecodes is how many times HoldsSeed percent-decodes a text: a seed encoded once,
// twice or three times is found, as a URL nested in a URL or a configuration value encodes it, and
// one encoded more often is not.
const maxPercentDecodes = 3

// HoldsSeed reports whether text holds an nkey seed of any type nkeys knows, operator, server,
// cluster, account, user or curve, classical or post-quantum, in any spelling a reader or a decoder
// takes for it. A reader linking nkeys before v0.5, as nats-server 2.15.3 and earlier do, takes
// more spellings of one classical seed than nkeys v0.5.1, this module's, which reads only the
// canonical one, so HoldsSeed decides a classical seed by nkeys v0.4's reading (windowIsSeed); a
// post-quantum seed, which only nkeys v0.5 and later read, by nkeys v0.5.1's (windowIsPQSeed). It
// reads text as runs of base32 letters in either case, in which '.', '-', '_' and whitespace
// continue the run and are dropped from it: so a seed split across DNS labels or grouped by a
// separator is found, and so is one wrapped across lines, which nkeys v0.4 reads. It slides a
// window of each seed length across every run, so a seed inside a longer value or a longer run is
// found, and a padded one too. It reads text again percent-decoded, up to maxPercentDecodes times,
// stopping at a decoding that changes nothing. A window counts only if it is a seed: a seed's
// prefix byte, one of the six types and a matching CRC-16 checksum, which random base32 has about
// one chance in 10^8 of meeting per window, so a value that holds no seed is not taken for one.
//
// Its cost is linear in len(text): at most maxPercentDecodes+1 scans and maxPercentDecodes decoded
// copies, each scan doing constant work per byte and, at most once every three letters (a
// classical window must start 'S', a type letter, then 'A' to 'D'; a post-quantum one 'S', a type
// letter, 'P', 'Q'), a checksum over the window's letters. Every scan reads the whole text, so a
// value whose seed-like windows each decoding rescans costs four scans' worth of checksums.
//
// It is a pure function: no state, no logging, and no allocation but one decoded copy per decoding
// of a text that percent-encodes something, and nkeys' own decode of a post-quantum window whose
// checksum holds. It answers only true or false and never returns or formats text, so a caller
// refuses naming where the text came from, never the text.
func HoldsSeed(text string) bool {
	var work uint64
	return holdsSeed(text, &work)
}

// holdsSeed is HoldsSeed, adding to *work the steps of its scans (seedInRuns), their checksums
// (checksumHolds) and its decodings (percentDecoded), so that a test can bound the growth of that
// count with the input's length (TestHoldsSeedCostIsLinear), which no machine's speed or load
// changes.
func holdsSeed(text string, work *uint64) bool {
	for decodes := 0; ; decodes++ {
		if seedInRuns(text, work) {
			return true
		}
		if decodes == maxPercentDecodes {
			return false
		}
		decoded, changed := percentDecoded(text, work)
		if !changed {
			return false
		}
		text = decoded
	}
}

// seedInRuns reports whether a window of seedTextLength or pqSeedTextLength letters of a base32 run
// of text, read as HoldsSeed says, is an nkey seed, adding to *work one for each pass of its loop,
// each of which reads one byte, and the steps of its checksums.
func seedInRuns(text string, work *uint64) bool {
	// The run's letters, uppercase, the last pqSeedTextLength of them ending at n. When it fills,
	// the last pqSeedTextLength-1 move to its start, so each letter is copied at most once more.
	var run [2 * pqSeedTextLength]byte
	var read uint64
	n := 0
	found := false
	for i := 0; i < len(text) && !found; i++ {
		read++
		c := text[i]
		switch {
		case 'a' <= c && c <= 'z':
			c -= 'a' - 'A'
			fallthrough
		case 'A' <= c && c <= 'Z', '2' <= c && c <= '7':
			if n == len(run) {
				n = copy(run[:], run[n-pqSeedTextLength+1:])
			}
			run[n] = c
			n++
			found = n >= seedTextLength && run[n-seedTextLength] == 'S' &&
				windowIsSeed(run[n-seedTextLength:n], work) ||
				n >= pqSeedTextLength && run[n-pqSeedTextLength] == 'S' &&
					windowIsPQSeed(run[n-pqSeedTextLength:n], work)
		case c == '.', c == '-', c == '_', c == ' ', c == '\t', c == '\r', c == '\n':
			// The run continues across it, and it is not one of the run's letters.
		default:
			n = 0
		}
	}
	clear(run[:])
	*work += read
	return found
}

// windowIsSeed reports whether window, seedTextLength uppercase base32 letters, spells an nkey
// seed as nkeys v0.4's DecodeSeed reads one (v0.4.16 strkey.go:133-192): the base32 decoding of
// the window, whose last two bits it ignores, is a seed's prefix byte, a public prefix byte and 32
// bytes, and its last two bytes are the CRC-16 of the bytes before them. It decides from the letters
// themselves, without decoding the window or allocating. Its first three letters: nkeys v0.4 reads
// a seed's first byte's top five bits as the seed prefix ('S'), its next five as the type ('O',
// 'N', 'C', 'A', 'U' or 'X'), and requires the three after them to be zero, since every type's
// prefix byte is a multiple of eight (v0.4.15 strkey.go:26-48, 172-188), so the third letter is 'A'
// to 'D'; the two bits after those it masks away. Then its checksum over the 34 bytes before it.
// nkeys v0.5.1 also requires those two masked bits and the last two bits to be zero (strkey.go
// decode and decodeSeedRaw), so it refuses a third letter 'B' to 'D' and a last letter other than
// the canonical one, which nkeys v0.4 reads as the same seed: windowIsSeed does not ask it.
func windowIsSeed(window []byte, work *uint64) bool {
	if window[0] != 'S' || strings.IndexByte("ONCAUX", window[1]) < 0 ||
		window[2] < 'A' || window[2] > 'D' {
		return false
	}
	return checksumHolds(window, 34*8, work)
}

// windowIsPQSeed reports whether window, pqSeedTextLength uppercase base32 letters, spells a
// post-quantum nkey seed as nkeys v0.5.1's DecodeSeedWithAlg reads one (strkey.go decodeSeedRaw):
// the seed prefix ('S'), the type ('O', 'N', 'C', 'A', 'U' or 'X'), then the header's 'P', 'Q',
// the algorithm's letter and an 'A' its zero bits spell, and the checksum over the 36 bytes before
// it. Only a window that meets those is decoded by nkeys, which also holds the algorithm to one
// its type may take; nkeys v0.5 is the oldest reader of such a seed, and it reads only the
// canonical spelling.
func windowIsPQSeed(window []byte, work *uint64) bool {
	if window[0] != 'S' || strings.IndexByte("ONCAUX", window[1]) < 0 ||
		window[2] != 'P' || window[3] != 'Q' || window[5] != 'A' || !checksumHolds(window, 36*8, work) {
		return false
	}
	_, alg, seed, err := nkeys.DecodeSeedWithAlg(window)
	clear(seed)
	return err == nil && alg.IsPostQuantum()
}

// crcTable is the CRC-16/XMODEM of each five-bit value, the first 32 entries of nkeys' crc16tab
// (crc16.go:18-22).
var crcTable = [32]uint16{
	0x0000, 0x1021, 0x2042, 0x3063, 0x4084, 0x50a5, 0x60c6, 0x70e7,
	0x8108, 0x9129, 0xa14a, 0xb16b, 0xc18c, 0xd1ad, 0xe1ce, 0xf1ef,
	0x1231, 0x0210, 0x3273, 0x2252, 0x52b5, 0x4294, 0x72f7, 0x62d6,
	0x9339, 0x8318, 0xb37b, 0xa35a, 0xd3bd, 0xc39c, 0xf3ff, 0xe3de,
}

// checksumHolds reports whether the CRC-16/XMODEM of window's first checked bits, as base32 spells
// them, five bits a letter, most significant first, equals the 16 bits after them read as nkeys
// writes it, little-endian (nkeys v0.4.15 strkey.go:132-152). It reads the letters themselves,
// without decoding the window or allocating, and adds to *work one for each step of its loops:
// each whole letter it reads, and each bit it reads alone.
func checksumHolds(window []byte, checked int, work *uint64) bool {
	var crc uint16
	var read uint64
	full := checked / 5
	for _, c := range window[:full] {
		read++
		crc = crc<<5 ^ crcTable[crc>>11^uint16(base32Value(c))]
	}
	for bit := full * 5; bit < checked; bit++ {
		read++
		crc = crc<<1 ^ 0x1021*(crc>>15^bitAt(window, bit))
	}
	var stored uint16
	for bit := checked; bit < checked+16; bit++ {
		read++
		stored = stored<<1 | bitAt(window, bit)
	}
	*work += read
	return crc == stored>>8|stored<<8
}

// bitAt is bit i of window as base32 spells it, five bits a letter, most significant first.
func bitAt(window []byte, i int) uint16 {
	return uint16(base32Value(window[i/5]) >> (4 - i%5) & 1)
}

// base32Value is the five-bit value of an uppercase base32 letter.
func base32Value(c byte) byte {
	if c < 'A' {
		return c - '2' + 26
	}
	return c - 'A'
}

// percentDecoded decodes each %XX in text, keeping every other byte, a % that encodes nothing
// included, and reports whether it decoded any. It copies text only when it does. It adds to
// *work one for each step of its loops: each position its search for the first %XX looks at, and
// each pass of its copy loop, which reads one byte or one %XX.
func percentDecoded(text string, work *uint64) (string, bool) {
	var read uint64
	first := -1
	for i := 0; i+2 < len(text); i++ {
		read++
		if _, ok := unhex(text[i+1], text[i+2]); ok && text[i] == '%' {
			first = i
			break
		}
	}
	if first < 0 {
		*work += read
		return text, false
	}
	var b strings.Builder
	b.Grow(len(text))
	b.WriteString(text[:first])
	for i := first; i < len(text); i++ {
		read++
		if text[i] == '%' && i+2 < len(text) {
			if v, ok := unhex(text[i+1], text[i+2]); ok {
				b.WriteByte(v)
				i += 2
				continue
			}
		}
		b.WriteByte(text[i])
	}
	*work += read
	return b.String(), true
}

// unhex is the byte two hex digits spell, and whether they are hex digits.
func unhex(hi, lo byte) (byte, bool) {
	h, okH := hexDigit(hi)
	l, okL := hexDigit(lo)
	return h<<4 | l, okH && okL
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
