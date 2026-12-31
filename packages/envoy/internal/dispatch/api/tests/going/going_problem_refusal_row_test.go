//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
)

func TestAProblemRouteThatRefusesAPlannedChangeGivesTheRowItsCodeAndWords(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	child, grandchild := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry work"), w.FileIssue(t, "Pier work")
	apitest.SeedExec(t, w.Db, "put the pier issue under the ferry issue", `update issues set parent_key = $1 where key = $2`, child, grandchild)
	move := map[string]any{"parent": grandchild}
	direct := apitest.DispatchRequest(t, w.Alice, http.MethodPatch, "/api/v2/issues/"+child, move, "alice")
	refused := apitest.DecodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, direct)
	if direct.Code < http.StatusBadRequest || direct.Header().Get("Content-Type") != "application/problem+json" || refused.Code == "" || refused.Error == "" {
		t.Fatalf("control: the route answers %d %s %s, want a problem that names its code", direct.Code, direct.Header().Get("Content-Type"), direct.Body.String())
	}
	path, _ := w.Propose(t, "move it", apitest.CommandCall(t, http.MethodPatch, "/api/v2/issues/"+child, move))
	apitest.RequireCommandStatus(t, "approve the move", w.Review(t, path, w.ReadPlan(t, path), apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	w.PlannerCarriesOut(t, lastTryAtOnce)
	w.Reaches(t, path, "done")
	if row := w.ReadPlan(t, path).Rows[0]; row.State != "failed" || row.Reason != refused.Error {
		t.Fatalf("the plan's row reads %s %q, want failed %q", row.State, row.Reason, refused.Error)
	}
	landings, err := goingplan.Landings(t.Context(), w.Db.Pool, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
	if err != nil || len(landings) != 1 {
		t.Fatalf("the run's landings: %d, %v; want one", len(landings), err)
	}
	var kept struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if err := json.Unmarshal(landings[0].Answer.Body, &kept); err != nil || kept.Code != refused.Code || kept.Message != refused.Error {
		t.Fatalf("the row keeps %s (%v), want code %s and words %q", landings[0].Answer.Body, err, refused.Code, refused.Error)
	}
}
