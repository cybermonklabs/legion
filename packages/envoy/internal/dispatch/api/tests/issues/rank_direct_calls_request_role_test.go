//go:build testhooks

package issues_test

import (
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writeAsRequest sends one write through name's route on a request pool. The answer to a refusal of the database is only
// "internal server error", so a failure shows the server's log, which has the database's words.
func writeAsRequest(t *testing.T, rig *testserver.PrivateProjectRig, name, method, path string, body map[string]any, want int) {
	t.Helper()
	var logged apitest.LogBuffer
	rig.Served.Deps.Logger = slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelError}))
	handler := routesOnRequests(t, rig.Database, rig.Served, name)
	if answer := apitest.DispatchRequest(t, handler, method, path, body, apitest.BrokerTestPerson); answer.Code != want {
		t.Fatalf("%s %s as %s: %d %s, want %d; the server logs %s", method, path, store.RequestRole, answer.Code, answer.Body.String(), want, logged.String())
	}
}

func orderedIssues(t *testing.T, rig *testserver.PrivateProjectRig, titles ...string) []string {
	t.Helper()
	keys := make([]string, len(titles))
	for index, title := range titles {
		keys[index] = rig.Issue(t, apitest.BrokerTestProject, title, nil)
		apitest.SetBoardRank(t, rig.Database, keys[index], string(rune('a'+index)))
	}
	apitest.SeedExec(t, rig.Database, "the issues are to do", `update issues set status = 'todo' where key = any($1)`, keys)
	return keys
}

func TestARequestCreatesAnIssueThatMovesAnOrder(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	keys := orderedIssues(t, rig, "Blocks the new issue", "Second")
	before := len(apitest.RankOrderPublications(t, rig.Database, apitest.BrokerTestProject))

	writeAsRequest(t, rig, "POST /api/v1/issues", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Waits for the first", "status": "todo", "blocked_by": keys[:1], "force": true,
	}, http.StatusCreated)

	if published := len(apitest.RankOrderPublications(t, rig.Database, apitest.BrokerTestProject)) - before; published != 1 {
		t.Errorf("the create published %d orders, want 1", published)
	}
}

func TestARequestChangesAnIssueThatMovesAnOrder(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	keys := orderedIssues(t, rig, "First", "Second")
	before := len(apitest.RankOrderPublications(t, rig.Database, apitest.BrokerTestProject))

	writeAsRequest(t, rig, "PATCH /api/v1/issues/{key}", http.MethodPatch, "/api/v1/issues/"+keys[1], map[string]any{"priority": 1}, http.StatusOK)

	if published := len(apitest.RankOrderPublications(t, rig.Database, apitest.BrokerTestProject)) - before; published != 1 {
		t.Errorf("the change published %d orders, want 1", published)
	}
}

// A merge delivers the issue of each pull request that was joined into it, and so moves the order of what waits for that issue.
func TestARequestFinalizesAPullRequestThatMovesAnOrder(t *testing.T) {
	t.Parallel()
	rig := newRankRig(t)
	apitest.EnablePlannedBlockerDelivery(t, rig.Database)
	joined := rig.Issue(t, apitest.BrokerTestProject, "Its pull requests are joined into another", nil)
	joining := rig.Issue(t, apitest.BrokerTestProject, "Its pull request merges", nil)
	rig.Issue(t, apitest.BrokerTestProject, "Waits for the joined issue", map[string]any{"blocked_by": []string{joined}})
	apitest.SeedExec(t, rig.Database, "the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, apitest.ProtectedDeliveryRepo, apitest.HeadCommit)
	apitest.SeedJoinedPulls(t, rig.Database, joined, &joining, true)
	apitest.SeedExec(t, rig.Database, "forget the orders staged so far", `delete from delivery_rank_order_wakes`)

	merged := apitest.MergedHeadsAt.Add(time.Minute)
	err := delivery.UpsertPullRequestHead(store.WithViewer(t.Context(), store.Viewer{Person: apitest.BrokerTestPerson, Sees: []string{apitest.BrokerTestProject}, Open: true}),
		storetest.Request(t, rig.Database).Pool, api.ServerDepsForTest(rig.Served).Events, apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: apitest.ProtectedDeliveryRepo, Number: 1360, HeadSHA: apitest.IntegrationCommit, HeadRef: "legion/join", BaseRef: "main",
			State: "merged", MergeCommitSHA: apitest.MergeCommit, IssueKey: &joining, AttributionComplete: true, AttributionSource: "title",
			VerifiedHeadRepository: apitest.ProtectedDeliveryRepo, MergedAt: &merged, EventAt: &merged, CheckedAt: &merged,
		}))
	if err != nil {
		t.Fatalf("finalize the pull request as %s: %v", store.RequestRole, err)
	}
	var staged int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from delivery_rank_order_wakes where project_key = $1`, apitest.BrokerTestProject).Scan(&staged); err != nil || staged != 1 {
		t.Errorf("the merge staged %d orders of the project whose issue waits (%v), want 1", staged, err)
	}
}
