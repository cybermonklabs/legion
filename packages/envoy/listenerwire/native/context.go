package native

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

// ContextID is the id of a session's authorization context: lowercase hexadecimal SHA-256 of the
// UTF-8 JSON text of ["envoy-context-v1", sid, scope, readOnly, projects], with projects each once
// and in bytewise order. scope and readOnly come from the token answer. The text is what
// ECMAScript's JSON.stringify writes for that array, the rule of contextId in packages/contracts
// (src/envoy-native-context.ts): encoding/json writes other text, since it escapes <, >, & and
// U+2028 and U+2029, so the array is written here by hand (appendJSONString). Text that is not
// UTF-8 is refused. fixtures/envoy-native/context.json holds both languages to the same ids.
func ContextID(sid, scope string, readOnly bool, projects []string) (string, error) {
	for _, text := range append([]string{sid, scope}, projects...) {
		if !utf8.ValidString(text) {
			return "", fmt.Errorf("native: a context names text that is not UTF-8: %q", text)
		}
	}
	unique := slices.Compact(slices.Sorted(slices.Values(projects)))
	text := []byte{'['}
	text = appendJSONString(text, ContextDomain)
	text = append(text, ',')
	text = appendJSONString(text, sid)
	text = append(text, ',')
	text = appendJSONString(text, scope)
	text = append(text, ',')
	text = strconv.AppendBool(text, readOnly)
	text = append(text, ',', '[')
	for i, project := range unique {
		if i > 0 {
			text = append(text, ',')
		}
		text = appendJSONString(text, project)
	}
	text = append(text, ']', ']')
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), nil
}

// appendJSONString appends s, which is UTF-8, as ECMAScript's QuoteJSONString writes it: a quote
// and a backslash escaped by a backslash, the five control characters with a short escape by it,
// every other code point below U+0020 as \u00xx in lowercase hexadecimal, and nothing else escaped.
func appendJSONString(dst []byte, s string) []byte {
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
