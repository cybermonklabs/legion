package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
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

// TestEachIssueRouteStoresTheHeadThatItFinds gives each route a server of its own: Dispatch asks GitHub for no commit that is
// the stored head of a pull request already, another issue's too.
func TestEachIssueRouteStoresTheHeadThatItFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, method, path string
		status             int
		body               func(t *testing.T, database *store.Store, key string) any
	}{
		{"a read of the checks", http.MethodGet, "/checks", http.StatusOK, func(*testing.T, *store.Store, string) any { return nil }},
		{"a result", http.MethodPost, "/results", http.StatusCreated, func(*testing.T, *store.Store, string) any { return resultBody("k1", "pass", headCommit, nil) }},
		{"a patch that closes", http.MethodPatch, "", http.StatusOK, func(*testing.T, *store.Store, string) any { return map[string]any{"status": "done"} }},
		// The check of the close stores the head, and its attribution is an event of the issue: the sequence that the caller
		// read is not the last one any more when the write is judged.
		{"a marked write that closes", http.MethodPost, "/status-writes", http.StatusConflict, func(t *testing.T, database *store.Store, key string) any {
			return map[string]any{
				"status": "done", "write_id": uuid.NewString(),
				"expected_sequence": readMarkedIssueState(t, database, key).lastSeq,
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served, fake := readThroughGitHub(t, closeCheckRepo)
			rig := foundHeadRig{handler, database, served, fake}
			issue := issueInRepository(t, handler, "FOUND", closeCheckRepo, tc.name).Key
			rig.passesAtAnUnknownCommit(t, issue, 20)
			send := func() int {
				response := dispatchRequest(t, handler, tc.method, "/api/v2/issues/"+issue+tc.path, tc.body(t, database, issue), "alice")
				t.Logf("%s %s: %s", tc.method, tc.path, response.Body)
				if response.Code == http.StatusConflict && responseCode(t, response) != "ISSUE_CHANGED" {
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
