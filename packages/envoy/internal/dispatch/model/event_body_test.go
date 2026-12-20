package model

//ci:reads packages/contracts/fixtures/dispatch-event-body.json TestEventBodyFixtureIsWhatEventBodyAnswers compares the bytes this file's bodies and EventBody's answers for them write with the committed fixture, which it writes again under UPDATE_GOLDEN=1

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/sjawhar/envoy/internal/contracts"
)

func units(t *testing.T, text string) int {
	t.Helper()
	return len(utf16.Encode([]rune(text)))
}

// textRun is a run of a text as packages/contracts/fixtures/dispatch-event-body.json writes one:
// repeat, written times over. A text is its runs, one after another.
type textRun struct {
	Repeat string `json:"repeat"`
	Times  int    `json:"times"`
}

func joinRuns(runs []textRun) string {
	var text strings.Builder
	for _, run := range runs {
		text.WriteString(strings.Repeat(run.Repeat, run.Times))
	}
	return text.String()
}

// headRuns is the runs of the first n bytes of the text runs write. The cut falls on a character
// boundary, as every cut EventBody makes does.
func headRuns(runs []textRun, n int) []textRun {
	head := []textRun{}
	for _, run := range runs {
		size := len(run.Repeat) * run.Times
		if n >= size {
			head = append(head, run)
			n -= size
			continue
		}
		if whole := n / len(run.Repeat); whole > 0 {
			head = append(head, textRun{Repeat: run.Repeat, Times: whole})
		}
		if part := n % len(run.Repeat); part > 0 {
			head = append(head, textRun{Repeat: run.Repeat[:part], Times: 1})
		}
		break
	}
	return head
}

// eventBodyCases is every body the tests of this file cut, by the name the fixture gives it, in
// the fixture's order: the fixture holds each with EventBody's answer for it, so the contracts'
// copy of the cut (dispatchEventBody in packages/contracts/src/agent-stream.ts) is held to it.
var eventBodyCases = []struct {
	name string
	body []textRun
}{
	{"empty", []textRun{}},
	{"one line", []textRun{{"Ship it.", 1}}},
	{"at the bound", []textRun{{"a", contracts.DispatchEventBodyMax}}},
	{"wide at the bound", []textRun{{"あ", contracts.DispatchEventBodyMax}}},
	{"a surrogate pair at the bound", []textRun{{"a", contracts.DispatchEventBodyMax - 2}, {"\U0001F680", 1}}},
	{"three paragraphs", []textRun{
		{"a", 15_000}, {"\n\n", 1}, {"b", 15_000}, {"\n\n", 1}, {"c", 15_000},
	}},
	{"four lines", []textRun{
		{"a", 12_000}, {"\n", 1}, {"a", 12_000}, {"\n", 1},
		{"a", 12_000}, {"\n", 1}, {"a", 12_000}, {"\n", 1},
	}},
	{"one line past the bound", []textRun{{"a", contracts.DispatchEventBodyMax + 1_000}}},
	{"a surrogate pair astride the bound", []textRun{
		{"a", contracts.DispatchEventBodyMax - 1}, {"\U0001F680", 10},
	}},
	{"paragraphs", []textRun{{strings.Repeat("word ", 100) + "\n\n", 400}}},
	{"one long line", []textRun{{"x", 200_000}}},
	{"wide characters", []textRun{{"あ", 50_000}}},
	{"blank line first", []textRun{{"\n\n", 1}, {"y", contracts.DispatchEventBodyMax + 10}}},
	{"no text at all", []textRun{{"\n", contracts.DispatchEventBodyMax + 10}}},
	{"a blank line at the very start", []textRun{{"\n\n", 1}, {"z", contracts.DispatchEventBodyMax + 10}}},
}

// eventBodyInput is the body of eventBodyCases named name.
func eventBodyInput(t *testing.T, name string) string {
	t.Helper()
	for _, c := range eventBodyCases {
		if c.name == name {
			return joinRuns(c.body)
		}
	}
	t.Fatalf("no body is named %q", name)
	return ""
}

