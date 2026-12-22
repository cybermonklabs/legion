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
// U+2028 and U+2029, so the array is written here by hand (AppendJSONString). Text that is not
// UTF-8 is refused. fixtures/envoy-native/context.json holds both languages to the same ids.
func ContextID(sid, scope string, readOnly bool, projects []string) (string, error) {
	text, err := ContextText(sid, scope, readOnly, slices.Compact(slices.Sorted(slices.Values(projects))))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), nil
}

// ContextText is the text ContextID hashes, with projects in the order given, which a context's
// authority parts hold. Text that is not UTF-8 is refused.
func ContextText(sid, scope string, readOnly bool, projects []string) ([]byte, error) {
	for _, texts := range [2][]string{{sid, scope}, projects} {
		for _, text := range texts {
			if !utf8.ValidString(text) {
				return nil, fmt.Errorf("native: a context names text that is not UTF-8: %q", text)
			}
		}
	}
	text := []byte{'['}
	text = AppendJSONString(text, ContextDomain)
	text = append(text, ',')
	text = AppendJSONString(text, sid)
	text = append(text, ',')
	text = AppendJSONString(text, scope)
	text = append(text, ',')
	text = strconv.AppendBool(text, readOnly)
	text = append(text, ',', '[')
	for i, project := range projects {
		if i > 0 {
			text = append(text, ',')
		}
		text = AppendJSONString(text, project)
	}
	return append(text, ']', ']'), nil
}
