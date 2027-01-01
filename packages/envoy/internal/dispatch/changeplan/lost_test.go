package changeplan

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
)

type judgedLost struct {
	heard
	states *[]string
}

func (s judgedLost) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	if _, held := questions["lost"]; held {
		*s.states = append(*s.states, string(state))
	}
	return s.heard.Decide(ctx, state, questions)
}

func TestAPartOfTheRequestThatNoRowMakesIsNamedInThePersonsOwnWords(t *testing.T) {
	t.Parallel()
	const words = "comment that it shipped on Monday and ask the tester to rerun it"
	for name, tc := range map[string]struct {
		lost   bool
		quoted string
		note   string
	}{
		"a part no row makes, quoted as typed":                           {true, "“ask the tester to rerun it”.", "Not in this plan: “ask the tester to rerun it”. Say it again to add it."},
		"a part no row makes, quoted with words the person did not type": {true, "ask someone to rerun it", "Not in this plan: a part of what you asked. Say it again to add it."},
		"every part in a row":                                            {false, "ask the tester to rerun it", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			script := commenting()
			script.titles = tc.quoted
			script.yes["lost"] = tc.lost
			source := judgedLost{heard: hearing(script, `{"body":"`+commentSaid+`"}`), states: &[]string{}}
			outcome, got := plannedChosen(t, source, Request{Words: words, Page: going.Page{Issue: "DEMO-1", Project: "DEMO"}})
			if want := []string{commentRow}; !slices.Equal(got, want) {
				t.Fatalf("plan = %s, want %s", got, want)
			}
			if len(*source.states) != 0 {
				t.Fatalf("the judgment of a part no row makes was asked %d times while the plan was built; want none before the plan is shown", len(*source.states))
			}
			if err := (Outcome{Proposal: outcome.Proposal}).NoteLost(t.Context(), source); err != nil || len(*source.states) != 0 {
				t.Fatalf("a plan PlanChosen did not build: judged %d times, %v; want no judgment", len(*source.states), err)
			}
			if err := outcome.NoteLost(t.Context(), source); err != nil {
				t.Fatal(err)
			}
			if len(*source.states) != 1 {
				t.Fatalf("the judgment of a part no row makes was asked %d times; want once, after the plan is built", len(*source.states))
			}
			if state := (*source.states)[0]; !strings.Contains(state, "Comment on DEMO-1") || !strings.Contains(state, commentSaid) || !strings.Contains(state, outcome.Proposal.Summary) {
				t.Errorf("the judgment sees %s; want the plan's summary and each row as the person sees it: its heading, its record and its text", state)
			}
			var noted []string
			for _, note := range *script.notes {
				if strings.HasPrefix(note, "Not in this plan") {
					noted = append(noted, note)
				}
			}
			switch {
			case tc.note == "" && len(noted) != 0:
				t.Errorf("notes %q; want none when every part of the request is in a row", noted)
			case tc.note != "" && !slices.Equal(noted, []string{tc.note}):
				t.Errorf("notes %q; want the one line %q", noted, tc.note)
			}
		})
	}
}
