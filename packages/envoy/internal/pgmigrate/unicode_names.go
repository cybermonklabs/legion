package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
)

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
			case !unicodeEscapeCharacter(value):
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
		token.kind, token.end, token.identifier = sqlQuotedIdentifier, end, name
		if token.id != 0 {
			token.sourceEnd = end
		}
		folded = append(folded, token)
	}
	return folded, nil
}

func unicodeName(text string, token sqlToken) bool {
	return token.kind == sqlUnicodeEscape && text[token.start+2] == '"'
}

func unicodeEscapeCharacter(value string) bool {
	return len(value) == 1 && strings.IndexByte("0123456789abcdefABCDEF+'\" \t\n\r\f\v", value[0]) < 0
}

func unicodeNameError(text string, start, end int, why string) error {
	return fmt.Errorf("PostgreSQL's parser refuses the name %s: %s", text[start:end], why)
}

func decodeUnicodeName(name string, escape byte) (string, string) {
	const pairWhy = "it holds a UTF-16 surrogate outside a pair"
	var b strings.Builder
	var first rune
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
