package excerpt

import "unicode"

func LiteralEnd(char rune) bool {
	switch char {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return 0x2000 <= char && char <= 0x200a
}

func DirectivePunctuation(char rune) bool {
	return unicode.IsPunct(char) || unicode.IsSymbol(char)
}
