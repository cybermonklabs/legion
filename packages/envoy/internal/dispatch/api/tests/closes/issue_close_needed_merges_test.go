//go:build testhooks

package closes_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type neededMergeRig struct {
	testserver.CloseRig
	repo, second string
	reads        atomic.Int32
	branch       atomic.Value
}

func newNeededMergeRig(t *testing.T) *neededMergeRig {
	t.Helper()
	r := &neededMergeRig{repo: "acme/project", second: "acme/second"}
	id, _ := apitest.TestPullIDs(r.repo, 0)
	r.branch.Store("main")
	options := testserver.ResultsGitHubOptions(t, map[string]bool{r.repo: true, r.second: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "behind" },
		apitest.GitHubRoute{Pattern: "GET /repos/" + r.repo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			r.reads.Add(1)
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":%q}`, id, r.repo, r.branch.Load().(string))
		}})
	broker := ciphertokentest.NewStubBroker(t)
	options.BrokerTokens = apitest.StubBrokerTokens(t, broker)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	tour := &testserver.RouteTour{Handler: handler, Database: database, Served: served, BrokerTokens: broker}
	issue := testserver.IssueInRepository(t, handler, "REPO", r.repo, "A verified close").Key
	caller := testserver.NewBrokerCaller(t)
	token := "a-close-daemon-token-REPO"
	tour.BrokerSays(token, testserver.LiveDaemonTokenOf(caller.Jkt, "REPO"))
	r.CloseRig = testserver.CloseRig{RouteTour: tour, Project: "REPO", Issue: issue, Daemon: testserver.TourCaller{Token: token, Broker: caller}}
	apitest.SeedExec(t, database, "a fresh read of the second repository",
		`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at`, r.second)
	return r
}

func (r *neededMergeRig) merged(t *testing.T, repo string, number int, head, merge string) {
	t.Helper()
	at := time.Now()
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	pull := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: head, HeadRef: fmt.Sprintf("legion/work-%d", number), BaseRef: "main",
		PullRepositoryID: repositoryID, PullRequestID: pullID, State: "merged", MergeCommitSHA: merge, MergedAt: &at, EventAt: &at,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), IssueKey: &r.Issue, AttributionComplete: true, AttributionSource: "title",
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), r.Database.Pool, api.ServerDepsForTest(r.Served).Events, pull); err != nil {
		t.Fatalf("record the merge of %s#%d: %v", repo, number, err)
	}
	apitest.VerifyFixturePullRepository(t, r.Database, repo, number)
}

func (r *neededMergeRig) renamedThreeHoursAgo(t *testing.T) {
	t.Helper()
	r.branch.Store("trunk")
	apitest.SeedExec(t, r.Database, "a read of the default branch three hours ago",
		`update repository_default_branches set read_at = now() - interval '3 hours' where repo = $1`, r.repo)
	deps := api.ServerDepsForTest(r.Served)
	before := r.reads.Load()
	if err := delivery.RefreshRepositoryBranches(t.Context(), r.Database.Pool, deps.Events, deps.GitHub); err != nil {
		t.Fatalf("run the pass of the default branches: %v", err)
	}
	if got, branch := r.reads.Load()-before, r.recordedBranch(t); got != 0 || branch != "main" {
		t.Fatalf("UNKNOWN: the pass read %s %d times and left its branch %s, want no read and main, so only the close can learn trunk", r.repo, got, branch)
	}
}

func (r *neededMergeRig) recordedBranch(t *testing.T) string {
	t.Helper()
	var branch string
	if err := r.Database.Pool.QueryRow(t.Context(), `select default_branch from repository_default_branches where repo = $1`, r.repo).Scan(&branch); err != nil {
		t.Fatalf("read the recorded default branch of %s: %v", r.repo, err)
	}
	return branch
}

