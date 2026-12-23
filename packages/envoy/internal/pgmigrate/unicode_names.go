package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
)

// unicodeNames is tokens, a text's significant tokens, with each U&"…" name, and the uescape '…'
// that may follow it, as one quoted identifier spanning both, whose identifier is the name
// PostgreSQL's parser reads (base_yylex and str_udeescape in parser.c): the doubled quotes the
// lexer joined, then each \XXXX and \+XXXXXX escape decoded, with the character uescape names in
// place of \, a UTF-16 surrogate pair joined into its character, and a doubled escape character
// one; the reader cuts it to 63 bytes as any quoted name. A name the parser refuses is an error: an
// escape of another shape, a code point of 0 or above U+10FFFF, a surrogate outside a pair, an
// escape character that is not one byte or is a hex digit, a +, a quote or a space, and a uescape
// not followed by one string constant. The reader decodes an escape character written as a plain
// or E'…' string holding no backslash, or a dollar quote, and refuses any other, which PostgreSQL
// may admit. Where no token is a U&"…" name, tokens come back as they are.
func unicodeNames(text string, tokens []sqlToken) ([]sqlToken, error) {
	if !slices.ContainsFunc(tokens, func(t sqlToken) bool { return unicodeName(text, t) }) {
		return tokens, nil
	}
	folded := make([]sqlToken, 0, len(tokens))
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if !unicodeName(text, token) {
			folded = append(folded, token)
			continue
		}
		escape, end := byte('\\'), token.end
		if wordAt(text, tokens, i+1) == "uescape" {
			if i+2 >= len(tokens) {
				return nil, unicodeNameError(text, token.start, tokens[i+1].end, "its uescape is followed by no string constant")
			}
			end = tokens[i+2].end
			value, ok := "", false
			if kind := tokens[i+2].kind; kind == sqlString || kind == sqlDollarString {
				value, ok = literalValue(text, tokens[i+2])
			}
			switch {
			case !ok:
				return nil, unicodeNameError(text, token.start, end, "its uescape is followed by no plain or E'…' string holding no backslash, nor a dollar quote")
			case len(value) != 1 || strings.IndexByte("0123456789abcdefABCDEF+'\" \t\n\r\f\v", value[0]) >= 0:
				return nil, unicodeNameError(text, token.start, end, "its uescape names no one byte other than a hex digit, a +, a quote or a space")
			}
			escape = value[0]
			i += 2
		}
		written := strings.ReplaceAll(text[token.start+3:token.end-1], `""`, `"`)
		name, why := decodeUnicodeName(written, escape)
		if why != "" {
			return nil, unicodeNameError(text, token.start, end, why)
		}
		folded = append(folded, sqlToken{kind: sqlQuotedIdentifier, start: token.start, end: end, identifier: name})
	}
	return folded, nil
}

// unicodeName says whether token is a U&"…" name: the lexer gives a U&'…' string the same kind.
func unicodeName(text string, token sqlToken) bool {
	return token.kind == sqlUnicodeEscape && text[token.start+2] == '"'
}

func unicodeNameError(text string, start, end int, why string) error {
	return fmt.Errorf("PostgreSQL's parser refuses the name %s: %s", text[start:end], why)
}

// decodeUnicodeName is name, a U&"…" name's text with its doubled quotes joined, with its escapes
// decoded as str_udeescape decodes them, or why PostgreSQL refuses it.
func decodeUnicodeName(name string, escape byte) (string, string) {
	const pairWhy = "it holds a UTF-16 surrogate outside a pair"
	var b strings.Builder
	var first rune // a first surrogate that waits for its second
	for i := 0; i < len(name); {
		if name[i] != escape {
			if first != 0 {
				return "", pairWhy
			}
			b.WriteByte(name[i])
			i++
			continue
		}
		var code rune
		switch {
		case i+1 < len(name) && name[i+1] == escape:
			if first != 0 {
				return "", pairWhy
			}
			b.WriteByte(escape)
			i += 2
			continue
		case hexDigits(name, i+1, 4):
			code = rune(hexValue(name[i+1 : i+5]))
			i += 5
		case i+1 < len(name) && name[i+1] == '+' && hexDigits(name, i+2, 6):
			code = rune(hexValue(name[i+2 : i+8]))
			i += 8
		default:
			return "", "it holds an escape other than " + string(escape) + "XXXX or " + string(escape) + "+XXXXXX"
		}
		second := 0xDC00 <= code && code <= 0xDFFF
		switch {
		case code == 0 || code > 0x10FFFF:
			return "", fmt.Sprintf("it escapes U+%04X, which is no Unicode code point PostgreSQL admits", code)
		case first != 0 && second:
			code = 0x10000 + (first-0xD800)<<10 + (code - 0xDC00)
			first = 0
		case first != 0, second:
			return "", pairWhy
		case 0xD800 <= code && code <= 0xDBFF:
			first = code
			continue
		}
		b.WriteRune(code)
	}
	if first != 0 {
		return "", pairWhy
	}
	return b.String(), ""
}

// hexDigits says whether s holds n hex digits from i.
func hexDigits(s string, i, n int) bool {
	if i+n > len(s) {
		return false
	}
	for k := i; k < i+n; k++ {
		if !isHexDigit(s[k]) {
			return false
		}
	}
	return true
}
