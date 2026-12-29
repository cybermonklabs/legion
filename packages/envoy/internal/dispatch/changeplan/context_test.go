package changeplan

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

type everyState struct {
	scripted
	states *[]string
	asked  *[]map[string]agentloop.Question
}

func (s everyState) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	*s.states = append(*s.states, string(state))
	*s.asked = append(*s.asked, questions)
	return s.scripted.Decide(ctx, state, questions)
}

func TestTheTickedIssuesAreWhatTheseMeans(t *testing.T) {
	t.Parallel()
	issues := board(demo("DEMO-1", nil), demo("DEMO-2", nil), demo("DEMO-5", nil), demo("DEMO-24", nil))
	closed := func(keys ...string) []string {
		var rows []string
		for _, key := range keys {
			rows = append(rows, fmt.Sprintf(`{"issue":%q,"status":"done"}`, key))
		}
		return rows
	}
	for name, tc := range map[string]struct {
		request Request
		yes     map[string]bool
		scores  map[string]float64
		want    []string
		noted   string
		unnoted string
	}{
		"these on a project's page": {
			request: Request{Words: "close these", Project: "DEMO", Selected: []string{"DEMO-1", "DEMO-2"}},
			yes:     map[string]bool{"op:status": true, "this": true, "selected": true},
			want:    closed("DEMO-1", "DEMO-2"),
		},
		"these with no issue ticked": {
			request: Request{Words: "close these", Project: "DEMO"},
			yes:     map[string]bool{"op:status": true, "this": true, "selected": true},
			want:    []string{"Which issue do you mean? Give its key, or ask from its page."},
		},
		"a named issue before the ticked ones": {
			request: Request{Words: "close DEMO-5 and these", Project: "DEMO", Selected: []string{"DEMO-1", "DEMO-2"}},
			yes:     map[string]bool{"op:status": true},
			scores:  map[string]float64{"selected": 0.95},
			want:    closed("DEMO-5", "DEMO-1", "DEMO-2"),
		},
		"a named issue that the ticks do not widen": {
			request: Request{Words: "close DEMO-5", Project: "DEMO", Selected: []string{"DEMO-1", "DEMO-9"}},
			yes:     map[string]bool{"op:status": true},
			scores:  map[string]float64{"selected": 0.6},
			want:    closed("DEMO-5"),
			unnoted: "DEMO-9",
		},
		"a ticked issue that cannot be read": {
			request: Request{Words: "close these", Project: "DEMO", Selected: []string{"DEMO-1", "DEMO-9"}},
			yes:     map[string]bool{"op:status": true, "this": true, "selected": true},
			want:    closed("DEMO-1"),
			noted:   "Left out: DEMO-9, which you selected and I cannot find",
		},
		"no ticked issue that can be read, on an issue's page": {
			request: Request{Words: "close these", Issue: "DEMO-24", Project: "DEMO", Selected: []string{"DEMO-8", "DEMO-9"}},
			yes:     map[string]bool{"op:status": true, "selected": true},
			want:    []string{"I cannot find the issues you selected. Which issues do you mean?"},
		},
		"a described search that the ticks hold back": {
			request: Request{Words: "label these q1", Project: "DEMO", Selected: []string{"DEMO-1", "DEMO-2"}},
			yes: map[string]bool{"op:status": true, "selected": true, "described": true, "others": true,
				"DEMO-1": true, "DEMO-2": true, "DEMO-5": true, "DEMO-24": true},
			want: closed("DEMO-1", "DEMO-2"),
		},
	} {
		var notes []string
		choices := map[string]string{"status:DEMO-1": "done", "status:DEMO-2": "done", "status:DEMO-5": "done", "status:DEMO-24": "done"}
		source := scripted{issues: issues, yes: tc.yes, scores: tc.scores, choices: choices, notes: &notes}
		if got := planned(t, source, tc.request); !slices.Equal(got, tc.want) {
			t.Errorf("%s: planned %q, want %q", name, got, tc.want)
		}
		if tc.noted != "" && !slices.Contains(notes, tc.noted) {
			t.Errorf("%s: notes %q, want %q", name, notes, tc.noted)
		}
		if tc.unnoted != "" && slices.ContainsFunc(notes, func(note string) bool { return strings.Contains(note, tc.unnoted) }) {
			t.Errorf("%s: notes %q name %s, which the request did not ask about", name, notes, tc.unnoted)
		}
	}
}

