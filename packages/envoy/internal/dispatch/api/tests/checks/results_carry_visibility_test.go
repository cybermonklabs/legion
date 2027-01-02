//go:build testhooks

package checks_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// A carry copies the run of the pass it copies, so it is read only by whom that pass is read by: a
// private child's pass of a check node, carried on its public parent, stays hidden from a caller who
// does not see the child's project. A carry of the parent's own pass is read by that caller.
func TestACarryOfACheckNodesPassIsReadByWhomThePassIsReadBy(t *testing.T) {
	t.Parallel()
	fixture := testserver.NewSightFixture(t)
	rig := checkNodeRig{t: t, handler: fixture.Rig.Handler, database: fixture.Rig.Database, project: apitest.SightSeen, issue: fixture.Seen.Issue}
	requirement := rig.requirement(rig.issue)
	fields := map[string]string{"negative_control": "Break the fixture and watch its check fail."}
	private := rig.check(rig.issue, "The command runs.", requirement, fields)
	public := rig.check(rig.issue, "The server answers.", requirement, fields)
	apitest.WriteHeadOf(t, rig.database, apitest.MarksOwnRepo, 70, rig.issue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	const hidden, shown = "the private child's run", "the parent's own run"
	rig.recorded(fixture.HiddenChild, apitest.ResultBody(private.Address, "pass", apitest.FormerA, map[string]any{"run": hidden}))
	rig.recorded(rig.issue, apitest.ResultBody(public.Address, "pass", apitest.FormerA, map[string]any{"run": shown}))
	apitest.WriteHeadOf(t, rig.database, apitest.MarksOwnRepo, 70, rig.issue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	for _, check := range []checkNodeAnswer{private, public} {
		carried := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/result-carries", map[string]any{
			"check": check.Address, "carried_from": apitest.FormerA, "commit": apitest.FormerB, "reason": "The check's inputs stayed identical.",
		}, "alice")
		if carried.Code != http.StatusCreated {
			t.Fatalf("carry the pass of %s: status=%d body=%s", check.Address, carried.Code, carried.Body.String())
		}
	}

	read := func(login, address string) (results int, body string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v2/issues/"+rig.issue+"/checks?check="+url.QueryEscape(address), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("read the checks as %s: status=%d body=%s", login, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items []struct {
				Results []struct{} `json:"results"`
			} `json:"items"`
		}](t, response)
		for _, check := range page.Items {
			results += len(check.Results)
		}
		return results, response.Body.String()
	}
	if results, body := read("alice", private.Address); results != 2 || !strings.Contains(body, hidden) {
		t.Fatalf("the parent's owner reads %d results of the private child's check, want the pass and its carry: %s", results, body)
	}
	if results, body := read(apitest.SightOutsider, private.Address); results != 0 || strings.Contains(body, hidden) {
		t.Errorf("a caller who does not see the child's project reads %d results of its check, want none, and never its run: %s", results, body)
	}
	if results, body := read(apitest.SightOutsider, public.Address); results != 2 || !strings.Contains(body, shown) {
		t.Errorf("that caller reads %d results of the parent's own check, want the pass and its carry: %s", results, body)
	}
}
