//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type foundHeadRig struct {
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	fake     *apitest.CommitPullsFake
}

func (r foundHeadRig) passesAtAnUnknownCommit(t *testing.T, issue string, merged int) {
	t.Helper()
	apitest.CloseCheckDocument(t, r.handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WritePullRequestHeads(t, r.database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: merged, State: "merged", Issue: issue, MergedAt: &apitest.MergedHeadsAt})
	testserver.CloseCheckResult(t, r.handler, issue, "k1", "pass", apitest.HeadCommit)
}

func (r foundHeadRig) storesTheHead(t *testing.T, issue string, number, status int, send func() int) {
	t.Helper()
	r.fake.Answers(apitest.OpenPullAt(number, issue))
	testserver.ForgetCommitPullReads(t, r.served)
	const stored = `select count(*) from pull_request_heads where repo = $1 and number = $2 and issue_key = $3`
	if got := apitest.CountRows(t, r.database, stored, apitest.CloseCheckRepo, number, issue); got != 0 {
		t.Fatalf("the head of #%d is stored before the request", number)
	}
	if got := send(); got != status {
		t.Fatalf("status = %d, want %d", got, status)
	}
	if got := apitest.CountRows(t, r.database, stored, apitest.CloseCheckRepo, number, issue); got != 1 {
		t.Errorf("the request stored %d heads of #%d for %s, want one", got, number, issue)
	}
}

func TestEachIssueRouteStoresTheHeadThatItFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path string
		status             int
		body               func(t *testing.T, database *store.Store, key string) any
	}{
		{"a read of the checks", http.MethodGet, "/checks", http.StatusOK, func(*testing.T, *store.Store, string) any { return nil }},
		{"a result", http.MethodPost, "/results", http.StatusCreated, func(*testing.T, *store.Store, string) any {
			return apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
		}},
		{"a patch that closes", http.MethodPatch, "", http.StatusOK, func(*testing.T, *store.Store, string) any { return map[string]any{"status": "done"} }},
		{"a marked write that closes", http.MethodPost, "/status-writes", http.StatusConflict, func(t *testing.T, database *store.Store, key string) any {
			return map[string]any{
				"status": "done", "write_id": uuid.NewString(),
				"expected_sequence": apitest.ReadMarkedIssueState(t, database, key).LastSeq,
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, fake := testserver.ReadThroughGitHub(t, apitest.CloseCheckRepo)
			rig := foundHeadRig{handler, database, served, fake}
			issue := testserver.IssueInRepository(t, handler, "FOUND", apitest.CloseCheckRepo, tc.name).Key
			rig.passesAtAnUnknownCommit(t, issue, 20)
			send := func() int {
				response := apitest.DispatchRequest(t, handler, tc.method, "/api/v2/issues/"+issue+tc.path, tc.body(t, database, issue), "alice")
				t.Logf("%s %s: %s", tc.method, tc.path, response.Body)
				if response.Code == http.StatusConflict && apitest.ResponseCode(t, response) != "ISSUE_CHANGED" {
					t.Errorf("the write is refused with %s, want ISSUE_CHANGED", response.Body)
				}
				return response.Code
			}
			rig.storesTheHead(t, issue, 90, tc.status, send)
			if tc.status == http.StatusConflict {
				if got := send(); got != http.StatusOK {
					t.Errorf("the write at the issue's new sequence answers %d, want %d", got, http.StatusOK)
				}
			}
		})
	}
}

func TestTheEndOfAnOutageStoresTheHeadThatItFinds(t *testing.T) {
	t.Parallel()
	github := testserver.NewReadThroughStandIn(t, apitest.CloseCheckRepo)
	broker := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: github.Pem}, GithubAPIBase: github.Upstream,
		IssuesTestOptions: apitest.IssuesTestOptions{IssueCreateScope: true, OutageIssueProjects: []string{apitest.BrokerTestProject}},
	})
	apitest.RequireTaken(t, "create the project", apitest.DispatchRequest(t, broker.Handler, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": apitest.BrokerTestProject, "name": "Outage"}, "alice"), http.StatusCreated)
	testserver.SetDefaultRepository(t, broker.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	caller := testserver.NewBrokerCaller(t)
	broker.Broker.Says("daemon", testserver.LiveDaemonToken(caller.Jkt))
	outage := testserver.NewOutageRigOn(broker, caller)

	joined := outage.Send(t, "found-join", apitest.OutageJoin(1, 11, "A/x", "launch refused: no pod"))
	apitest.RequireTaken(t, "open the outage", joined, http.StatusOK)
	issue := apitest.DecodeBody[core.LegionOutageRecordForTest](t, joined).Issue
	rig := foundHeadRig{broker.Handler, broker.Database, broker.Served, github.Fake}
	rig.passesAtAnUnknownCommit(t, issue, 20)
	rig.storesTheHead(t, issue, 90, http.StatusOK, func() int {
		response := outage.Send(t, "found-end", map[string]any{"action": "end", "item": 1, "effect": 13})
		t.Logf("end: %s", response.Body)
		return response.Code
	})
	apitest.CloseCheckStatus(t, broker.Database, issue, "done", true)
}
