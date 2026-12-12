package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

func encodeIdentity(value any) (string, error) {
	encoded, err := canonicalJSON(nil, value)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("v1:sha256:%x", sha256.Sum256(encoded)), nil
}

// canonicalJSON encodes JSON values as sorted, compact, ASCII-only JSON. Unlike
// encoding/json's default, it does not HTML-escape <, > or &, and a non-BMP rune
// is two lower-case UTF-16 escapes. Numbers decoded from Docker retain their
// integer/float distinction, including integers beyond float64's exact range.
func canonicalJSON(out []byte, value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return append(out, "null"...), nil
	case bool:
		return strconv.AppendBool(out, v), nil
	case string:
		return appendJSONString(out, v)
	case int:
		return strconv.AppendInt(out, int64(v), 10), nil
	case int64:
		return strconv.AppendInt(out, v, 10), nil
	case uint32:
		return strconv.AppendUint(out, uint64(v), 10), nil
	case float64:
		return appendJSONFloat(out, v)
	case json.Number:
		text := v.String()
		if text == "" || strings.TrimSpace(text) != text || !strings.ContainsRune("-0123456789", rune(text[0])) || !json.Valid([]byte(text)) {
			return nil, fmt.Errorf("invalid JSON number")
		}
		if strings.ContainsAny(text, ".eE") {
			n, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return nil, fmt.Errorf("JSON float outside finite float64 range")
			}
			return appendJSONFloat(out, n)
		}
		if text == "-0" {
			text = "0"
		}
		return append(out, text...), nil
	case []any:
		out = append(out, '[')
		for i, element := range v {
			if i != 0 {
				out = append(out, ',')
			}
			var err error
			out, err = canonicalJSON(out, element)
			if err != nil {
				return nil, err
			}
		}
		return append(out, ']'), nil
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		out = append(out, '{')
		for i, key := range keys {
			if i != 0 {
				out = append(out, ',')
			}
			var err error
			out, err = appendJSONString(out, key)
			if err == nil {
				out, err = canonicalJSON(append(out, ':'), v[key])
			}
			if err != nil {
				return nil, err
			}
		}
		return append(out, '}'), nil
	default:
		return nil, fmt.Errorf("unsupported identity JSON value %T", value)
	}
}

const hexDigits = "0123456789abcdef"

func appendEscape(out []byte, r uint16) []byte {
	return append(out, '\\', 'u', hexDigits[r>>12], hexDigits[r>>8&15], hexDigits[r>>4&15], hexDigits[r&15])
}

func appendJSONString(out []byte, value string) ([]byte, error) {
	if !utf8.ValidString(value) {
		return nil, fmt.Errorf("identity contains a non-UTF-8 string")
	}
	out = append(out, '"')
	for _, r := range value {
		switch r {
		case '\\', '"':
			out = append(out, '\\', byte(r))
		case '\b':
			out = append(out, '\\', 'b')
		case '\f':
			out = append(out, '\\', 'f')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			if r < 0x20 || r >= 0x7f {
				if r > 0xffff {
					hi, lo := utf16.EncodeRune(r)
					out = appendEscape(appendEscape(out, uint16(hi)), uint16(lo))
				} else {
					out = appendEscape(out, uint16(r))
				}
			} else {
				out = append(out, byte(r))
			}
		}
	}
	return append(out, '"'), nil
}

// JSON's float spelling follows the canonical helper's Python float repr:
// integral floats keep .0, and scientific notation begins below 1e-4 or at 1e16.
func appendJSONFloat(out []byte, value float64) ([]byte, error) {
	if math.IsInf(value, 0) || math.IsNaN(value) {
		return nil, fmt.Errorf("identity contains a non-finite number")
	}
	scientific := strconv.FormatFloat(value, 'e', -1, 64)
	_, exponent, _ := strings.Cut(scientific, "e")
	e, err := strconv.Atoi(exponent)
	if err != nil {
		return nil, err
	}
	if e < -4 || e >= 16 {
		return append(out, scientific...), nil
	}
	text := strconv.FormatFloat(value, 'f', -1, 64)
	if !strings.ContainsRune(text, '.') {
		text += ".0"
	}
	return append(out, text...), nil
}
