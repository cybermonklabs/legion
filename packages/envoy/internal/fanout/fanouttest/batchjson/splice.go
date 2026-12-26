package batchjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type member struct {
	key               string
	start, value, end int
}

func members(raw []byte) ([]member, error) {
	if !json.Valid(raw) {
		return nil, errors.New("malformed JSON object")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("expected a top-level JSON object")
	}
	var out []member
	seen := map[string]bool{}
	for decoder.More() {
		start := int(decoder.InputOffset())
		for start < len(raw) && (raw[start] == ',' || raw[start] == ' ' || raw[start] == '\n' || raw[start] == '\r' || raw[start] == '\t') {
			start++
		}
		token, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok || seen[key] {
			return nil, errors.New("duplicate or unreadable top-level key")
		}
		seen[key] = true
		value := int(decoder.InputOffset())
		for value < len(raw) && (raw[value] == ':' || raw[value] == ' ' || raw[value] == '\n' || raw[value] == '\r' || raw[value] == '\t') {
			value++
		}
		var body json.RawMessage
		if err := decoder.Decode(&body); err != nil {
			return nil, err
		}
		out = append(out, member{key: key, start: start, value: value, end: int(decoder.InputOffset())})
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errors.New("trailing JSON input")
	}
	return out, nil
}

// RemoveFrontier removes only the top-level ends_frontier_at member, preserving every other member's bytes and order.
func RemoveFrontier(raw []byte) ([]byte, error) {
	original, err := members(raw)
	if err != nil {
		return nil, err
	}
	for i, field := range original {
		if field.key != "ends_frontier_at" {
			continue
		}
		start, end := field.start, field.end
		if i+1 < len(original) {
			comma := bytes.IndexByte(raw[end:original[i+1].start], ',')
			if comma < 0 {
				return nil, errors.New("missing next-member separator")
			}
			end += comma + 1
		} else if i > 0 {
			comma := bytes.IndexByte(raw[original[i-1].end:start], ',')
			if comma < 0 {
				return nil, errors.New("missing previous-member separator")
			}
			start = original[i-1].end + comma
		}
		out := append(bytes.Clone(raw[:start]), raw[end:]...)
		if !json.Valid(out) {
			return nil, errors.New("frontier splice is not JSON")
		}
		kept, err := members(out)
		if err != nil || len(kept) != len(original)-1 {
			return nil, errors.New("frontier splice changed another member")
		}
		j := 0
		for _, field := range original {
			if field.key == "ends_frontier_at" {
				continue
			}
			if kept[j].key != field.key || !bytes.Equal(raw[field.start:field.end], out[kept[j].start:kept[j].end]) {
				return nil, errors.New("frontier splice changed non-frontier bytes or member order")
			}
			j++
		}
		return out, nil
	}
	return nil, errors.New("checkpoint has no top-level ends_frontier_at")
}

// ReplaceTopLevel changes only the value of key, preserving all other input bytes.
func ReplaceTopLevel(raw []byte, key string, value []byte) ([]byte, error) {
	fields, err := members(raw)
	if err != nil || !json.Valid(value) {
		return nil, errors.New("invalid top-level replacement")
	}
	for _, field := range fields {
		if field.key != key {
			continue
		}
		out := append(bytes.Clone(raw[:field.value]), value...)
		out = append(out, raw[field.end:]...)
		if !json.Valid(out) {
			return nil, errors.New("replacement is invalid JSON")
		}
		return out, nil
	}
	return nil, fmt.Errorf("configuration has no %s member", key)
}
