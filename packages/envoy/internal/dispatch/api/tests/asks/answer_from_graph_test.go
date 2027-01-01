//go:build testhooks

package asks_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

func askingProject(t *testing.T) (*testserver.BrokerTokenRig, apitest.ProjectFixture) {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, RecipientsAtCommit: true})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	return rig, testserver.SeedProject(t, rig, apitest.SightSeen, "Seen")
}

func TestReopenedIssueIsRepairedFromTheGraph(t *testing.T) {
	t.Parallel()
	f := testserver.NewRepairFixtureWith(t, time.Hour, nil, "", nil)
	issue := apitest.CreateInteractionIssue(t, f.Handler, "TEST", "Reopened by an older release", apitest.CloseDecision)
	withdrawn, declined := apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which region?"), apitest.CreateSessionAsk(t, f.Handler, issue.Key, "Which day?")
	apitest.WantStatus(t, "decline", apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+declined+"/decline", map[string]any{"note": "Not now."}, "alice"), http.StatusOK)
	handled := testserver.HandledIssueWakes(t, f, issue.Key)
	apitest.WantStatus(t, "close", apitest.DispatchRequest(t, f.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice"), http.StatusOK)
	testserver.AwaitIssueWake(t, f, issue.Key, handled)
	testserver.ReopenWithoutRestoring(t, f, issue.Key, "in_progress", model.Actor{Kind: "user", ID: "bob"})
	facts.EmptyAnswers(t, f.Database.Pool)

	if repair := testserver.RepairNow(t, f); repair.Restored == 0 || repair.Withdrawn != 0 {
		t.Errorf("the repair did %+v, want it to open the withdrawn questions again", repair)
	}
	if got := testserver.ReadBlockAsk(t, f.Handler, withdrawn); got.State != "open" || got.Resolution != nil {
		t.Errorf("the withdrawn question reads %s with %+v, want it open", got.State, got.Resolution)
	}
	if got := testserver.ReadBlockAsk(t, f.Handler, declined); got.State != "resolved" || got.Resolution == nil || got.Resolution.Kind != model.AskResolutionDeclined {
		t.Errorf("the declined question reads %s with %+v, want it declined", got.State, got.Resolution)
	}
}
