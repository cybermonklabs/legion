package pmdoc

// literalEnd reports whether char is whitespace as JavaScript's `\s` is, which is what micromark
// reads as Unicode whitespace: the ASCII blanks, the Unicode space separators, the line and
// paragraph separators, and the byte-order mark. Go's unicode.IsSpace is not it - that one holds
// U+0085 and not U+FEFF - and both readings here have to be the browser's, character for
// character: it ends a literal URL (linkify) and separates words (fragment.go).
func literalEnd(char rune) bool {
	switch char {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return 0x2000 <= char && char <= 0x200a
}

func isASCIILetter(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
