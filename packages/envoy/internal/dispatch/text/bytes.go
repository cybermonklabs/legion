package text

import (
	"unicode/utf16"
	"unicode/utf8"
)

// HeadBytes returns value cut to at most limit bytes at a whole character, and whether it cut. A
// value at or under the limit is returned unchanged and uncut; a longer one ends before the
// character the limit lands in, so a multibyte character across the cut is left out whole and
// the answer is never more than limit bytes. HeadRunes bounds a text in characters; this bounds
// it in bytes, for a store or a reader that counts bytes. A caller that marks a cut adds its own
// marker, in its own place, and reads the second answer to know whether to add it.
func HeadBytes(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut], true
}

// HeadUnits16 returns value cut to at most limit UTF-16 code units at a whole character, and
// whether it cut. A value at or under the limit is returned unchanged and uncut; a longer one
// ends before the character the limit lands in, so a character whose UTF-16 form is a surrogate
// pair is kept whole or left out whole, and the answer is never more than limit units. A byte
// that is not valid UTF-8 reads as U+FFFD, one unit, as the JSON encoder writes it. HeadBytes
// bounds a text in bytes; this bounds it in UTF-16 code units, how the server counts a text. A
// combining sequence can still be cut in two.
func HeadUnits16(value string, limit int) (string, bool) {
	// A character never takes more UTF-16 units than UTF-8 bytes, so a value within limit in
	// bytes is within it in units.
	if len(value) <= limit {
		return value, false
	}
	units := 0
	for index, r := range value {
		if units += utf16.RuneLen(r); units > limit {
			return value[:index], true
		}
	}
	return value, false
}
