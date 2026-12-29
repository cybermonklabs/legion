package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type foundHeadRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	fake     *commitPullsFake
}

func (r foundHeadRig) passesAtAnUnknownCommit(t *testing.T, issue string, merged int) {
	t.Helper()
	closeCheckDocument(t, r.handler, issue, ciCheckBlock("k1", ciCheckOrdinary))
	writePullRequestHeads(t, r.database, pullRequestHead{repo: closeCheckRepo, number: merged, state: "merged", issue: issue, mergedAt: &mergedHeadsAt})
	closeCheckResult(t, r.handler, issue, "k1", "pass", headCommit)
}

func (r foundHeadRig) storesTheHead(t *testing.T, issue string, number, status int, send func() int) {
	t.Helper()
	r.fake.answers(openPullAt(number, issue))
	forgetCommitPullReads(t, r.served)
	const stored = `select count(*) from pull_request_heads where repo = $1 and number = $2 and issue_key = $3`
	if got := countRows(t, r.database, stored, closeCheckRepo, number, issue); got != 0 {
		t.Fatalf("the head of #%d is stored before the request", number)
	}
	if got := send(); got != status {
		t.Fatalf("status = %d, want %d", got, status)
	}
	if got := countRows(t, r.database, stored, closeCheckRepo, number, issue); got != 1 {
		t.Errorf("the request stored %d heads of #%d for %s, want one", got, number, issue)
	}
}

func TestEachIssueRouteStoresTheHeadThatItFinds(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
	rig := foundHeadRig{handler, database, served, fake}
	first := issueInRepository(t, handler, "FOUND", closeCheckRepo, "The first issue")
	for index, tc := range []struct {
		name, method, path string
		status             int
		body               func(key string) any
	}{
		{"a read of the checks", http.MethodGet, "/checks", http.StatusOK, func(string) any { return nil }},
		{"a result", http.MethodPost, "/results", http.StatusCreated, func(string) any { return resultBody("k1", "pass", headCommit, nil) }},
		{"a patch that closes", http.MethodPatch, "", http.StatusOK, func(string) any { return map[string]any{"status": "done"} }},
		{"a marked write that closes", http.MethodPost, "/status-writes", http.StatusOK, func(key string) any {
			return map[string]any{
				"status": "done", "write_id": uuid.NewString(),
				"expected_sequence": readMarkedIssueState(t, database, key).lastSeq,
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": first.Project, "title": tc.name, "spec": "A spec\n", "force": true}, "alice")
			requireTaken(t, "create the issue", created, http.StatusCreated)
			issue := decodeBody[model.Issue](t, created).Key
			rig.passesAtAnUnknownCommit(t, issue, 20+index)
			rig.storesTheHead(t, issue, 90+index, tc.status, func() int {
				response := dispatchRequest(t, handler, tc.method, "/api/v2/issues/"+issue+tc.path, tc.body(issue), "alice")
				t.Logf("%s %s: %s", tc.method, tc.path, response.Body)
				return response.Code
			})
		})
	}
}

func TestTheEndOfAnOutageStoresTheHeadThatItFinds(t *testing.T) {
	t.Parallel()
	github := newReadThroughStandIn(t, closeCheckRepo)
	broker := newBrokerTokenRigOn(t, testServerOptions{
		app: &auth.AppConfig{ClientID: "Iv1.test", PEM: github.pem}, githubAPIBase: github.upstream,
		issueCreateScope: true, outageIssueProjects: []string{brokerTestProject},
	})
	requireTaken(t, "create the project", dispatchRequest(t, broker.handler, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": brokerTestProject, "name": "Outage"}, "alice"), http.StatusCreated)
	setDefaultRepository(t, broker.handler, brokerTestProject, closeCheckRepo)
	caller := newBrokerCaller(t)
	broker.broker.Says("daemon", liveDaemonToken(caller.jkt))
	outage := &outageRig{brokerTokenRig: broker, caller: caller, path: "/api/v2/projects/" + brokerTestProject + "/legion-outages"}

	joined := outage.send(t, "found-join", outageJoin(1, 11, "A/x", "launch refused: no pod"))
	requireTaken(t, "open the outage", joined, http.StatusOK)
	issue := decodeBody[legionOutageRecord](t, joined).Issue
	rig := foundHeadRig{broker.handler, broker.database, broker.served, github.fake}
	rig.passesAtAnUnknownCommit(t, issue, 20)
	rig.storesTheHead(t, issue, 90, http.StatusOK, func() int {
		response := outage.send(t, "found-end", map[string]any{"action": "end", "item": 1, "effect": 13})
		t.Logf("end: %s", response.Body)
		return response.Code
	})
	closeCheckStatus(t, broker.database, issue, "done", true)
}
