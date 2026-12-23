package native

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"

	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

// ContextID is the id of a session's authorization context: lowercase hexadecimal SHA-256 of the
// UTF-8 JSON text of ["envoy-context-v1", sid, scope, readOnly, projects], with projects each once
// and in bytewise order. scope and readOnly come from the token answer. The text is what
// ECMAScript's JSON.stringify writes for that array, the rule of contextId in packages/contracts
// (src/envoy-native-context.ts): encoding/json writes other text, since it escapes <, >, & and
// U+2028 and U+2029, so the array is written here by hand (appendJSONString). Text that is not
// UTF-8 is refused. fixtures/envoy-native/context.json holds both languages to the same ids.
func ContextID(sid, scope string, readOnly bool, projects []string) (string, error) {
	for _, texts := range [2][]string{{sid, scope}, projects} {
		for _, text := range texts {
			if !utf8.ValidString(text) {
				return "", fmt.Errorf("native: a context names text that is not UTF-8: %q", text)
			}
		}
	}
	unique := slices.Compact(slices.Sorted(slices.Values(projects)))
	text := []byte{'['}
	text = appendJSONString(text, subjectspec.ContextDomain)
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
