package selective

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

var errRepresentativeFound = errors.New("representative found")

// memberSpan returns the last exact-case member of an already validated JSON
// object. Its borrowed span shares the input and is never stored in the map.
func memberSpan(raw []byte, key string) []byte {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	s := scanner{body: raw, pos: 1}
	s.space()
	var found []byte
	for s.body[s.pos] != '}' {
		start := s.pos
		s.stringEnd()
		quoted := s.body[start:s.pos]
		inner := quoted[1 : len(quoted)-1]
		matches := string(inner) == key
		if bytes.ContainsRune(inner, '\\') {
			matches = decodedString(quoted) == key
		}
		s.space()
		s.pos++
		s.space()
		start = s.pos
		skipKnown(&s)
		if matches {
			found = raw[start:s.pos]
		}
		s.space()
		if s.body[s.pos] == '}' {
			break
		}
		s.pos++
		s.space()
	}
	return found
}

// PullRequestArray borrows the surviving check_run/check_suite pull_requests
// array from a body already accepted by Decode. Duplicate objects and members
// obey the same last-wins rule as encoding/json; absent/wrong-type arrays yield
// nil. The caller must not mutate the body while visiting its borrowed span.
func PullRequestArray(body []byte, event string) []byte {
	if event != "check_run" && event != "check_suite" {
		return nil
	}
	s := scanner{body: body}
	s.space()
	if s.pos == len(body) {
		return nil
	}
	raw := memberSpan(memberSpan(body[s.pos:], event), "pull_requests")
	if len(raw) == 0 || raw[0] != '[' {
		return nil
	}
	return raw
}

func visitNumberSpans(raw []byte, visit func([]byte) error) error {
	if len(raw) == 0 {
		return nil
	}
	s := scanner{body: raw, pos: 1}
	s.space()
	for s.body[s.pos] != ']' {
		start := s.pos
		skipKnown(&s)
		if err := visit(memberSpan(raw[start:s.pos], "number")); err != nil {
			return err
		}
		s.space()
		if s.body[s.pos] == ']' {
			break
		}
		s.pos++
		s.space()
	}
	return nil
}

func pullRequestNumber(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		return contracts.GithubPRNumber(decodedString(raw))
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		f, _ := strconv.ParseFloat(string(raw), 64)
		return contracts.GithubPRNumber(f)
	}
	return ""
}

// VisitPullRequestNumbers visits every valid normal-mapper PR number in source
// order, including duplicates. raw is a validated array from PullRequestArray.
// Numbers retain float64 rounding and digit-string rules; typed CI IDs are not
// involved. An error stops before the next element, as a failed CI write does.
func VisitPullRequestNumbers(raw []byte, visit func(string) error) error {
	return visitNumberSpans(raw, func(value []byte) error {
		number := pullRequestNumber(value)
		if number == "" {
			return nil
		}
		return visit(number)
	})
}

func compactPullRequests(s *scanner, kind mode) []any {
	start := s.pos
	skipKnown(s)
	raw := s.body[start:s.pos]
	probe := scanner{body: raw, pos: 1}
	probe.space()
	if raw[probe.pos] == ']' {
		return []any{}
	}
	if kind == workflowNumbers {
		// githubWorkflowPullRequestNumbers joins nestedNumberString for every
		// element. A single joined string is its exact homomorphic input: the
		// unchanged mapper returns strings verbatim, while len>0 stays true.
		var joined strings.Builder
		_ = visitNumberSpans(raw, func(value []byte) error {
			appendWorkflowNumber(&joined, value)
			return nil
		})
		if joined.Len() == 0 {
			return []any{map[string]any{}}
		}
		return []any{map[string]any{"number": joined.String()}}
	}
	var representative any
	_ = visitNumberSpans(raw, func(value []byte) error {
		if pullRequestNumber(value) == "" {
			return nil
		}
		// Preserve the original numeric type, notably float64 negative zero. Its
		// formatted "-0" is not a digit string, but the original float is accepted.
		parser := scanner{body: value}
		representative, _ = decode(&parser, scalarNode)
		return errRepresentativeFound
	})
	if representative == nil {
		return []any{map[string]any{}}
	}
	return []any{map[string]any{"number": representative}}
}

func appendWorkflowNumber(joined *strings.Builder, raw []byte) {
	if len(raw) == 0 || raw[0] == 'n' {
		return
	}
	appendText := func(text string) {
		if text == "" {
			return
		}
		if joined.Len() > 0 {
			joined.WriteByte(',')
		}
		joined.WriteString(text)
	}
	switch raw[0] {
	case '"':
		appendText(decodedString(raw))
	case 't':
		appendText("true")
	case 'f':
		appendText("false")
	case '{', '[':
		var value any
		_ = json.Unmarshal(raw, &value)
		appendText(fmt.Sprintf("%v", value))
	default:
		number, _ := strconv.ParseFloat(string(raw), 64)
		if number == math.Trunc(number) {
			if joined.Len() > 0 {
				joined.WriteByte(',')
			}
			var buffer [400]byte
			joined.Write(strconv.AppendFloat(buffer[:0], number, 'f', -1, 64))
		} else {
			appendText(fmt.Sprintf("%v", number))
		}
	}
}
