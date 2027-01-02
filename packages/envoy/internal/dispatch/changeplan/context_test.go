//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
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
			rows = append(rows, fmt.Sprintf(`PATCH %s {"status":"done"}`, key))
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
			request: Request{Words: "close these", Page: going.Page{Project: "DEMO"}, Selected: []string{"DEMO-1", "DEMO-2"}},
			yes:     map[string]bool{"op:status": true, "this": true, "selected": true},
			want:    closed("DEMO-1", "DEMO-2"),
		},
		"these with no issue ticked": {
			request: Request{Words: "close these", Page: going.Page{Project: "DEMO"}},
			yes:     map[string]bool{"op:status": true, "this": true, "selected": true},
			want:    []string{"Which issue do you mean? Give its key, or ask from its page."},
		},
		"a named issue before the ticked ones": {
			request: Request{Words: "close DEMO-5 and these", Page: going.Page{Project: "DEMO"}, Selected: []string{"DEMO-1", "DEMO-2"}},
			yes:     map[string]bool{"op:status": true},
			scores:  map[string]float64{"selected": 0.95},
			want:    closed("DEMO-5", "DEMO-1", "DEMO-2"),
		},
		"a named issue that the ticks do not widen": {
			request: Request{Words: "close DEMO-5", Page: going.Page{Project: "DEMO"}, Selected: []string{"DEMO-1", "DEMO-9"}},
			yes:     map[string]bool{"op:status": true},
			scores:  map[string]float64{"selected": 0.6},
			want:    closed("DEMO-5"),
			unnoted: "DEMO-9",
		},
		"a ticked issue that cannot be read": {
			request: Request{Words: "close these", Page: going.Page{Project: "DEMO"}, Selected: []string{"DEMO-1", "DEMO-9"}},
			yes:     map[string]bool{"op:status": true, "this": true, "selected": true},
			want:    closed("DEMO-1"),
			noted:   "Left out: DEMO-9, which you selected and I cannot find",
		},
		"no ticked issue that can be read, on an issue's page": {
			request: Request{Words: "close these", Page: going.Page{Issue: "DEMO-24", Project: "DEMO"}, Selected: []string{"DEMO-8", "DEMO-9"}},
			yes:     map[string]bool{"op:status": true, "selected": true},
			want:    []string{"I cannot find the issues you selected. Which issues do you mean?"},
		},
		"a described search that the ticks hold back": {
			request: Request{Words: "label these q1", Page: going.Page{Project: "DEMO"}, Selected: []string{"DEMO-1", "DEMO-2"}},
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

func TestTheNoteOnUnseenTickedIssuesIsKnownByItsKeysAlone(t *testing.T) {
	t.Parallel()
	keys := []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4", "DEMO-5"}
	for n := 1; n <= len(keys); n++ {
		want := keys[:n]
		if n > 3 {
			want = keys[:2]
		}
		if named, ok := SelectedUnseen(selectedUnseenNote(keys[:n])); !ok || !slices.Equal(named, want) {
			t.Errorf("the note on %d unseen keys names %v (%t), want %v", n, named, ok, want)
		}
	}
	for _, words := range []string{
		"Left out: it, which you selected and I cannot find",
		"Left out: DEMO-1 and the vault plan DEMO-2, which you selected and I cannot find",
		"Left out: DEMO-1, which you selected and I cannot find. DEMO-2 opens at dawn",
		"Left out: DEMO-1, DEMO-2 and 1 more, which you selected and I cannot find",
		"Left out: DEMO-1, DEMO-2 and 02 more, which you selected and I cannot find",
		"Left out: DEMO-1, DEMO-2, DEMO-3 and 2 more, which you selected and I cannot find",
		"Left out: the route of DEMO-1, which you selected and I cannot find",
	} {
		if named, ok := SelectedUnseen(words); ok {
			t.Errorf("%q is taken for the note on unseen keys %v", words, named)
		}
	}
}

func TestTheSubIssuesOfTheTickedIssuesAreTheirs(t *testing.T) {
	t.Parallel()
	children := []Issue{demo("DEMO-11", nil), demo("DEMO-12", nil)}
	source := scripted{issues: board(demo("DEMO-1", nil)), under: map[string][]Issue{"DEMO-1": children},
		yes:     map[string]bool{"op:status": true, "this": true, "selected": true, "children": true, "children:DEMO-1": true, "DEMO-11": true, "DEMO-12": true},
		choices: map[string]string{"status:" + group: "done"}}
	got := planned(t, source, Request{Words: "close the sub-issues of these", Page: going.Page{Project: "DEMO"}, Selected: []string{"DEMO-1"}})
	if want := []string{`PATCH DEMO-11 {"status":"done"}`, `PATCH DEMO-12 {"status":"done"}`}; !slices.Equal(got, want) {
		t.Fatalf("planned %q, want %q", got, want)
	}
}

func TestTheSelectedTextAloneReachesEveryModel(t *testing.T) {
	t.Parallel()
	const selection = "nightly at 02:00. It takes"
	for name, tc := range map[string]struct {
		words   string
		yes     map[string]bool
		choices map[string]string
		written string
	}{
		"a new issue": {"file an issue to check this paragraph",
			map[string]bool{"op:create": true},
			map[string]string{"project:$0": "DEMO"},
			`{"issues":[{"title":"Check the nightly export time"}]}`},
	} {
		var states []string
		var asked []map[string]agentloop.Question
		var wrote string
		source := everyState{scripted: scripted{issues: board(demo("DEMO-24", nil)), yes: tc.yes, choices: tc.choices,
			titles: tc.written, wrote: &wrote}, states: &states, asked: &asked}
		got := planned(t, source, Request{Words: tc.words, Page: going.Page{Issue: "DEMO-24", Project: "DEMO"}, Selection: selection})
		if len(got) != 1 || !strings.HasPrefix(got[0], "POST issues {") {
			t.Fatalf("%s: planned %q, want one change", name, got)
		}
		for _, input := range append([]string{wrote}, states...) {
			var shown map[string]json.RawMessage
			if err := json.Unmarshal([]byte(input), &shown); err != nil {
				t.Fatal(err)
			}
			var text string
			if err := json.Unmarshal(shown["selected_text"], &text); err != nil || text != selection {
				t.Errorf("%s: a model read %s, want the selected text %q", name, input, selection)
			}
			if _, sent := shown["selected_blocks"]; sent {
				t.Errorf("%s: a model read %s, which gives blocks as selected", name, input)
			}
		}
	}
}
