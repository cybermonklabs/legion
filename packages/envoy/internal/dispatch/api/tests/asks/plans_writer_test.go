//go:build testhooks

package asks_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

func TestARatingIsTheDaemonsAlone(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	retro := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, retro, apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("LEG"), 1), map[string]any{"started_at": apitest.StepStart}))
	rating := map[string]any{"rating": 4, "rating_reason": "The plan fit the work."}

	for _, id := range []string{retro, uuid.NewString()} {
		path := "/api/v1/issues/" + issue + "/steps/" + id + "/rating"
		person := apitest.DispatchRequest(t, handler, http.MethodPut, path, apitest.WithFields(apitest.RetroIdentity(nil, 1), rating), "alice")
		apitest.ExpectRefusal(t, "a person's rating of "+id, person, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
		for _, session := range []string{core.LegionDaemonSessionPrefixForTest + "OTHER", "ses_agent"} {
			refused := apitest.PutRating(t, handler, issue, id, apitest.WithFields(apitest.RetroIdentity(map[string]any{"kind": "session", "id": session}, 1), rating))
			apitest.ExpectRefusal(t, "a rating of "+id+" as "+session, refused, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
		}
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != retro || steps[0].Rating != nil || steps[0].RatingReason != nil {
		t.Fatalf("the refused ratings left %s, want the one retro %s, unrated", apitest.AsJSON(t, steps), retro)
	}

	rated := apitest.PutRatingOK(t, handler, issue, retro, apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("LEG"), 1), rating))
	if rated.Rating == nil || *rated.Rating != 4 || rated.RatingReason == nil || *rated.RatingReason != "The plan fit the work." {
		t.Fatalf("the daemon's rating answers %s, want the retro rated 4 with its reason", apitest.AsJSON(t, rated))
	}
}

type exactLogin struct{}

func (exactLogin) Login(r *http.Request) (string, error) {
	if login := r.Header.Get("X-Dispatch-User"); login != "" {
		return login, nil
	}
	return "", identity.ErrNoIdentity
}

func TestTheDaemonsIDIsNoWriterButAsASession(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{Identity: exactLogin{}})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	writer := core.LegionDaemonSessionPrefixForTest + "LEG"
	plan, retro, run := uuid.NewString(), uuid.NewString(), uuid.NewString()
	rating := apitest.WithFields(apitest.RetroIdentity(nil, 1), map[string]any{"rating": 2, "rating_reason": "The plan was thin."})
	variant := apitest.WithFields(apitest.StepIdentity(nil), map[string]any{"experiment": "planning", "variant": "b"})

	planned := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/plans/"+plan, apitest.DefaultPlanBody(nil, 1), writer)
	apitest.ExpectRefusal(t, "a plan of a person named "+writer, planned, http.StatusForbidden, contracts.StepWriterCode, writer, issue)
	rated := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+retro+"/rating", rating, writer)
	apitest.ExpectRefusal(t, "a rating of a person named "+writer, rated, http.StatusForbidden, contracts.StepWriterCode, writer, issue)
	drawn := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/issues/"+issue+"/steps/"+run+"/experiment", variant, writer)
	apitest.ExpectRefusal(t, "a variant of a person named "+writer, drawn, http.StatusForbidden, contracts.StepWriterCode, writer, issue)
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused writes left %d records, want none", len(steps))
	}
	if apitest.HoldsPlan(t, handler, issue) {
		t.Fatalf("the refused writes left a plan of %s, want none", issue)
	}

	apitest.PutPlanRecordOK(t, handler, issue, plan, apitest.DefaultPlanBody(apitest.DaemonSessionOf("LEG"), 1))
	apitest.PutRatingOK(t, handler, issue, retro, apitest.WithFields(rating, map[string]any{"actor": apitest.DaemonSessionOf("LEG")}))
	if written := apitest.PutExperiment(t, handler, issue, run, apitest.WithFields(variant, map[string]any{"actor": apitest.DaemonSessionOf("LEG")})); written.Code != http.StatusOK {
		t.Fatalf("the daemon's variant of %s: status=%d body=%s, want 200", run, written.Code, written.Body.String())
	}
}

// A person and an unproven caller naming a different daemon cannot write the issue's plan.
// An authorized proven daemon can write a closed issue, but not a missing one. A successful
// write answers the stored plan without appending an event to the issue stream.
func TestAPlanWriteIsTheDaemonsAlone(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issues := apitest.CreateListedIssues(t, handler, "LEG", 2)
	issue, closed := issues[0], issues[1]
	path := "/api/v1/issues/" + issue + "/plans/"

	person := apitest.DispatchRequest(t, handler, http.MethodPut, path+uuid.NewString(), apitest.DefaultPlanBody(nil, 1), "alice")
	apitest.ExpectRefusal(t, "a person's plan", person, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
	other := apitest.SessionRequest(t, handler, http.MethodPut, path+uuid.NewString(), apitest.DefaultPlanBody(apitest.DaemonSessionOf("OTHER"), 1))
	apitest.ExpectRefusal(t, "another daemon's plan", other, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG")
	missing := apitest.PutPlanRecord(t, handler, "LEG-999", uuid.NewString(), apitest.DefaultPlanBody(apitest.DaemonSessionOf("LEG"), 1))
	apitest.ExpectRefusal(t, "a plan of LEG-999", missing, http.StatusForbidden, "PROJECT_SCOPE", "LEG")

	before := apitest.IssueEventTypes(t, handler, issue)
	id := uuid.NewString()
	written := apitest.PutPlanRecordOK(t, handler, issue, id, apitest.DefaultPlanBody(apitest.DaemonSessionOf("LEG"), 1))
	if written.ID != id || written.Issue != issue || written.Generation != 1 || written.Source != "default" ||
		written.ArtifactID != nil || written.Version != nil || len(written.Tasks) != 1 || !slices.Equal(written.Tasks[0].Steps, apitest.DefaultStepLine) {
		t.Fatalf("the plan write answers %s, want the default plan of %s", apitest.AsJSON(t, written), issue)
	}
	if after := apitest.IssueEventTypes(t, handler, issue); !slices.Equal(before, after) {
		t.Fatalf("the issue's events went from %v to %v, want no event of the issue for a plan write", before, after)
	}

	apitest.CloseIssue(t, handler, closed)
	apitest.PutPlanRecordOK(t, handler, closed, uuid.NewString(), apitest.DefaultPlanBody(apitest.DaemonSessionOf("LEG"), 1))
}
