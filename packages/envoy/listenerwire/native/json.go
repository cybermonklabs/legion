package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"
)

const notWrittenText = "not the one text of what it holds"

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

// CheckJSONMembers checks one complete UTF-8 JSON value, including escaped surrogates, and
// refuses any object member named twice at any depth, including names written with escapes.
func CheckJSONMembers(raw []byte) error {
	if err := CheckJSONText(raw); err != nil {
		return err
	}
	if !json.Valid(raw) {
		return errors.New("not one complete JSON value")
	}
	if _, name, found := scanJSONValue(raw, skipJSONSpace(raw, 0)); found {
		return fmt.Errorf("repeated member %s", name)
	}
	return nil
}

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

func IsJSONNull(raw json.RawMessage) bool {
	return string(bytes.TrimSpace(raw)) == "null"
}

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
