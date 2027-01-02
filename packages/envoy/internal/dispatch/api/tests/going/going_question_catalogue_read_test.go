//go:build testhooks

package going_test

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"strings"
	"testing"
)

func TestAQuestionNoHandWrittenReadCoversIsAnsweredFromTheCataloguesRoute(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable")
	writer := &apitest.RecordedWriter{Answer: "Alice owns FERRY."}
	testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{
		Yes: []string{"records"},
		Picks: map[string]string{"read_group": "projects", "route": "GET /api/v2/projects/{key}/access",
			"path:key": apitest.CommandWitnessProject},
	}, "", testserver.AgentWrites(writer))
	run := w.Settled(t, w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "who may see the " + apitest.CommandWitnessProject + " project, and who changes that", Line: "ask", Level: "fast"}))
	if run.State != "done" {
		t.Fatalf("the question ended %s %q, want done", run.State, testserver.StopReason(run))
	}
	facts := writer.Since(0)
	for _, want := range []string{"Read who may see the project and who changes that (" + apitest.CommandWitnessProject + ")", "visibility: ", "owner: "} {
		if !strings.Contains(facts, want) {
			t.Errorf("the writer was not given %q from the access read:\n%s", want, facts)
		}
	}
	if strings.Contains(facts, "Dispatch holds no item on this") {
		t.Errorf("the writer was told Dispatch holds nothing on a question its catalogue answers:\n%s", facts)
	}
}