// A body of at most contracts.DispatchEventBodyMax UTF-16 units rides an event whole, and says so
// by answering false: nothing of it is missing, and no reader has to go back to the server.
func TestEventBodyCarriesABodyAtTheBoundWhole(t *testing.T) {
	for _, name := range []string{
		"empty", "one line", "at the bound", "wide at the bound", "a surrogate pair at the bound",
	} {
		t.Run(name, func(t *testing.T) {
			body := eventBodyInput(t, name)
			if got := units(t, body); got > contracts.DispatchEventBodyMax {
				t.Fatalf("the test body is %d UTF-16 units, past the %d bound", got, contracts.DispatchEventBodyMax)
			}
			carried, truncated := EventBody(body)
			if carried != body || truncated {
				t.Fatalf("EventBody(%d units) cut to %d units, truncated=%v; want the body whole and false",
					units(t, body), units(t, carried), truncated)
			}
		})
	}
}

// A longer body is cut at the last blank line inside the bound, so the event carries whole
// paragraphs: three 15,000-unit paragraphs leave the first two.
func TestEventBodyCutsAtTheLastBlankLineInsideTheBound(t *testing.T) {
	const paragraph = 15_000
	first, second := strings.Repeat("a", paragraph), strings.Repeat("b", paragraph)
	body := eventBodyInput(t, "three paragraphs")
	carried, truncated := EventBody(body)
	if !truncated {
		t.Fatalf("a body of %d units answered truncated=false", units(t, body))
	}
	if want := first + "\n\n" + second; carried != want {
		t.Fatalf("the carried body is %d units, want the first two paragraphs (%d units)",
			units(t, carried), units(t, want))
	}
}

// With no blank line inside the bound the cut falls at the last line break, and with neither at
// the last character boundary. Every cut leaves at most the bound.
func TestEventBodyCutsAtALineBreakThenAtACharacter(t *testing.T) {
	line := strings.Repeat("a", 12_000) + "\n"
	lines := eventBodyInput(t, "four lines")
	carried, truncated := EventBody(lines)
	if want := line + strings.Repeat("a", 12_000); !truncated || carried != want {
		t.Fatalf("a body of four 12,001-unit lines was cut to %d units (truncated=%v), want the first line and the second's text (%d units)",
			units(t, carried), truncated, units(t, want))
	}

	oneBlock := eventBodyInput(t, "one line past the bound")
	carried, truncated = EventBody(oneBlock)
	if !truncated || carried != strings.Repeat("a", contracts.DispatchEventBodyMax) {
		t.Fatalf("a single line of %d units was cut to %d units (truncated=%v), want exactly the %d-unit bound",
			units(t, oneBlock), units(t, carried), truncated, contracts.DispatchEventBodyMax)
	}
}

// A character whose UTF-16 form is a surrogate pair is carried whole or not at all: a cut that
// fell between its two units would make a body no JSON string can hold. The character astride
// the bound is dropped, so the cut body is one unit short of it.
func TestEventBodyNeverCutsInsideASurrogatePair(t *testing.T) {
	body := eventBodyInput(t, "a surrogate pair astride the bound")
	carried, truncated := EventBody(body)
	if !truncated {
		t.Fatalf("a body of %d units answered truncated=false", units(t, body))
	}
	if want := strings.Repeat("a", contracts.DispatchEventBodyMax-1); carried != want {
		t.Fatalf("the carried body is %q…%q of %d units, want the %d letters before the first rocket",
			carried[:4], carried[len(carried)-4:], units(t, carried), contracts.DispatchEventBodyMax-1)
	}
	for _, r := range carried {
		if utf16.RuneLen(r) != 1 {
			t.Fatalf("the carried body holds %q, a character of two UTF-16 units, at the cut", r)
		}
	}
}

