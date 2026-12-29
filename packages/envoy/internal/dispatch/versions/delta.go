package versions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
)

func Encode(base, text string) []byte {
	if text == "" {
		return []byte("[]")
	}
	if base == text {
		return marshalDelta([]any{[2]int{0, len(base)}})
	}

	baseLines := slices.Collect(strings.Lines(base))
	textLines := slices.Collect(strings.Lines(text))

	baseOffsets := make([]int, len(baseLines)+1)
	for i, line := range baseLines {
		baseOffsets[i+1] = baseOffsets[i] + len(line)
	}

	matcher := difflib.NewMatcher(baseLines, textLines)
	var ops []any
	var pendingInsert strings.Builder
	flushInsert := func() {
		if pendingInsert.Len() > 0 {
			ops = append(ops, pendingInsert.String())
			pendingInsert.Reset()
		}
	}

	for _, op := range matcher.GetOpCodes() {
		switch op.Tag {
		case 'e':
			off := baseOffsets[op.I1]
			length := baseOffsets[op.I2] - off
			if length == 0 {
				continue
			}
			flushInsert()
			if len(ops) > 0 {
				if prev, ok := ops[len(ops)-1].([2]int); ok && prev[0]+prev[1] == off {
					ops[len(ops)-1] = [2]int{prev[0], prev[1] + length}
					continue
				}
			}
			ops = append(ops, [2]int{off, length})
		case 'i', 'r':
			for _, line := range textLines[op.J1:op.J2] {
				pendingInsert.WriteString(line)
			}
		case 'd':
		}
	}
	flushInsert()
	if len(ops) == 0 {
		return []byte("[]")
	}
	return marshalDelta(ops)
}

func marshalDelta(ops []any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ops); err != nil {
		panic(fmt.Sprintf("encode version delta: %v", err))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

func decodeDelta(delta string) ([]any, bool) {
	var elements []json.RawMessage
	if json.Unmarshal([]byte(delta), &elements) != nil || elements == nil {
		return nil, false
	}
	ops := make([]any, len(elements))
	for i, element := range elements {
		var text string
		if element[0] == '"' && json.Unmarshal(element, &text) == nil {
			ops[i] = text
		} else {
			ops[i] = element
		}
	}
	return ops, true
}

func mapDeltaInserts(ops []any, insert func(string) string) ([]any, bool, error) {
	mapped := slices.Clone(ops)
	changed := false
	for i, op := range ops {
		text, ok := op.(string)
		if !ok {
			continue
		}
		answer := insert(text)
		if !utf8.ValidString(answer) {
			return nil, false, fmt.Errorf("an insert was answered with text that is not valid UTF-8")
		}
		mapped[i] = answer
		changed = changed || answer != text
	}
	return mapped, changed, nil
}
