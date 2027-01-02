package text

import (
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
)

func RuneUnits16(r rune) int {
	if r > 0xFFFF {
		return 2
	}
	return 1
}

func Units16(value string) int {
	units := 0
	for _, r := range value {
		units += RuneUnits16(r)
	}
	return units
}

func RunesUnits16(runes []rune) int {
	units := 0
	for _, r := range runes {
		units += RuneUnits16(r)
	}
	return units
}

func Encode16(value string) []uint16 {
	units := make([]uint16, 0, Units16(value))
	for _, r := range value {
		units = utf16.AppendRune(units, r)
	}
	return units
}

func Decode16(units []uint16) string {
	return string(utf16.Decode(units))
}

func HeadUnits16(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	offset, _ := DisplayByte16(value, limit)
	return value[:offset], offset < len(value)
}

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