// Every cut body is at most the bound, whatever the shape of the text: the one promise the
// outbox's envelope size rests on.
func TestEveryCutBodyIsWithinTheBound(t *testing.T) {
	for _, name := range []string{
		"paragraphs", "one long line", "wide characters", "blank line first", "no text at all",
	} {
		t.Run(name, func(t *testing.T) {
			body := eventBodyInput(t, name)
			carried, truncated := EventBody(body)
			if !truncated {
				t.Fatalf("a body of %d units answered truncated=false", units(t, body))
			}
			if got := units(t, carried); got > contracts.DispatchEventBodyMax {
				t.Fatalf("the cut body is %d units, past the %d bound", got, contracts.DispatchEventBodyMax)
			}
			if !strings.HasPrefix(body, carried) {
				t.Fatalf("the cut body is not the head of the body it was cut from")
			}
		})
	}
}

// A blank line at the very start names no text to carry, so the cut falls through to the rules
// after it rather than leaving an event with an empty body.
func TestEventBodyNeverCutsToNothing(t *testing.T) {
	body := eventBodyInput(t, "a blank line at the very start")
	carried, truncated := EventBody(body)
	if !truncated || carried == "" {
		t.Fatalf("EventBody cut a body of %d units to %q (truncated=%v), want text and true",
			units(t, body), carried, truncated)
	}
}

// eventBodyFixturePath is the file the contracts' Bun test reads, from this package's directory.
var eventBodyFixturePath = filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "dispatch-event-body.json")

// eventBodyFixture is the fixture's whole shape: each body of eventBodyCases, and EventBody's
// answer for it, the carried body as the runs of the body's head it is and whether it was cut.
type eventBodyFixture struct {
	About string                 `json:"about"`
	Cases []eventBodyFixtureCase `json:"cases"`
}

type eventBodyFixtureCase struct {
	Name    string    `json:"name"`
	Body    []textRun `json:"body"`
	Carried []textRun `json:"carried"`
	Cut     bool      `json:"cut"`
}

// TestEventBodyFixtureIsWhatEventBodyAnswers holds packages/contracts/fixtures/dispatch-event-body.json
// to the bytes eventBodyCases and EventBody's answers write. `UPDATE_GOLDEN=1 go test
// ./internal/dispatch/model/ -run TestEventBodyFixtureIsWhatEventBodyAnswers` writes the file again.
func TestEventBodyFixtureIsWhatEventBodyAnswers(t *testing.T) {
	fixture := eventBodyFixture{
		About: "Each body packages/envoy/internal/dispatch/model/event_body_test.go cuts, and model.EventBody's answer for it, as runs of text; " +
			"that test writes this file with UPDATE_GOLDEN=1, and packages/contracts/src/agent-stream.test.ts holds dispatchEventBody to it.",
		Cases: make([]eventBodyFixtureCase, 0, len(eventBodyCases)),
	}
	for _, c := range eventBodyCases {
		body := joinRuns(c.body)
		carried, cut := EventBody(body)
		if !strings.HasPrefix(body, carried) {
			t.Fatalf("EventBody's answer for %q is not a head of the body, which the fixture writes as one", c.name)
		}
		fixture.Cases = append(fixture.Cases, eventBodyFixtureCase{
			Name:    c.name,
			Body:    c.body,
			Carried: headRuns(c.body, len(carried)),
			Cut:     cut,
		})
	}
	encoded, err := json.MarshalIndent(fixture, "", "  ")
	if err != nil {
		t.Fatalf("marshal the cases: %v", err)
	}
	encoded = append(encoded, '\n')

	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(eventBodyFixturePath, encoded, 0o644); err != nil {
			t.Fatalf("write %s: %v", eventBodyFixturePath, err)
		}
		return
	}
	want, err := os.ReadFile(eventBodyFixturePath)
	if err != nil {
		t.Fatalf("read %s (run with UPDATE_GOLDEN=1 to write it): %v", eventBodyFixturePath, err)
	}
	if !bytes.Equal(encoded, want) {
		t.Fatalf("%s is not what EventBody answers for this file's bodies (run with UPDATE_GOLDEN=1 to write it)",
			eventBodyFixturePath)
	}
}