func (r *neededMergeRig) wantHeldAfterItsRead(t *testing.T, code apicode.Code) {
	t.Helper()
	before := r.reads.Load()
	first := r.Close(t, r.Daemon, uuid.NewString(), r.Revision(t))
	t.Logf("the close answered %d and read %s %d times: %s", first.Code, r.repo, r.reads.Load()-before, first.Body.String())
	if got := r.reads.Load() - before; got != 1 || first.Code != http.StatusConflict {
		t.Fatalf("the close read %s %d times and answered %d %s, want one read and 409", r.repo, got, first.Code, first.Body.String())
	}
	before = r.reads.Load()
	testserver.WantCloseRefused(t, r.Close(t, r.Daemon, uuid.NewString(), r.Revision(t)), code)
	if got, branch, status := r.reads.Load()-before, r.recordedBranch(t), r.Status(t); got != 0 || branch != "trunk" || status == "done" {
		t.Fatalf("the repeated close read %s %d times, its branch is %s and the issue is %s, want no read, trunk and not done", r.repo, got, branch, status)
	}
}

const neededHead, neededMerge = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e", "4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"

// The default branch of a repository becomes trunk while Dispatch's record of it, three hours old,
// still says main, and then the fix of a defect merges into main. The close needs that merge, in a
// task that merges separately or not, so it waits for a read of the branch, learns trunk and stays
// open.
func TestAFixOfADefectThatMergedIntoTheOldDefaultBranchHoldsTheClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		merges bool
		code   apicode.Code
	}{
		{merges: false, code: apicode.CloseDefectOpen},
		{merges: true, code: apicode.CloseDeliveryMissing},
	} {
		t.Run(fmt.Sprintf("merges %t", tc.merges), func(t *testing.T) {
			t.Parallel()
			r := newNeededMergeRig(t)
			r.merged(t, r.second, 70, apitest.HeadCommit, apitest.MergeCommit)
			apitest.WantStatus(t, "plan the work", r.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
				apitest.CloseTask("work", map[string]any{"merges": true})}}), http.StatusOK)
			attempt, receipt := uuid.NewString(), uuid.NewString()
			r.SeedAttempt(t, "work", attempt, receipt, fmt.Sprintf(`{"repository":%q,"number":70}`, r.second))
			apitest.SeedExec(t, r.Database, "the defect", `insert into workflow_task_defects (issue_key, attempt, receipt) values ($1, $2, $3)`, r.Issue, attempt, receipt)
			apitest.WantStatus(t, "plan the fix", r.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
				apitest.CloseTask("work", map[string]any{"merges": true}),
				apitest.CloseTask("fix", map[string]any{"merges": tc.merges, "fixes_defect": receipt})}}), http.StatusOK)
			if response := r.Close(t, r.Daemon, uuid.NewString(), r.Revision(t)); response.Code == http.StatusOK {
				t.Fatalf("the close before the fix was taken: %s", response.Body.String())
			}
			r.SeedAttemptAt(t, "fix", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, r.repo), neededHead)
			r.renamedThreeHoursAgo(t)
			r.merged(t, r.repo, 71, neededHead, neededMerge)
			r.wantHeldAfterItsRead(t, tc.code)
		})
	}
}

// Two tasks merge into two repositories, and the second merge, into the old default branch of its
// repository, has the merge commit of the first or a commit of its own. The close needs each merge in
// its own repository, so in both cases it waits for a read of the second repository's branch, learns
// trunk and stays open.
func TestAMergeCommitInTwoRepositoriesWaitsInEach(t *testing.T) {
	t.Parallel()
	for name, merge := range map[string]string{"the same commit": apitest.MergeCommit, "another commit": neededMerge} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newNeededMergeRig(t)
			r.merged(t, r.second, 70, apitest.HeadCommit, apitest.MergeCommit)
			apitest.WantStatus(t, "plan both", r.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
				apitest.CloseTask("work", map[string]any{"merges": true}), apitest.CloseTask("port", map[string]any{"merges": true})}}), http.StatusOK)
			r.SeedAttempt(t, "work", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, r.second))
			r.SeedAttemptAt(t, "port", uuid.NewString(), uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":71}`, r.repo), neededHead)
			r.renamedThreeHoursAgo(t)
			r.merged(t, r.repo, 71, neededHead, merge)
			r.wantHeldAfterItsRead(t, apicode.CloseDeliveryMissing)
		})
	}
}
