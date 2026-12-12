package plain

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// HeadBytes keeps a text at or under the limit whole and uncut, and cuts a longer one to at most
// the limit, before the character the limit lands in: a multibyte character across the cut is
// left out whole, whichever of its bytes the limit lands on, so the head is valid UTF-8.
//
// The negative control is the cut made at the limit itself, which splits the character.
func TestHeadBytesCutsBeforeTheCharacterTheLimitLandsIn(t *testing.T) {
	for _, value := range []string{"", "abc", "aé", "a€"} {
		if got, cut := HeadBytes(value, 4); got != value || cut {
			t.Errorf("HeadBytes(%q, 4) = %q, %v; want it whole and uncut", value, got, cut)
		}
	}
	const limit = 8
	for _, character := range []string{"é", "€", "😀"} {
		for into := 1; into < len(character); into++ {
			t.Run(character+" cut after byte "+strconv.Itoa(into), func(t *testing.T) {
				head := strings.Repeat("a", limit-into)
				got, cut := HeadBytes(head+character+"b", limit)
				if got != head || !cut || !utf8.ValidString(got) {
					t.Fatalf("HeadBytes = %q, %v; want %q, cut", got, cut, head)
				}
			})
		}
	}
	if got, cut := HeadBytes("abcdefghij", limit); got != "abcdefgh" || !cut {
		t.Errorf("HeadBytes(%q, %d) = %q, %v; want its first %d bytes, cut", "abcdefghij", limit, got, cut, limit)
	}
}

// HeadUnits16 keeps a text at or under the limit in UTF-16 code units whole and uncut, and cuts a
// longer one before the character the limit lands in: a character whose UTF-16 form is a
// surrogate pair is left out whole where it would straddle the limit and kept where it ends at
// it, and a byte that is not valid UTF-8 counts as the one unit of U+FFFD.
func TestHeadUnits16CutsBeforeTheCharacterTheUnitLimitLandsIn(t *testing.T) {
	const limit = 4
	for _, test := range []struct {
		name, value, head string
		cut               bool
	}{
		{"within the limit in bytes", "abc", "abc", false},
		{"within the limit in units, past it in bytes", "aé€", "aé€", false},
		{"at the limit in units, past it in bytes", "€€€€", "€€€€", false},
		{"a surrogate pair across the limit", strings.Repeat("a", 3) + "😀", "aaa", true},
		{"a surrogate pair ending at the limit", "aa😀b", "aa😀", true},
		{"past the limit in ASCII", "abcdef", "abcd", true},
		{"bytes that are not UTF-8", "\xe9\xe9\xe9\xe9b", "\xe9\xe9\xe9\xe9", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, cut := HeadUnits16(test.value, limit); got != test.head || cut != test.cut {
				t.Fatalf("HeadUnits16(%q, %d) = %q, %v; want %q, %v", test.value, limit, got, cut, test.head, test.cut)
			}
		})
	}
}