func TestTheSubIssuesOfTheTickedIssuesAreTheirs(t *testing.T) {
	t.Parallel()
	children := []Issue{demo("DEMO-11", nil), demo("DEMO-12", nil)}
	source := scripted{issues: board(demo("DEMO-1", nil)), under: map[string][]Issue{"DEMO-1": children},
		yes:     map[string]bool{"op:status": true, "this": true, "selected": true, "children": true, "DEMO-11": true, "DEMO-12": true},
		choices: map[string]string{"status:DEMO-11": "done", "status:DEMO-12": "done"}}
	got := planned(t, source, Request{Words: "close the sub-issues of these", Project: "DEMO", Selected: []string{"DEMO-1"}})
	if want := []string{`{"issue":"DEMO-11","status":"done"}`, `{"issue":"DEMO-12","status":"done"}`}; !slices.Equal(got, want) {
		t.Fatalf("planned %q, want %q", got, want)
	}
}

func TestThisParagraphIsTheBlockOfTheSelectedText(t *testing.T) {
	t.Parallel()
	block := &Block{Ref: "dispatch://DEMO-24/spec#b-c3", Text: "The export runs nightly at 02:00."}
	for name, tc := range map[string]struct {
		words   string
		yes     map[string]bool
		choices map[string]string
		written string
	}{
		"a comment": {"comment here that this paragraph needs a source",
			map[string]bool{"op:comment": true, "pick:comment:DEMO-24": true}, nil,
			`{"items":[{"id":"comment:DEMO-24","body":"This needs a source: dispatch://DEMO-24/spec#b-c3"}]}`},
		"a new issue": {"file an issue to check this paragraph",
			map[string]bool{"op:create": true},
			map[string]string{"project:$0": "DEMO"},
			`{"issues":[{"title":"Check the nightly export time"}]}`},
	} {
		var states []string
		var asked []map[string]agentloop.Question
		var wrote string
		source := everyState{scripted: scripted{issues: board(demo("DEMO-24", nil)), yes: tc.yes, choices: tc.choices,
			titles: tc.written, bodies: tc.written, wrote: &wrote}, states: &states, asked: &asked}
		got := planned(t, source, Request{Words: tc.words, Issue: "DEMO-24", Project: "DEMO", Block: block})
		if len(got) != 1 || !strings.HasPrefix(got[0], "{") {
			t.Fatalf("%s: planned %q, want one change", name, got)
		}
		var input struct {
			Block *Block `json:"this_block"`
		}
		if err := json.Unmarshal([]byte(wrote), &input); err != nil || input.Block == nil || *input.Block != *block {
			t.Errorf("%s: the writing model read %s, want this_block %+v", name, wrote, *block)
		}
		for _, state := range states {
			var shown struct {
				Block *Block `json:"this_block"`
			}
			if err := json.Unmarshal([]byte(state), &shown); err != nil || shown.Block == nil || *shown.Block != *block {
				t.Errorf("%s: a judgment read %s, want this_block %+v", name, state, *block)
				break
			}
		}
	}
}

func TestThisAgentIsTheSessionOnThePage(t *testing.T) {
	t.Parallel()
	worker := Agent{ID: "s-issue", Title: "Implementer", Issues: []string{"DEMO-24"}}
	all := []Agent{worker}
	for n := range 45 {
		all = append(all, Agent{ID: fmt.Sprintf("s-%02d", n), Title: fmt.Sprintf("Worker %02d", n)})
	}
	var states []string
	var asked []map[string]agentloop.Question
	source := everyState{scripted: scripted{issues: board(demo("DEMO-24", nil)),
		agents: map[string][]Agent{"DEMO-24": {worker}, "": all},
		yes:    map[string]bool{"op:send": true, "pick:send:s-33": true},
		bodies: `{"items":[{"id":"send:s-33","body":"Stop."}]}`}, states: &states, asked: &asked}
	got := planned(t, source, Request{Words: "tell this agent to stop", Issue: "DEMO-24", Project: "DEMO", Session: "s-33"})
	if want := []string{`{"body":"Stop.","delivery":"aside","session":"s-33"}`}; !slices.Equal(got, want) {
		t.Fatalf("planned %q, want %q", got, want)
	}
	first := slices.IndexFunc(asked, func(questions map[string]agentloop.Question) bool {
		for id := range questions {
			if strings.HasPrefix(id, "pick:send:") {
				return true
			}
		}
		return false
	})
	if first < 0 {
		t.Fatal("no agent was weighed")
	}
	if _, weighed := asked[first]["pick:send:s-33"]; !weighed {
		t.Fatalf("the first agents weighed are %v, without s-33, the session on the page", slices.Collect(mapsKeys(asked[first])))
	}
	var shown struct {
		Agents map[string]Agent `json:"agents"`
	}
	if err := json.Unmarshal([]byte(states[first]), &shown); err != nil || !shown.Agents["s-33"].OnScreen || shown.Agents["s-issue"].OnScreen {
		t.Fatalf("the agents weighed read %s, want s-33 alone on the screen", states[first])
	}
}
