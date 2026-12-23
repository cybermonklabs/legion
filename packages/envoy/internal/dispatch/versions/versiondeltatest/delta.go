// Package versiondeltatest encodes reverse deltas for the stored document version tests.
package versiondeltatest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/pmezard/go-difflib/difflib"
)

// Encode computes a reverse byte delta that reconstructs text from base: the delta a version's
// form row holds where its text_form is 2 (artifact_version_forms.delta), base being the text of
// the version numbered one above it.
//
// The result is a JSON array whose elements are either [offset, length] copy ranges (in UTF-8
// bytes of base) or JSON strings of inserted UTF-8 text. Copies are produced from a line diff so
// each copied byte range starts and ends at a line boundary, never mid-rune.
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
			// Deleted lines emit nothing.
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
		// ops holds only [2]int and string values, which never fail JSON encoding.
		panic(fmt.Sprintf("encode version delta: %v", err))
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}
