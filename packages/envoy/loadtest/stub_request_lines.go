package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

type stubRequestTime struct {
	line    requestLine
	outside time.Duration
}

var stubRequestLineFields = []string{"time", "msg", "method", "route", "status", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms"}

func stubRequestLineHelpFields(also ...string) string {
	fields := append(append([]string{}, stubRequestLineFields...), also...)
	return strings.Join(fields, ", ") + " (or message in place of msg in a JSON request line)"
}

func canonicalRequestSampleFieldKey(field lineField) string {
	if field.Key == "message" && field.Kind != lineText {
		return "msg"
	}
	return field.Key
}

func parseStubRequestLineFields(raw json.RawMessage, read []string, filter bool) ([]lineField, error) {
	var text string
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && trimmed[0] == '{' {
		text = string(trimmed)
	} else if err := json.Unmarshal(raw, &text); err != nil {
		return nil, fmt.Errorf("is no text or JSON request line of Dispatch's: %w", err)
	}
	fields, err := parseLineFields(text)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(fields))
	kept := fields[:0]
	for _, field := range fields {
		canonical := canonicalRequestSampleFieldKey(field)
		if seen[canonical] {
			return nil, fmt.Errorf("repeats field %s", field.Key)
		}
		seen[canonical] = true
		if !slices.Contains(read, canonical) {
			if filter {
				continue
			}
			return nil, fmt.Errorf("holds %s, which the stand-in does not read: a sample's line holds only %s", field.Key, strings.Join(read, ", "))
		}
		normalized, err := normalizeRequestSampleField(field, canonical)
		if err != nil {
			return nil, err
		}
		kept = append(kept, normalized)
	}
	if !namesRequestMessage(kept) {
		return nil, fmt.Errorf("is no request line of Dispatch's: %w", errNotARequestLine)
	}
	if filter {
		for _, key := range read {
			if !seen[key] {
				return nil, fmt.Errorf("missing required field %s", key)
			}
		}
	}
	return kept, nil
}

func normalizeRequestSampleField(field lineField, canonical string) (lineField, error) {
	if field.Kind != lineText {
		switch canonical {
		case "time", "msg", "method", "route", "search_shape":
			if field.Kind != lineJSONString {
				return lineField{}, fmt.Errorf("%s %s is not a JSON string", field.Key, field.Value)
			}
		case "status", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms":
			if field.Kind != lineJSONValue {
				return lineField{}, fmt.Errorf("%s %q is not a JSON integer", field.Key, field.Value)
			}
			if _, err := strconv.ParseInt(field.Value, 10, 64); err != nil {
				return lineField{}, fmt.Errorf("%s %s is not a JSON integer", field.Key, field.Value)
			}
		}
	}
	return lineField{Key: canonical, Value: field.Value}, nil
}

func stubRequestLines(sample stubSample, also ...string) ([]stubRequestTime, error) {
	read := append(append([]string{}, stubRequestLineFields...), also...)
	out := make([]stubRequestTime, 0, len(sample.Lines))
	for i := range sample.Lines {
		fields, err := parseStubRequestLineFields(sample.Lines[i], read, false)
		if err != nil {
			return nil, fmt.Errorf("line %d %w", i+1, err)
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			return nil, fmt.Errorf("line %d is no request line of Dispatch's: %w", i+1, err)
		}
		if err := sample.onDay(i, line.At); err != nil {
			return nil, err
		}
		outside := time.Duration(line.ElapsedMS) * time.Millisecond
		if outside < 0 {
			return nil, fmt.Errorf("line %d: elapsed_ms %d is no time a request took", i+1, line.ElapsedMS)
		}
		for _, field := range fields {
			switch field.Key {
			case "db_ms", "db_wait_ms", "roster_wait_ms":
				ms, err := strconv.ParseInt(field.Value, 10, 64)
				if err != nil || ms < 0 {
					return nil, fmt.Errorf("line %d: %s %q is no count of milliseconds", i+1, field.Key, field.Value)
				}
				outside -= time.Duration(ms) * time.Millisecond
			}
		}
		out = append(out, stubRequestTime{line: line, outside: max(outside, 0)})
	}
	return out, nil
}
