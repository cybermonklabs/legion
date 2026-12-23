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
	text, err := ContextText(sid, scope, readOnly, slices.Compact(slices.Sorted(slices.Values(projects))))
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:]), nil
}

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
