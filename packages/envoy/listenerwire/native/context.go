package native

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"unicode/utf8"
)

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
