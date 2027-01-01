//go:build testhooks

package going_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheReadsThatConfirmAnAbsenceAnswerARunAsThePerson(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{Sessions: map[string][]string{"s-live": nil}}
	w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) {
		options.EnvoyURL = testserver.RosterListenerURL(t, roster)
	})
	const project = "BERTH"
	issue := testserver.CreateTestIssue(t, w.Alice, project, "Berth plan for the winter")
	claim, args, err := issuekit.IssueClaimStatement(issue, &model.Actor{Kind: "session", ID: "s-gone"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Db.Pool.Exec(t.Context(), claim, args...); err != nil {
		t.Fatal(err)
	}
	listener, run := w.PlannerLease(t, w.Alice, "what is the agent doing on "+issue)
	step := 0
	read := func(path string, into any) {
		t.Helper()
		step++
		if err := json.Unmarshal(plannerRead(t, listener, run, step, path).Body, into); err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
	}
	var states struct {
		Items []struct {
			SessionID string `json:"session_id"`
		} `json:"items"`
	}
	read("/api/v2/agents/states?id=s-gone", &states)
	if len(states.Items) != 0 {
		t.Errorf("the states of s-gone, which the listener does not list, are %+v; want no row", states.Items)
	}
	var reached struct {
		Claim *struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
		} `json:"claim"`
		Reach *struct {
			HolderState string `json:"holder_state"`
		} `json:"reach"`
	}
	read("/api/v2/issues/"+issue+"?include=reach", &reached)
	if reached.Claim == nil || reached.Claim.Actor.ID != "s-gone" || reached.Reach == nil || reached.Reach.HolderState != "gone" {
		t.Errorf("the issue claimed by s-gone answers claim %+v and reach %+v; want s-gone judged gone", reached.Claim, reached.Reach)
	}
	var blocks struct {
		Blocks *[]string `json:"blocks"`
	}
	read("/api/v2/issues/"+issue+"?include=blocks", &blocks)
	if blocks.Blocks == nil || len(*blocks.Blocks) != 0 {
		t.Errorf("an issue that blocks nothing answers blocks %v; want []", blocks.Blocks)
	}
	var listed struct {
		Items []struct {
			Key string `json:"key"`
		} `json:"items"`
	}
	read("/api/v2/issues?key="+issue+"&limit=1", &listed)
	if len(listed.Items) != 1 || listed.Items[0].Key != issue {
		t.Errorf("the issues named by key are %+v; want %s", listed.Items, issue)
	}
	for _, count := range []struct {
		path  string
		total int
	}{
		{"/api/v2/issues?limit=1&offset=0&open=true&project=" + project, 1},
		{"/api/v2/issues?claim=unclaimed&limit=1&offset=0&open=true&project=" + project, 0},
		{"/api/v2/issues?limit=1&offset=0&open=true&project=" + project + "&route_status=live", 0},
	} {
		var counted struct {
			Total int `json:"total"`
		}
		read(count.path, &counted)
		if counted.Total != count.total {
			t.Errorf("%s counts %d; want %d", count.path, counted.Total, count.total)
		}
	}
}
