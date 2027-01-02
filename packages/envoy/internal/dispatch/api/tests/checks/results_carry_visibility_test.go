//go:build testhooks

package checks_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A carry copies the run of the pass it copies, so it is read only by whom that pass is read by: a
// private child's pass of a check node or of a block of a document, carried on its public parent,
// stays hidden from a caller who does not see the child's project, with row security off and on. A
// carry of the parent's own pass is read by that caller.
func TestACarriedPassIsReadByWhomThePassIsReadBy(t *testing.T) {
	t.Parallel()
	fixture := routedrives.NewSightFixture(t)
	rig := checkNodeRig{t: t, handler: fixture.Rig.Handler, database: fixture.Rig.Database, project: apitest.SightSeen, issue: fixture.Seen.Issue}
	requirement := rig.requirement(rig.issue)
	fields := map[string]string{"negative_control": "Break the fixture and watch its check fail."}
	node := rig.check(rig.issue, "The command runs.", requirement, fields)
	public := rig.check(rig.issue, "The server answers.", requirement, fields)
	apitest.UploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "verification.md", apitest.TwoChecks)
	apitest.WriteHeadOf(t, rig.database, apitest.MarksOwnRepo, 70, rig.issue, apitest.PrEventOf("opened", apitest.FormerA, 0))
	const hidden, shown = "the private child's run", "the parent's own run"
	private := []struct{ name, check string }{{"a check node", node.Address}, {"a block of a document", "k1"}}
	for _, check := range private {
		rig.recorded(fixture.HiddenChild, apitest.ResultBody(check.check, "pass", apitest.FormerA, map[string]any{"run": hidden}))
	}
	rig.recorded(rig.issue, apitest.ResultBody(public.Address, "pass", apitest.FormerA, map[string]any{"run": shown}))
	apitest.WriteHeadOf(t, rig.database, apitest.MarksOwnRepo, 70, rig.issue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	for _, check := range []string{node.Address, "k1", public.Address} {
		carried := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/result-carries", map[string]any{
			"check": check, "carried_from": apitest.FormerA, "commit": apitest.FormerB, "reason": "The check's inputs stayed identical.",
		}, "alice")
		if carried.Code != http.StatusCreated {
			t.Fatalf("carry the pass of %s: status=%d body=%s", check, carried.Code, carried.Body.String())
		}
	}

	read := func(login, check string) (results int, body string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet,
			"/api/v2/issues/"+rig.issue+"/checks?check="+url.QueryEscape(check), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("read the checks as %s: status=%d body=%s", login, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items []struct {
				Results []struct{} `json:"results"`
			} `json:"items"`
		}](t, response)
		for _, item := range page.Items {
			results += len(item.Results)
		}
		return results, response.Body.String()
	}
	for _, state := range []string{"row security is off", "row security is on"} {
		if state == "row security is on" {
			storetest.TurnRowSecurityOn(t, rig.database)
		}
		for _, check := range private {
			if results, body := read("alice", check.check); results != 2 || !strings.Contains(body, hidden) {
				t.Fatalf("%s, %s: the parent's owner reads %d results of the private child's check, want the pass and its carry: %s", state, check.name, results, body)
			}
			if results, body := read(apitest.SightOutsider, check.check); results != 0 || strings.Contains(body, hidden) {
				t.Errorf("%s, %s: a caller who does not see the child's project reads %d results, want none, and never its run: %s", state, check.name, results, body)
			}
		}
		if results, body := read(apitest.SightOutsider, public.Address); results != 2 || !strings.Contains(body, shown) {
			t.Errorf("%s: that caller reads %d results of the parent's own check, want the pass and its carry: %s", state, results, body)
		}
	}
}
