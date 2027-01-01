//go:build testhooks

package asks_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func clearAnswersOfRows(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		alter table asks drop constraint asks_answer_state_check, drop constraint asks_resolution_state_check;
		alter table asks disable trigger user;
		update asks set answer = null, resolution = null;
		alter table asks enable trigger user`); err != nil {
		t.Fatalf("clear the answers of the rows: %v", err)
	}
}

func askingProject(t *testing.T) (*testserver.BrokerTokenRig, apitest.ProjectFixture) {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, RecipientsAtCommit: true})
	rig.Database.TextVersionsReachMargin = apitest.AsOfReachMargin
	for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, "full", "")
	}
	return rig, testserver.SeedProject(t, rig, apitest.SightSeen, "Seen")
}

func answerLists(t *testing.T, rig *testserver.BrokerTokenRig, of answeredProject, pasts ...string) map[string]string {
	t.Helper()
	bodies := map[string]string{}
	read := func(target string) {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, apitest.SightControl)
		bodies[target] = apitest.WantStatus(t, "GET "+target, response, http.StatusOK).Body.String()
	}
	for _, lists := range [][]answerList{answerListsOfEveryProject, answerListsOf(of)} {
		for _, asked := range lists {
			if len(pasts) == 0 {
				read(asked.target)
			}
			for _, past := range pasts {
				if asked.atPast {
					read(testserver.WithAsOfValue(t, asked.target, past))
				}
			}
		}
	}
	return bodies
}

var ofThisRequest = regexp.MustCompile(`"(as_of|from|since|search_id)":"[^"]*"|"(age_seconds|took_ms)":[0-9]+`)

func requireSameLists(t *testing.T, before, after map[string]string) {
	t.Helper()
	for target, want := range before {
		want = ofThisRequest.ReplaceAllString(want, "")
		if got := ofThisRequest.ReplaceAllString(after[target], ""); got != want {
			at := 0
			for at < min(len(got), len(want)) && got[at] == want[at] {
				at++
			}
			t.Errorf("GET %s without the answers of the rows reads\n%.400s\nand with them\n%.400s", target, got[max(0, at-100):], want[max(0, at-100):])
		}
	}
}

func TestInboxAnswerFromTheGraph(t *testing.T) {
	t.Parallel()
	rig, project := askingProject(t)
	of := answerEveryWay(t, rig, project, "marshlantern")
	before := answerLists(t, rig, of)
	for target, ids := range map[string][]string{
		"/api/v1/asks/open?author_session=" + askingInBothProjects: {of.waiting, of.asked},
		"/api/v1/inbox": {of.waiting, of.asked},
		"/api/v1/issues/" + of.Issue + "/asks?state=all":                       {of.waiting, of.declined},
		"/api/v2/issues/" + of.Issue + "/asks?state=all&limit=200":             {of.waiting, of.declined},
		"/api/v2/issues/" + of.Issue + "/ask-threads?state=all&include=thread": {of.waiting, of.declined},
		"/api/v2/issues/" + of.Issue + "/tree":                                 {of.waiting, of.declined},
		"/api/v1/issues/" + of.reopened + "/asks?state=all":                    {of.asked},
		"/api/v1/agents/" + of.session + "/answers":                            {"marshlantern"},
		"/api/v2/agents/" + askingInBothProjects + "/answers":                  {"marshlantern"},
	} {
		for _, id := range ids {
			if !strings.Contains(before[target], id) {
				t.Errorf("GET %s does not hold %s: %.1500s", target, id, before[target])
			}
		}
	}

	clearAnswersOfRows(t, rig.Database)
	requireSameLists(t, before, answerLists(t, rig, of))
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
	clearAnswersOfRows(t, f.Database)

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
