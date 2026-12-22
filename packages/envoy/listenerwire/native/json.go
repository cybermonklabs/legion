package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// The JSON text every decoder of this package reads, and the JSON string every hand-written encoder
// writes: the twins of readNativeJson in packages/contracts' src/envoy-native-text.ts and of
// ECMAScript's JSON.stringify.

// notWrittenText is a decoder's refusal of text whose fields it read but which is not the text its
// encoder writes for them.
const notWrittenText = "not the one text of what it holds"

// CheckJSONText refuses JSON text that a TypeScript decoder reads as other text than
// encoding/json does: bytes that are not UTF-8, which encoding/json reads as U+FFFD, and a \u escape
// of a surrogate that is not one half of a pair, which encoding/json reads as U+FFFD where
// JSON.parse keeps the lone half, which the TypeScript twin refuses. A decoder runs it over the
// whole text before it reads a field, as the twin refuses such a string wherever it stands.
func CheckJSONText(raw []byte) error {
	if !utf8.Valid(raw) {
		return errors.New("not UTF-8")
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		unit, ok := escapedUnit(raw, i)
		switch {
		case !ok:
			// Another escape, a backslash among them, whose escaped byte the loop passes over; or a
			// malformed one, which the decoder refuses.
			i++
		case unit >= 0xd800 && unit <= 0xdbff:
			if low, ok := escapedUnit(raw, i+6); !ok || low < 0xdc00 || low > 0xdfff {
				return errors.New("an escaped lone surrogate")
			}
			i += 11
		case unit >= 0xdc00 && unit <= 0xdfff:
			return errors.New("an escaped lone surrogate")
		default:
			i += 5
		}
	}
	return nil
}

// escapedUnit is the UTF-16 code unit of the \uXXXX escape at raw[at:], and false when none stands
// there.
func escapedUnit(raw []byte, at int) (rune, bool) {
	if at+6 > len(raw) || raw[at] != '\\' || raw[at+1] != 'u' {
		return 0, false
	}
	var unit rune
	for _, c := range raw[at+2 : at+6] {
		switch {
		case '0' <= c && c <= '9':
			unit = unit<<4 | rune(c-'0')
		case 'a' <= c && c <= 'f':
			unit = unit<<4 | rune(c-'a'+10)
		case 'A' <= c && c <= 'F':
			unit = unit<<4 | rune(c-'A'+10)
		default:
			return 0, false
		}
	}
	return unit, true
}

// IsJSONNull reports whether raw is JSON null, which encoding/json decodes into a Go value as no
// change at all, where a TypeScript decoder reads it as no number, string or list.
func IsJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

// WholeNumber is the JSON number raw as a whole number from 0 to max. It is digits alone, as
// strconv.ParseUint reads them, so a sign, a fraction or an exponent is refused even where it
// names a whole number (-0, 1.0, 1e3), as the TypeScript twin refuses each.
func WholeNumber(raw json.RawMessage, max uint64) (uint64, bool) {
	var number uint64
	if IsJSONNull(raw) || json.Unmarshal(raw, &number) != nil || number > max {
		return 0, false
	}
	return number, true
}

// jsonObject is raw as one JSON object's members, and false for any other JSON value.
func jsonObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, false
	}
	return fields, true
}

// jsonString is raw as a JSON string's text, and false for any other JSON value.
func jsonString(raw json.RawMessage) (string, bool) {
	var text string
	if IsJSONNull(raw) || json.Unmarshal(raw, &text) != nil {
		return "", false
	}
	return text, true
}

// AppendJSONString appends s, which is UTF-8, as ECMAScript's JSON.stringify writes a string: a
// quote and a backslash escaped by a backslash, the five control characters with a short escape
// by it, every other byte below 0x20 as \u00xx in lowercase hexadecimal, and nothing else escaped,
// so at most six bytes stand for one byte of s. encoding/json escapes more ('<', '>', '&', U+2028
// and U+2029), so it is not used.
func AppendJSONString(dst []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	dst = append(dst, '"')
	for i := range len(s) {
		switch c := s[i]; c {
		case '"', '\\':
			dst = append(dst, '\\', c)
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			if c < 0x20 {
				dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			} else {
				dst = append(dst, c)
			}
		}
	}
	return append(dst, '"')
}
