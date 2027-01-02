//go:build testhooks

package closes_test

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type closeCensus struct {
	requests   apitest.AfterMergeRequests
	judgments  int32
	branchRead bool
	code       int
	inclusions int
}

type closeCredential struct {
	name   string
	source githubapp.RepositoryTokenSource
	pass   bool
}

func afterMergeReader(context.Context, string, string) (string, int64, time.Time, error) {
	return apitest.AfterMergeReadToken, 77, time.Now().Add(time.Hour), nil
}

var closeCredentials = []closeCredential{
	{name: "the GitHub App", pass: true},
	{name: "the results reader beside a merge window", source: afterMergeReader, pass: true},
	{name: "the results reader alone", source: afterMergeReader},
}

func (credential closeCredential) serve(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	deps := api.ServerDepsForTest(served)
	if credential.source != nil && credential.pass {
		deps.BranchPass = core.BranchPass{Runs: true, Repository: apitest.CloseRepo}
	}
	if deps.BranchPass.Runs != credential.pass {
		t.Fatalf("UNKNOWN: on %s the server's branch pass is %+v, want one that runs: %t", credential.name, deps.BranchPass, credential.pass)
	}
	served.Deps.Clock = clocktest.New(time.Now())
}

func lastBranchRead(t *testing.T, database *store.Store) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select read_at from repository_default_branches where repo = $1`, apitest.CloseRepo).Scan(&at); err != nil {
		t.Fatalf("read the last read of the default branch of %s: %v", apitest.CloseRepo, err)
	}
	return at
}

func readBranchAgo(t *testing.T, database *store.Store, ago time.Duration) {
	t.Helper()
	apitest.SeedExec(t, database, "the last read of the default branch",
		`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now() - $2::interval)
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at`, apitest.CloseRepo, ago)
	apitest.SeedExec(t, database, "the merge window's last read of the default branch",
		`update merge_window_repositories set read_at = now() - $2::interval where repo = $1`, apitest.CloseRepo, ago)
}

type closeCensusCase struct {
	name, verification, passAt string
	closes                     bool
}

const afterMergeCheck = ":::check{#k1 when=\"after_merge\"}\nThe merged code answers on the default branch.\n:::\n"

var closeCensusCases = []closeCensusCase{
	{name: "an after-merge check that passes at the merge", verification: afterMergeCheck, passAt: apitest.AfterMergeC1, closes: true},
	{name: "an after-merge check with no pass at the merge", verification: afterMergeCheck, passAt: apitest.AfterMergeC0},
	{name: "no Verification check", closes: true},
}

func censusClose(t *testing.T, credential closeCredential, tc closeCensusCase, readAgo time.Duration) closeCensus {
	t.Helper()
	rig := testserver.NewAfterMergeRigWithSource(t, credential.source)
	credential.serve(t, rig.Served)
	key := testserver.IssueInRepository(t, rig.Handler, apitest.AfterMergeProject, apitest.CloseRepo, "A close soon after its merge").Key
	if tc.verification != "" {
		apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+key, "verification.md", tc.verification)
	}
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 31, apitest.HeadCommit, key, "main", apitest.AfterMergeM)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseRepo, 31)
	rig.Github.Carry("main", apitest.AfterMergeC0, apitest.AfterMergeM, apitest.AfterMergeC1)
	rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)
	if tc.passAt != "" {
		rig.Record(t, key, "k1", "tester", "pass", tc.passAt)
	}
	readBranchAgo(t, rig.Database, readAgo)
	apitest.SeedExec(t, rig.Database, "the merge 90 minutes before the close",
		`update pull_request_heads set merged_at = now() - interval '90 minutes' where repo = $1 and number = 31`, apitest.CloseRepo)
	var judged atomic.Int32
	*api.ServerAfterCloseWorkflowReadForTest(rig.Served) = func(context.Context, string) { judged.Add(1) }
	before, read := rig.Github.Requests(), lastBranchRead(t, rig.Database)
	response := testwait.Receive(t, "the close", apitest.StartJSONRequest(t, t.Context(), rig.Handler, http.MethodPost, "/api/v2/issues/"+key+"/close",
		map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.ReadMarkedIssueState(t, rig.Database, key).LastSeq}))
	return closeCensus{requests: rig.Github.Requests().Since(before), judgments: judged.Load(), branchRead: lastBranchRead(t, rig.Database).After(read),
		code: response.Code}
}

func logCensus(t *testing.T, what string, waits, mains closeCensus) {
	t.Helper()
	t.Logf("CENSUS %s: where the merge waits: answer %d, %d requests (%d check reads, %d repository reads, %d credential requests), "+
		"branch read %t, judged %d times; main's path: answer %d, %d requests (%d check reads, %d repository reads, %d credential requests), "+
		"branch read %t, judged %d times", what,
		waits.code, waits.requests.All(), waits.requests.Checks, waits.requests.Repository, waits.requests.Credential, waits.branchRead, waits.judgments,
		mains.code, mains.requests.All(), mains.requests.Checks, mains.requests.Repository, mains.requests.Credential, mains.branchRead, mains.judgments)
}

// A close soon after its merge, while the merge waits for a read of its repository's default branch,
// sends no more GitHub requests than main's close, on each credential, and judges once. Main's path is
// the same close where the branch's last read is 10 minutes old, so nothing waits, as on main with its
// hourly read. Where a branch pass runs, the close reads the branch before its checks, and its check
// reader takes that answer instead of reading the repository again. A close with no after-merge check
// reads no repository on main, so there its read of the branch is the one that the merge owes its
// repository, which main's hourly pass makes instead. Where no pass runs, nothing waits and the close
// reads no branch, as on main. A close that its check alone refuses still reads the branch, and no
// more than main reads. The fixture answers no request 304, so GitHub charges each one.
func TestACloseSoonAfterItsMergeSendsNoMoreRequestsThanMains(t *testing.T) {
	t.Parallel()
	for _, credential := range closeCredentials {
		for _, tc := range closeCensusCases {
			t.Run(credential.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				waits := censusClose(t, credential, tc, 3*time.Hour)
				mains := censusClose(t, credential, tc, 10*time.Minute)
				logCensus(t, credential.name+" | "+tc.name, waits, mains)
				if mains.branchRead {
					t.Fatal("UNKNOWN: the close on main's path read the default branch, so it is not main's path")
				}
				if tc.verification != "" && mains.requests.Checks == 0 {
					t.Fatal("UNKNOWN: the close on main's path read no check from GitHub, so a second reading of its checks could not show")
				}
				want := http.StatusOK
				if !tc.closes {
					want = http.StatusConflict
				}
				if waits.code != want || mains.code != want {
					t.Fatalf("the close answered %d where its merge waits and %d on main's path, want %d", waits.code, mains.code, want)
				}
				if waits.branchRead != credential.pass {
					t.Errorf("the close whose merge waits read the default branch: %t, want %t", waits.branchRead, credential.pass)
				}
				if credential.pass && waits.requests.Repository != 1 {
					t.Errorf("the close whose merge waits read the repository %d times, want once: the read of its branch, whose answer its checks take",
						waits.requests.Repository)
				}
				var owed int64
				if credential.pass && tc.verification == "" {
					owed = 1
				}
				if waits.requests.Repository-owed > mains.requests.Repository || waits.requests.Checks > mains.requests.Checks ||
					waits.requests.Credential > mains.requests.Credential || waits.requests.All()-owed > mains.requests.All() {
					t.Errorf("the close whose merge waits sent %d requests besides %d owed reads of its branch (%d check reads, %d repository reads, "+
						"%d credential requests), over main's %d (%d, %d, %d)", waits.requests.All()-owed, owed, waits.requests.Checks,
						waits.requests.Repository, waits.requests.Credential, mains.requests.All(), mains.requests.Checks,
						mains.requests.Repository, mains.requests.Credential)
				}
				if waits.judgments != 1 || mains.judgments != 1 {
					t.Errorf("the close judged %d times where its merge waits and %d times on main's path, want once each", waits.judgments, mains.judgments)
				}
			})
		}
	}
}

func taskPlannedClose(t *testing.T, credential closeCredential, readAgo time.Duration) closeCensus {
	t.Helper()
	const (
		h1 = apitest.HeadCommit
		m1 = apitest.AfterMergeM
		h2 = apitest.NewHeadCommit
		r2 = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		m2 = "b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0"
		c  = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
	)
	rig, github := testserver.NewAfterMergeCloseRigWithSource(t, "VWAIT", credential.source)
	credential.serve(t, rig.Served)
	rig.ApproveVerification(t, afterMergeCheck)
	apitest.WantStatus(t, "plan the work", rig.PutPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		apitest.CloseTask("work", map[string]any{"merges": true}), apitest.CloseTask("ship", map[string]any{"merges": true})}}), http.StatusOK)
	pull := func(number int) string {
		return fmt.Sprintf(`{"repository":%q,"number":%d}`, apitest.CloseRepo, number)
	}
	rig.SeedAttemptAt(t, "work", uuid.NewString(), uuid.NewString(), pull(70), h1)
	rig.ProtectedMergeAt(t, 70, h1, m1)
	rig.SeedAttemptAt(t, "ship", uuid.NewString(), uuid.NewString(), pull(71), r2)
	rig.ProtectedMergeAt(t, 71, h2, m2)
	github.Hold(r2, h2)
	github.Carry("main", m1, m2, c)
	github.Hold(m1, c)
	github.Hold(m2, c)
	testserver.RecordAfterMerge(t, rig.Handler, rig.Issue, "k1", "tester", "pass", c)
	readBranchAgo(t, rig.Database, readAgo)
	apitest.SeedExec(t, rig.Database, "the second merge 90 minutes before the close",
		`update pull_request_heads set merged_at = now() - interval '90 minutes' where repo = $1 and number = 71`, apitest.CloseRepo)
	var judged atomic.Int32
	*api.ServerAfterCloseWorkflowReadForTest(rig.Served) = func(context.Context, string) { judged.Add(1) }
	before, read, proved := github.Requests(), lastBranchRead(t, rig.Database), github.ComparesOf(h2, r2)
	response := rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	return closeCensus{requests: github.Requests().Since(before), judgments: judged.Load(), branchRead: lastBranchRead(t, rig.Database).After(read),
		code: response.Code, inclusions: github.ComparesOf(h2, r2) - proved}
}

// A task-planned close whose second task reported a commit before its pull request's head learns
// only in the close that the merge includes that commit. Where that merge waits for a read of the
// default branch, the close counts the merge before it reads its checks, as its judgment does, so it
// reads the branch first, reads its checks once and judges once, on each credential, with no more
// requests than main's close.
func TestATaskPlannedCloseCountsTheMergeItProvesBeforeItReadsItsChecks(t *testing.T) {
	t.Parallel()
	for _, credential := range closeCredentials {
		t.Run(credential.name, func(t *testing.T) {
			t.Parallel()
			waits := taskPlannedClose(t, credential, 3*time.Hour)
			mains := taskPlannedClose(t, credential, 10*time.Minute)
			logCensus(t, credential.name+" | a task-planned close that proves its merge", waits, mains)
			if waits.inclusions != 1 || mains.inclusions != 1 {
				t.Fatalf("UNKNOWN: the close proved that the second merge includes the reported commit %d times where its merge waits and %d times on "+
					"main's path, want once each, so that each close learns that merge only as it closes", waits.inclusions, mains.inclusions)
			}
			if mains.branchRead || mains.requests.Checks <= int64(mains.inclusions) {
				t.Fatalf("UNKNOWN: the close on main's path read the branch: %t, and sent %d check reads besides its proof of the merge; want no read and some",
					mains.branchRead, mains.requests.Checks-int64(mains.inclusions))
			}
			if waits.code != http.StatusOK || mains.code != http.StatusOK {
				t.Fatalf("the close answered %d where its merge waits and %d on main's path, want 200", waits.code, mains.code)
			}
			if waits.branchRead != credential.pass {
				t.Errorf("the close whose merge waits read the default branch: %t, want %t", waits.branchRead, credential.pass)
			}
			if credential.pass && waits.requests.Repository != 1 {
				t.Errorf("the close whose merge waits read the repository %d times, want once: the read of its branch, whose answer its checks take",
					waits.requests.Repository)
			}
			if waits.requests.Repository > mains.requests.Repository || waits.requests.Checks > mains.requests.Checks ||
				waits.requests.Credential > mains.requests.Credential || waits.requests.All() > mains.requests.All() {
				t.Errorf("the close whose merge waits sent %d requests (%d check reads, %d repository reads, %d credential requests), over main's %d (%d, %d, %d)",
					waits.requests.All(), waits.requests.Checks, waits.requests.Repository, waits.requests.Credential,
					mains.requests.All(), mains.requests.Checks, mains.requests.Repository, mains.requests.Credential)
			}
			if waits.judgments != 1 || mains.judgments != 1 {
				t.Errorf("the close judged %d times where its merge waits and %d times on main's path, want once each", waits.judgments, mains.judgments)
			}
		})
	}
}
