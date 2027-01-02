package dispatchref

import (
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

// RuneUnits16 is the number of UTF-16 units r takes: 2 past the Basic Multilingual Plane, else 1.
func RuneUnits16(r rune) int {
	if r > 0xFFFF {
		return 2
	}
	return 1
}

// Units16 is the length of value in UTF-16 units, the length a web page gives the string.
func Units16(value string) int {
	units := 0
	for _, r := range value {
		units += RuneUnits16(r)
	}
	return units
}

// RunesUnits16 is the length of runes in UTF-16 units.
func RunesUnits16(runes []rune) int {
	units := 0
	for _, r := range runes {
		units += RuneUnits16(r)
	}
	return units
}

// Encode16 is value in UTF-16 units.
func Encode16(value string) []uint16 {
	units := make([]uint16, 0, Units16(value))
	for _, r := range value {
		units = utf16.AppendRune(units, r)
	}
	return units
}

// Decode16 is the string that units, UTF-16 units, spell.
func Decode16(units []uint16) string {
	return string(utf16.Decode(units))
}

// HeadUnits16 is value cut to at most limit UTF-16 units without breaking a character, and whether
// it cut any of value.
func HeadUnits16(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	offset, _ := DisplayByte16(value, limit)
	return value[:offset], offset < len(value)
}

// DisplayByte16 is the byte offset in value of UTF-16 unit at, or of the character at lands inside
// of, with inside true in that case. An at past the end of value is its length.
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

// WriteByte16 is the byte offset in body of UTF-16 unit offset, an error where offset is negative,
// inside a character or past the end of body.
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

// WriteOffset16 is the UTF-16 unit offset in body of byte offset byteOffset, an error where
// byteOffset is outside body or inside a character.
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
