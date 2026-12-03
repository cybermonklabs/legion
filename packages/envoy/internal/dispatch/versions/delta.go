package versions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
)

// Encode computes a reverse byte delta (text_form = 2) that reconstructs text from base.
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

	baseLines := splitLines(base)
	textLines := splitLines(text)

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

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	for len(s) > 0 {
		i := strings.IndexByte(s, '\n')
		if i < 0 {
			lines = append(lines, s)
			break
		}
		lines = append(lines, s[:i+1])
		s = s[i+1:]
	}
	return lines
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

// Apply applies a JSON delta produced by Encode (or stored in artifact_versions.delta) to base
// and returns the reconstructed UTF-8 text. It validates every operation, copy range and UTF-8
// result using the same rules as SQL artifact_version_text.
func Apply(base string, delta []byte) (string, error) {
	dec := json.NewDecoder(bytes.NewReader(delta))
	dec.UseNumber()
	var raw []json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return "", fmt.Errorf("decode delta array: %w", err)
	}
	if raw == nil {
		return "", errors.New("delta must be a JSON array, got null")
	}

	var out bytes.Buffer
	for i, elem := range raw {
		trimmed := bytes.TrimSpace(elem)
		if len(trimmed) == 0 {
			return "", fmt.Errorf("delta op %d is empty", i)
		}
		switch trimmed[0] {
		case '"':
			var s string
			if err := json.Unmarshal(trimmed, &s); err != nil {
				return "", fmt.Errorf("delta op %d string: %w", i, err)
			}
			out.WriteString(s)
		case '[':
			var pair []json.Number
			d := json.NewDecoder(bytes.NewReader(trimmed))
			d.UseNumber()
			if err := d.Decode(&pair); err != nil || len(pair) != 2 {
				return "", fmt.Errorf("delta op %d must be [offset, length]", i)
			}
			off, err := parseNonNegInt(pair[0])
			if err != nil {
				return "", fmt.Errorf("delta op %d offset: %w", i, err)
			}
			length, err := parseNonNegInt(pair[1])
			if err != nil {
				return "", fmt.Errorf("delta op %d length: %w", i, err)
			}
			if off > len(base) || length > len(base)-off {
				return "", fmt.Errorf("delta op %d copy [%d, %d] out of bounds for base length %d", i, off, length, len(base))
			}
			out.WriteString(base[off : off+length])
		default:
			return "", fmt.Errorf("delta op %d has unsupported JSON value", i)
		}
	}
	if !utf8.Valid(out.Bytes()) {
		return "", errors.New("delta produced invalid UTF-8")
	}
	return out.String(), nil
}

func parseNonNegInt(n json.Number) (int, error) {
	v, err := n.Int64()
	if err != nil {
		return 0, err
	}
	if v < 0 || v > math.MaxInt {
		return 0, fmt.Errorf("value %d out of range", v)
	}
	return int(v), nil
}
