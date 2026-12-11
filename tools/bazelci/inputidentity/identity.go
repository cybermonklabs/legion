// Package inputidentity encodes a JSON value as the bytes of a version-one input identity and
// hashes them. The bytes are those of Python's
// json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True), so a value has the
// same identity whichever of the two encoders wrote it.
package inputidentity

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// Canonical returns the canonical JSON bytes of value.
//
// value is a tree of the types encoding/json decodes into with UseNumber (nil, bool, string,
// json.Number, float64, []any and map[string]any), and of int, int64, []string and
// map[string]string; any other type is an error. A nil slice or map is null, as encoding/json
// writes it. Object keys are sorted by code point, as Python sorts str.
//
// A json.Number keeps Python's two kinds of number: digits alone are an integer, written with
// every digit; a fraction or an exponent makes a float, written as Python's repr writes it.
// Decode with json.Decoder.UseNumber, so no integer passes through float64 and loses digits.
//
// A string escapes every byte outside printable ASCII. A byte that is not part of valid UTF-8
// is written as the lone surrogate U+DC80..U+DCFF that Python's surrogateescape decodes it to,
// so a file name that is not UTF-8 has the bytes Python gives it.
func Canonical(value any) ([]byte, error) {
	return appendValue(make([]byte, 0, 512), value)
}

// Identity returns "v1:sha256:" and the hexadecimal SHA-256 of Canonical(value).
func Identity(value any) (string, error) {
	data, err := Canonical(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "v1:sha256:" + hex.EncodeToString(sum[:]), nil
}

func appendValue(dst []byte, value any) ([]byte, error) {
	var err error
	switch v := value.(type) {
	case nil:
		return append(dst, "null"...), nil
	case bool:
		return strconv.AppendBool(dst, v), nil
	case string:
		return appendString(dst, v), nil
	case json.Number:
		return appendNumber(dst, v)
	case int:
		return strconv.AppendInt(dst, int64(v), 10), nil
	case int64:
		return strconv.AppendInt(dst, v, 10), nil
	case float64:
		return appendFloat(dst, v), nil
	case []any:
		if v == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '[')
		for i, item := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			if dst, err = appendValue(dst, item); err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	case []string:
		if v == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '[')
		for i, item := range v {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = appendString(dst, item)
		}
		return append(dst, ']'), nil
	case map[string]any:
		if v == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '{')
		for i, key := range sortedKeys(v) {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = append(appendString(dst, key), ':')
			if dst, err = appendValue(dst, v[key]); err != nil {
				return nil, err
			}
		}
		return append(dst, '}'), nil
	case map[string]string:
		if v == nil {
			return append(dst, "null"...), nil
		}
		dst = append(dst, '{')
		for i, key := range sortedKeys(v) {
			if i > 0 {
				dst = append(dst, ',')
			}
			dst = append(appendString(dst, key), ':')
			dst = appendString(dst, v[key])
		}
		return append(dst, '}'), nil
	default:
		return nil, fmt.Errorf("canonical JSON: unsupported type %T", value)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, compareCodePoints)
	return keys
}

// compareCodePoints orders two strings as Python orders str: by code point. For valid UTF-8 that
// is the order of the bytes; a byte that is not valid UTF-8 counts as its surrogateescape code
// point.
func compareCodePoints(a, b string) int {
	for a != "" && b != "" {
		ra, na := decodeRune(a)
		rb, nb := decodeRune(b)
		if ra != rb {
			return cmp.Compare(ra, rb)
		}
		a, b = a[na:], b[nb:]
	}
	return cmp.Compare(len(a), len(b))
}

// decodeRune returns the first code point of s as Python's surrogateescape decodes it, and its
// length in bytes.
func decodeRune(s string) (rune, int) {
	if s[0] < utf8.RuneSelf {
		return rune(s[0]), 1
	}
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError && n == 1 {
		return 0xdc00 + rune(s[0]), 1
	}
	return r, n
}

func appendString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	for i := 0; i < len(s); {
		if c := s[i]; c >= 0x20 && c < 0x7f && c != '"' && c != '\\' {
			dst = append(dst, c)
			i++
			continue
		}
		r, n := decodeRune(s[i:])
		i += n
		switch r {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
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
			if r > 0xffff {
				high, low := utf16.EncodeRune(r)
				dst = appendEscape(appendEscape(dst, high), low)
			} else {
				dst = appendEscape(dst, r)
			}
		}
	}
	return append(dst, '"')
}

func appendEscape(dst []byte, r rune) []byte {
	const hexDigits = "0123456789abcdef"
	return append(dst, '\\', 'u', hexDigits[r>>12&0xf], hexDigits[r>>8&0xf], hexDigits[r>>4&0xf], hexDigits[r&0xf])
}

func appendNumber(dst []byte, number json.Number) ([]byte, error) {
	s := string(number)
	integer, ok := scanNumber(s)
	if !ok {
		return nil, fmt.Errorf("canonical JSON: %q is not a JSON number", s)
	}
	if integer {
		// Python's int has no negative zero.
		if s == "-0" {
			s = "0"
		}
		return append(dst, s...), nil
	}
	f, err := strconv.ParseFloat(s, 64)
	// Out of range is ±Inf, as Python's float gives it.
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return nil, fmt.Errorf("canonical JSON: %w", err)
	}
	return appendFloat(dst, f), nil
}

// scanNumber reports whether s is one JSON number, and whether it is an integer: digits with no
// fraction and no exponent.
func scanNumber(s string) (integer, ok bool) {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	switch {
	case i < len(s) && s[i] == '0':
		i++
	case i < len(s) && s[i] >= '1' && s[i] <= '9':
		i = skipDigits(s, i)
	default:
		return false, false
	}
	integer = true
	if i < len(s) && s[i] == '.' {
		integer = false
		if i++; i == len(s) || !isDigit(s[i]) {
			return false, false
		}
		i = skipDigits(s, i)
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		integer = false
		if i++; i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if i == len(s) || !isDigit(s[i]) {
			return false, false
		}
		i = skipDigits(s, i)
	}
	return integer, i == len(s)
}

func skipDigits(s string, i int) int {
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	return i
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// appendFloat writes f as Python's repr writes a float: the shortest decimal that reads back as
// f, in exponent form when its decimal exponent is below -4 or at least 16 and otherwise
// positional with at least one fractional digit; NaN and the infinities as Python's json writes
// them.
func appendFloat(dst []byte, f float64) []byte {
	switch {
	case math.IsNaN(f):
		return append(dst, "NaN"...)
	case math.IsInf(f, 1):
		return append(dst, "Infinity"...)
	case math.IsInf(f, -1):
		return append(dst, "-Infinity"...)
	}
	var buf [32]byte
	exponent := strconv.AppendFloat(buf[:0], f, 'e', -1, 64)
	if e := decimalExponent(exponent); e < -4 || e >= 16 {
		return append(dst, exponent...)
	}
	start := len(dst)
	dst = strconv.AppendFloat(dst, f, 'f', -1, 64)
	if !slices.Contains(dst[start:], '.') {
		dst = append(dst, '.', '0')
	}
	return dst
}

// decimalExponent reads the exponent of a number strconv wrote in 'e' form, such as -7 from
// "-2.5e-07".
func decimalExponent(formatted []byte) int {
	i := slices.Index(formatted, 'e')
	e := 0
	for _, c := range formatted[i+2:] {
		e = e*10 + int(c-'0')
	}
	if formatted[i+1] == '-' {
		return -e
	}
	return e
}
