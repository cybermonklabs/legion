package goingplan

import (
	"bytes"
	"encoding/json"
	"io"
	"strconv"
	"strings"
)

func decodeArguments(raw json.RawMessage) (map[string]any, error) {
	var args map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber() // Do not round a sequence fence before giving it to the person.
	if err := decoder.Decode(&args); err != nil || args == nil || decoder.Decode(new(any)) != io.EOF {
		return nil, refusal("arguments must be one JSON object")
	}
	return args, nil
}

func hasText(value any) bool {
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) != ""
}

func issueRef(value any) (int, bool) {
	text, ok := value.(string)
	digits, prefixed := strings.CutPrefix(text, "$")
	if !ok || !prefixed || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	index, err := strconv.Atoi(digits)
	if err != nil {
		return -1, true
	}
	return index, true
}
