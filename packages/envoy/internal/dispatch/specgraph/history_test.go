package specgraph

import (
	"errors"
	"testing"
	"time"
)

func TestAGitHistoryWithNoDirHasNoTop(t *testing.T) {
	t.Parallel()
	const want = "specgraph: history: a GitHistory sets no Dir, so git would read the clone of the working directory of the process"
	if top, err := (GitHistory{}).Top(); err == nil || err.Error() != want || top != "" {
		t.Errorf("GitHistory{}.Top() = %q, %v; want %s", top, err, want)
	}
}

func TestAHistoryThatFailsGivesNoState(t *testing.T) {
	t.Parallel()
	s := newCheckCase(t)
	s.commit("c2", "c1", "docs/x.md")
	s.Subject.Commit = "c2"
	s.Results = append(s.Results, checkRun("c2", OutcomePass, checkStateRun.Add(time.Hour)))
	s.faultAgainAt("c2")
	if got := checkStates(t, s.input()); len(got) != 1 || got[0].State != "true" || got[0].From != "c2" {
		t.Fatalf("control: with the FixtureHistory the check reads %+v, want true from c2", got)
	}
	in := s.input()
	unreadable := errors.New("the history cannot be read")
	in.History = historyOfTheCaller(func(string, string) ([]string, bool, error) { return nil, false, unreadable })
	state, err := Derive(in)
	_, checks, checksErr := deriveChecks(in)
	if !errors.Is(err, unreadable) || !errors.Is(checksErr, unreadable) || err.Error() != checksErr.Error() {
		t.Errorf("Derive gives %v and deriveChecks %v; want one error that holds %v", err, checksErr, unreadable)
	}
	if checks != nil || state.Checks != nil || state.Statements != nil || state.Subject != (Point{}) {
		t.Errorf("beside the error, deriveChecks gives %+v and Derive %+v; want no state", checks, state)
	}
}
