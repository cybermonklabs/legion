package main

import (
	"encoding/json"
	"fmt"
	"strings"
)

func isJSONLine(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "{") }

func jsonFields(line string) (map[string]string, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &members); err != nil {
		return nil, fmt.Errorf("the line is no JSON object: %w", err)
	}
	fields := make(map[string]string, len(members)+1)
	for key, raw := range members {
		var text string
		if json.Unmarshal(raw, &text) != nil {
			text = string(raw)
		}
		fields[key] = text
	}
	if message, ok := fields["message"]; ok {
		fields["msg"] = message
	}
	return fields, nil
}
