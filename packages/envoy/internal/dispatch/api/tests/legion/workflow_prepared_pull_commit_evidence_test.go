//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type preparedCommitEvidenceRead struct {
	calls      int
	issue      string
	dropBranch bool
	mutated    bool
}

// preparedAttributionQuery marks the one-pull attribution query by its SQL text: its candidates'
// order and its branch keys as $4 (commit keys follow as $5). Its argument count grows with each
// identity the query holds a pull request by, so the count does not name it.
var preparedAttributionQuery = []string{`s.n, s.key collate`, `unnest($4::text[]) with ordinality b(key, n)`}

func (read *preparedCommitEvidenceRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	read.see(data.SQL, data.Args)
	return ctx
}

func (read *preparedCommitEvidenceRead) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		read.see(queued.SQL, queued.Arguments)
	}
	return ctx
}

func (*preparedCommitEvidenceRead) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (*preparedCommitEvidenceRead) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (read *preparedCommitEvidenceRead) see(sql string, args []any) {
	if len(args) < 5 || args[0] != "https://github.com/acme/widgets/pull/47" {
		return
	}
	for _, marker := range preparedAttributionQuery {
		if !strings.Contains(sql, marker) {
			return
		}
	}
	read.calls++
	if read.calls == 3 && read.dropBranch {
		branches, ok := args[3].([]string)
		messages, messagesOK := args[4].([]string)
		if ok && slices.Contains(branches, read.issue) && messagesOK && len(messages) == 0 {
			args[3] = []string{}
			read.mutated = true
		}
	}
}

func (*preparedCommitEvidenceRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPreparedPullCheckRefusesWhenFinalAttributionNeedsUnreadCommits(t *testing.T) {
	t.Parallel()
	read := &preparedCommitEvidenceRead{}
	tour := testserver.NewRouteTourTracing(t, read)
	issue := tour.Issue(t)
	rig := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	read.issue = issue.Key
	servePreparedRepositoryRead(rig)
	testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(issue.Key), apitest.PreparedFixtureRepo)
	plan := testserver.CreateIssueDocument(t, tour.Handler, issue.Key, "plan.md", "A legacy plan.")
	testserver.AwaitSettled(t, tour.Database, plan.ID)
	apitest.WantStatus(t, "record a legacy plan", rig.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.Daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"reviewer"}}},
	}), http.StatusOK)
	branch := "legion/" + issue.Key + ".d"
	updated := time.Now().UTC().Truncate(time.Second)
	github := servePreparedPullGitHub(t, rig, branch, updated, preparedPullGitHubCase{})
	endpoint := "/repos/" + apitest.PreparedFixtureRepo + "/pulls/47"
	tour.Github.Answer(http.MethodGet, endpoint, func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+preparedInstallToken {
			t.Errorf("named pull read used the wrong credential")
			http.Error(w, "wrong credential", http.StatusUnauthorized)
			return
		}
		github.named.Add(1)
		ref := func(branch, sha string) map[string]any {
			return map[string]any{"ref": branch, "sha": sha, "repo": map[string]any{"id": preparedRepositoryID, "full_name": apitest.PreparedFixtureRepo}}
		}
		err := json.NewEncoder(w).Encode(map[string]any{
			"id": apitest.TestPullID(preparedRepositoryID, 47), "number": 47, "state": "open", "title": "The saved work", "body": "The changes discussed in " + issue.Key + " are in this pull.",
			"user": map[string]string{"login": "worker"}, "html_url": "https://github.com/acme/widgets/pull/47", "updated_at": updated,
			"head": ref(branch, preparedFixtureHead), "base": ref("main", preparedMovedHead),
		})
		if err != nil {
			t.Errorf("write the named pull evidence: %v", err)
		}
	})
	for _, tc := range []struct {
		name       string
		dropBranch bool
		want       string
	}{
		{name: "stable branch attribution", want: "prepared"},
		{name: "weak attribution on the final read", dropBranch: true, want: "pull_not_owned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read.calls, read.dropBranch, read.mutated = 0, tc.dropBranch, false
			beforeLists, beforeNamed := github.lists.Load(), github.named.Load()
			response := apitest.WantStatus(t, "check the prepared pull", rig.Call(t, http.MethodPost, apitest.PreparedPullRoute, rig.Daemon, apitest.PreparedPullBody(issue.Key)), http.StatusOK)
			answer := apitest.DecodeBody[api.PreparedPullCheckResultForTest](t, response)
			if read.calls != 3 || read.mutated != tc.dropBranch || github.lists.Load() != beforeLists+2 || github.named.Load() != beforeNamed+2 {
				t.Fatalf("the probe did not reach the final attribution: reads %d, mutated %t, lists %d, named %d", read.calls, read.mutated, github.lists.Load()-beforeLists, github.named.Load()-beforeNamed)
			}
			if answer.Reason != tc.want || (answer.Pull != nil) != !tc.dropBranch {
				t.Fatalf("prepared answer = %s, want %s", response.Body, tc.want)
			}
		})
	}
}
