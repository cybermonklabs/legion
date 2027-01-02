//go:build testhooks

package going_test

import (
	"testing"

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func TestAnyReadScratchAnAnswerThatOpensWithARuleKeepsItsRule(t *testing.T) {
	t.Parallel()
	for name, opening := range map[string]string{"a rule": "", "a mark and a rule": "\ufeff"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
			writer := &apitest.RecordedWriter{Answer: opening + "---\nRelease note: the ferry ramp no longer sticks in frost ([" + issue + "](1))."}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"beyond", question.Drafts}}, "",
				testserver.AgentWrites(writer))
			path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "draft a release note for " + issue, Line: "do"})
			w.Reaches(t, path, "done")
			want := opening + "\n---\nRelease note: the ferry ramp no longer sticks in frost ([" + issue + "](dispatch://" + issue + "))."
			if got := w.Replies(t, path); got != want {
				t.Errorf("the reply is stored as %q, want %q", got, want)
			}
		})
	}
}
