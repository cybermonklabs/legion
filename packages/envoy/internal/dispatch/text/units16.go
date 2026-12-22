package text

import (
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

// The server stores a text as UTF-8 and counts it as a JavaScript string and Yjs count it, in
// UTF-16 code units. This file is the one rule between the two counts, which every Dispatch
// package calls rather than counting again:
//
//   - a character above U+FFFF takes two units, the surrogate pair its UTF-16 form is, and any
//     other character one (RuneUnits16);
//   - a byte that is not valid UTF-8 reads as U+FFFD, one unit, as ranging over a string and
//     []rune decode it and as the JSON encoder writes it, so a decoded rune is never a surrogate
//     and never above U+10FFFF.
//
// A position counted in units has two meanings, and each has its own function:
//
//   - a display position, where a reader is shown text (DisplayByte16), clamps: a position at or
//     below 0 is the text's start, one at or past its last unit is its end, and one between the two
//     units of a surrogate pair answers that character's start and says it fell inside;
//   - a write range, where a caller's offsets say what to change (WriteByte16 and WriteOffset16),
//     refuses: a negative offset, one past the end and one inside a character are errors, since
//     the blocks routes and the dashboard editor count a block's offsets in units and must name
//     the same characters on both sides.

// RuneUnits16 is how many UTF-16 units r takes: two above U+FFFF, one for any other rune, U+FFFD
// that stands for each invalid byte included. It counts as ygo counts a text's length.
func RuneUnits16(r rune) int {
	if r > 0xFFFF {
		return 2
	}
	return 1
}

// Units16 is how many UTF-16 units value takes, the length of utf16.Encode([]rune(value)),
// counted without building either slice. It runs on every text a walk passes and on every bound a
// route holds a text to, so it allocates nothing.
func Units16(value string) int {
	units := 0
	for _, r := range value {
		units += RuneUnits16(r)
	}
	return units
}

// RunesUnits16 is how many UTF-16 units runes take, each counted as RuneUnits16 counts it.
func RunesUnits16(runes []rune) int {
	units := 0
	for _, r := range runes {
		units += RuneUnits16(r)
	}
	return units
}

// Encode16 is value as UTF-16 code units, what utf16.Encode([]rune(value)) answers, built in one
// slice of the length Units16 counts rather than through a slice of runes.
func Encode16(value string) []uint16 {
	units := make([]uint16, 0, Units16(value))
	for _, r := range value {
		units = utf16.AppendRune(units, r)
	}
	return units
}

// HeadUnits16 returns value cut to at most limit UTF-16 code units at a whole character, and
// whether it cut. A value at or under the limit is returned unchanged and uncut; a longer one
// ends before the character the limit lands in, so a character whose UTF-16 form is a surrogate
// pair is kept whole or left out whole, and the answer is never more than limit units. A byte
// that is not valid UTF-8 reads as U+FFFD, one unit, as the JSON encoder writes it. HeadBytes
// bounds a text in bytes; this bounds it in UTF-16 code units, how the server counts a text. A
// combining sequence can still be cut in two. The cut is the display position limit
// (DisplayByte16), which falls before a character it would split, so one rule decides both.
func HeadUnits16(value string, limit int) (string, bool) {
	// A character never takes more UTF-16 units than UTF-8 bytes, so a value within limit in
	// bytes is within it in units.
	if len(value) <= limit {
		return value, false
	}
	offset, _ := DisplayByte16(value, limit)
	return value[:offset], offset < len(value)
}

// DisplayByte16 is where the display position at, counted in UTF-16 units, falls in value, as a
// byte offset, and whether it falls inside a character: between the two units of one above
// U+FFFF, which is the surrogate pair a cut there would split, where the offset is that
// character's own start. It clamps: a position at or below 0 is 0, and one at or past value's last
// unit is len(value).
func DisplayByte16(value string, at int) (offset int, inside bool) {
	units := 0
	for index, r := range value {
		if units >= at {
			return index, false
		}
		width := RuneUnits16(r)
		if units+width > at {
			return index, true
		}
		units += width
	}
	return len(value), false
}

// WriteByte16 is offset, a write range's offset counted in UTF-16 units into body, as a byte
// offset. It refuses an offset that is negative, past body's last unit, or between the two units
// of a surrogate pair.
func WriteByte16(body string, offset int) (int, error) {
	if offset < 0 {
		return 0, fmt.Errorf("offset %d is outside the body", offset)
	}
	units := 0
	at := 0
	for units < offset && at < len(body) {
		r, size := utf8.DecodeRuneInString(body[at:])
		at += size
		units += RuneUnits16(r)
	}
	switch {
	case units > offset:
		return 0, fmt.Errorf("offset %d is inside a character", offset)
	case units < offset:
		return 0, fmt.Errorf("offset %d is outside the body of %d UTF-16 units", offset, units)
	}
	return at, nil
}

// WriteOffset16 is byteOffset, a write range's byte offset into body, as a count of UTF-16 units.
// It refuses a byte offset that is negative, past body's end, or inside a UTF-8 sequence.
func WriteOffset16(body string, byteOffset int) (int, error) {
	if byteOffset < 0 || byteOffset > len(body) {
		return 0, fmt.Errorf("byte offset %d is outside the body of %d bytes", byteOffset, len(body))
	}
	units := 0
	at := 0
	for at < byteOffset {
		r, size := utf8.DecodeRuneInString(body[at:])
		at += size
		units += RuneUnits16(r)
	}
	if at != byteOffset {
		return 0, fmt.Errorf("byte offset %d is inside a character", byteOffset)
	}
	return units, nil
}
