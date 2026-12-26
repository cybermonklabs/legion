package api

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
)

type preparedCommitEvidenceRead struct {
	calls      int
	issue      string
	dropBranch bool
	mutated    bool
}

func (read *preparedCommitEvidenceRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) != 11 || data.Args[0] != "https://github.com/acme/widgets/pull/47" ||
		!strings.Contains(data.SQL, "s.n, s.key collate") {
		return ctx
	}
	read.calls++
	if read.calls == 3 && read.dropBranch {
		branches, ok := data.Args[3].([]string)
		messages, messagesOK := data.Args[4].([]string)
		if ok && slices.Contains(branches, read.issue) && messagesOK && len(messages) == 0 {
			// The final attribution sees the weak body mention but no longer sees
			// the branch match that made the earlier commit read unnecessary.
			data.Args[3] = []string{}
			read.mutated = true
		}
	}
	return ctx
}

func (*preparedCommitEvidenceRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPreparedPullCheckRefusesWhenFinalAttributionNeedsUnreadCommits(t *testing.T) {
	t.Parallel()
	read := &preparedCommitEvidenceRead{}
	tour := newRouteTourTracing(t, read)
	issue := tour.issue(t)
	rig := taskWorkflowRig{routeTour: tour, issue: issue, daemon: outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As}
	read.issue = issue.Key
	setDefaultRepository(t, tour.handler, legionProjectOf(issue.Key), preparedFixtureRepo)
	plan := createIssueDocument(t, tour.handler, issue.Key, "plan.md", "A legacy plan.")
	awaitSettled(t, tour.database, plan.ID)
	wantStatus(t, "record a legacy plan", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
		"tasks": []map[string]any{{"id": "d", "steps": []string{"reviewer"}}},
	}), http.StatusOK)
	branch := "legion/" + issue.Key + ".d"
	updated := time.Now().UTC().Truncate(time.Second)
	github := servePreparedPullGitHub(t, rig, branch, updated, preparedPullGitHubCase{})
	endpoint := "/repos/" + preparedFixtureRepo + "/pulls/47"
	tour.github.answer(http.MethodGet, endpoint, func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+preparedInstallToken {
			t.Errorf("named pull read used the wrong credential")
			http.Error(w, "wrong credential", http.StatusUnauthorized)
			return
		}
		github.named.Add(1)
		ref := func(branch, sha string) map[string]any {
			return map[string]any{"ref": branch, "sha": sha, "repo": map[string]string{"full_name": preparedFixtureRepo}}
		}
		err := json.NewEncoder(w).Encode(map[string]any{
			"number": 47, "state": "open", "title": "The saved work", "body": "The changes discussed in " + issue.Key + " are in this pull.",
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
			response := wantStatus(t, "check the prepared pull", rig.call(t, http.MethodPost, preparedPullRoute, rig.daemon, preparedPullBody(issue.Key)), http.StatusOK)
			answer := decodeBody[preparedPullCheckResult](t, response)
			if read.calls != 3 || read.mutated != tc.dropBranch || github.lists.Load() != beforeLists+2 || github.named.Load() != beforeNamed+2 {
				t.Fatalf("the probe did not reach the final attribution: reads %d, mutated %t, lists %d, named %d", read.calls, read.mutated, github.lists.Load()-beforeLists, github.named.Load()-beforeNamed)
			}
			if answer.Reason != tc.want || (answer.Pull != nil) != !tc.dropBranch {
				t.Fatalf("prepared answer = %s, want %s", response.Body, tc.want)
			}
		})
	}
}
