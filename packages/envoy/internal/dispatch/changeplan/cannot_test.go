//go:build testhooks

package changeplan

import (
	"github.com/sjawhar/envoy/going"
	"strings"
	"testing"
)

func TestWordsThatAskForWhatNoWriteMakesAreToldSoWithTheNearestWrite(t *testing.T) {
	t.Parallel()
	const (
		words   = "Book a meeting room for tomorrow at 10 and email the team an invite."
		generic = "I can create or split issues"
	)
	for name, tc := range map[string]struct {
		written, near, want string
	}{
		"a write serves the same purpose": {`{"cannot":"book a meeting room for tomorrow at 10 or email the team an invite"}`, postComment,
			"I can't book a meeting room for tomorrow at 10 or email the team an invite from here. I can comment on an issue instead."},
		"no write serves it": {`{"cannot":"book a meeting room for tomorrow at 10 or email the team an invite"}`, none,
			"I can't book a meeting room for tomorrow at 10 or email the team an invite from here."},
		"a fact the words do not give": {`{"cannot":"book room 4B for Friday"}`, postComment, generic},
		"words that ask for nothing":   {`{"cannot":""}`, postComment, generic},
		"no JSON":                      {`I cannot help with that.`, postComment, generic},
	} {
		source := scripted{titles: tc.written, choices: map[string]string{"near": tc.near}}
		outcome, err := PlanChosen(t.Context(), source, Request{Words: words, Page: going.Page{Project: "DEMO"}}, chosenCatalogue(t))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if outcome.Proposal != nil || !outcome.NoChange {
			t.Errorf("%s: outcome = %+v, want no plan and no change", name, outcome)
		}
		if tc.want == generic && !strings.HasPrefix(outcome.Question, generic) || tc.want != generic && outcome.Question != tc.want {
			t.Errorf("%s: answered %q, want %q", name, outcome.Question, tc.want)
		}
	}
}
