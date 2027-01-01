//go:build testhooks

package going_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TestARepeatedStopGivesNoPlanThatItsOwnerNoLongerSees(t *testing.T) {
	t.Parallel()
	const project, before, after, key = "VAULT", "Private chart before the run", "Private chart after the run", "stop-the-private-run"
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Bob, project, before)
	apitest.SeedExec(t, w.Db, "make the target private", `update projects set owner = $1, visibility = 'private' where key = $2`, apitest.CommandWitnessBob, project)
	testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessAlice, "full", project)
	path, _ := w.Propose(t, "Rename the chart", apitest.E4Rename(t, issue, after))

	stop := func(status int) (body []byte, replayed bool) {
		t.Helper()
		answer := apitest.KeyedRequest(t, w.Alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, "", key)
		apitest.RequireCommandStatus(t, "stop the run", answer, status)
		return answer.Body.Bytes(), apitest.Replayed(answer)
	}
	first, replayed := stop(http.StatusOK)
	if replayed || !bytes.Contains(first, []byte(before)) || !bytes.Contains(first, []byte(after)) {
		t.Fatalf("the first stop (replayed %t) answers %s, want the plan with both titles", replayed, first)
	}
	if again, replayed := stop(http.StatusOK); !replayed || !bytes.Contains(again, []byte(before)) || !bytes.Contains(again, []byte(after)) {
		t.Errorf("a repeat by somebody who sees the project (replayed %t) answers %s, want the plan with both titles", replayed, again)
	}
	apitest.SeedExec(t, w.Db, "the owner of the run loses the project", `delete from project_access where project_key = $1 and principal = $2`, project, apitest.CommandWitnessAlice)
	again, replayed := stop(http.StatusNotFound)
	run := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path, nil, "")
	if code, _ := testserver.RefusalOf(t, run); !replayed || code != apicode.GoingRunNotFound.Name() || !apitest.JsonEqual(t, again, run.Body.String()) {
		t.Errorf("the repeat (replayed %t) answers %s, want %s, which a read of the run answers now: %s",
			replayed, again, apicode.GoingRunNotFound.Name(), run.Body.String())
	}
	for _, name := range []string{issue, before, after} {
		if bytes.Contains(again, []byte(name)) {
			t.Errorf("the repeat names %q of a project that the run's owner no longer sees: %s", name, again)
		}
	}
}

// A layer in front may already have read what the token sees, and the stop acts for the token's person.
func TestAPersonalTokenRepeatsAStop(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	token := testserver.TourBearer(tour.PersonToken)
	created := tour.Send(t, tour.RequireMounted(t, http.MethodPost, "/going-runs"),
		testserver.TourRequest{Body: map[string]string{"words": "Where does the run end?"}, As: token}, "")
	apitest.RequireTaken(t, "start a run", created, http.StatusCreated)
	run := testserver.TourRequest{
		Path: map[string]string{"id": apitest.DecodeBody[struct{ ID string }](t, created).ID},
		Body: map[string]string{"state": "stopped"}, As: token,
	}
	route := tour.RequireMounted(t, http.MethodPut, "/going-runs/{id}/state")
	stop := func() *httptest.ResponseRecorder {
		t.Helper()
		request := testserver.WithAdmittedCaller(t, tour.Served, tour.Request(t, route, run, "stop-by-token"))
		return tour.Serve(request.WithContext(core.WithRequestViewer(request.Context(), tour.Served.RequestReader(request))))
	}
	first := stop()
	apitest.RequireTaken(t, "stop the run", first, http.StatusOK)
	if again := stop(); !apitest.Replayed(again) || again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Errorf("the repeat answers %d %s, want the first answer %s", again.Code, again.Body.String(), first.Body.String())
	}
}
