package transform

import (
	"strings"
	"unicode/utf16"
)

func hexVal(c byte) (rune, bool) {
	switch {
	case c >= '0' && c <= '9':
		return rune(c - '0'), true
	case c >= 'a' && c <= 'f':
		return rune(c-'a') + 10, true
	case c >= 'A' && c <= 'F':
		return rune(c-'A') + 10, true
	default:
		return 0, false
	}
}

func decodeJSStringBody(body []byte, isTemplate bool) string {
	var b strings.Builder
	b.Grow(len(body))
	n := len(body)
	for i := 0; i < n; {
		c := body[i]
		if isTemplate && c == '\r' {
			b.WriteByte('\n')
			i++
			if i < n && body[i] == '\n' {
				i++
			}
			continue
		}
		if c != '\\' {
			b.WriteByte(c)
			i++
			continue
		}
		i++
		if i >= n {
			break
		}
		esc := body[i]
		i++
		switch esc {
		case '\n':
		case '\r':
			if i < n && body[i] == '\n' {
				i++
			}
		case 0xE2:
			if isLineSeparatorAt(body, i-1) {
				i += 2
			} else {
				b.WriteByte(esc)
			}
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'v':
			b.WriteByte('\v')
		case '0':
			if !isTemplate && i < n && body[i] >= '0' && body[i] <= '7' {
				var r rune
				r, i = legacyOctal(body, i, 0)
				b.WriteRune(r)
			} else {
				b.WriteByte(0)
			}
		case '1', '2', '3', '4', '5', '6', '7':
			if !isTemplate {
				var r rune
				r, i = legacyOctal(body, i, int(esc-'0'))
				b.WriteRune(r)
			} else {
				b.WriteByte(esc)
			}
		case 'x':
			if i+1 < n {
				h1, ok1 := hexVal(body[i])
				h2, ok2 := hexVal(body[i+1])
				if ok1 && ok2 {
					b.WriteRune(h1<<4 | h2)
					i += 2
					continue
				}
			}
			b.WriteByte('x')
		case 'u':
			if i < n && body[i] == '{' {
				j := i + 1
				var cp rune
				ok := false
				for j < n && body[j] != '}' {
					hv, hok := hexVal(body[j])
					if !hok {
						ok = false
						break
					}
					cp = cp<<4 | hv
					ok = true
					j++
				}
				if ok && j < n && body[j] == '}' {
					b.WriteRune(cp)
					i = j + 1
					continue
				}
			} else if i+3 < n {
				r1, ok1 := parseHex4(body[i : i+4])
				if ok1 {
					i += 4
					if r1 >= 0xD800 && r1 <= 0xDBFF && i+5 < n && body[i] == '\\' && body[i+1] == 'u' {
						if r2, ok2 := parseHex4(body[i+2 : i+6]); ok2 && r2 >= 0xDC00 && r2 <= 0xDFFF {
							b.WriteRune(utf16.DecodeRune(r1, r2))
							i += 6
							continue
						}
					}
					b.WriteRune(r1)
					continue
				}
			}
			b.WriteByte('u')
		default:
			b.WriteByte(esc)
		}
	}
	return b.String()
}

// legacyOctal reads the rest of a legacy octal escape whose digits so far have the value v: up to
// two more octal digits from body[i], while the value stays at most 255. It returns the escape's
// rune and the index after its last digit.
func legacyOctal(body []byte, i, v int) (rune, int) {
	for range 2 {
		if i >= len(body) || body[i] < '0' || body[i] > '7' {
			break
		}
		nv := v*8 + int(body[i]-'0')
		if nv > 255 {
			break
		}
		v = nv
		i++
	}
	return rune(v), i
}

func parseHex4(b []byte) (rune, bool) {
	var r rune
	for i := range 4 {
		h, ok := hexVal(b[i])
		if !ok {
			return 0, false
		}
		r = r<<4 | h
	}
	return r, true
}
