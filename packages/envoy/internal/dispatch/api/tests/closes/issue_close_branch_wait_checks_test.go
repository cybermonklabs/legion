//go:build testhooks

package closes_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closeAfterMerge is what one close without a reason sent GitHub, how often it judged the close, and
// whether it read the repository's default branch (the stored read moved).
type closeAfterMerge struct {
	requests   apitest.AfterMergeRequests
	judgments  int32
	branchRead bool
}

// closeSoonAfterItsMerge closes, in a fresh rig on source's credential (nil is the App), an issue
// whose merge came 90 minutes before the close, where the last read of the repository's default
// branch began readAgo before the close. The server's clock stands still, so no answer of GitHub
// grows too old for the close (core.CloseSampleAge) and makes it read its checks again on either path.
func closeSoonAfterItsMerge(t *testing.T, source githubapp.RepositoryTokenSource, readAgo time.Duration) closeAfterMerge {
	t.Helper()
	rig := closeDeployRig{testserver.NewCloseDeployRigWithSource(t, source, "", true, true)}
	rig.Served.Deps.Clock = clocktest.New(time.Now())
	apitest.SeedExec(t, rig.Database, "the last read of the default branch",
		`insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now() - $2::interval)
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at`, apitest.CloseRepo, readAgo)
	apitest.SeedExec(t, rig.Database, "the merge 90 minutes before the close",
		`update pull_request_heads set merged_at = now() - interval '90 minutes' where repo = $1 and number = 31`, apitest.CloseRepo)
	readAt := func() time.Time {
		t.Helper()
		var at time.Time
		if err := rig.Database.Pool.QueryRow(t.Context(), `select read_at from repository_default_branches where repo = $1`, apitest.CloseRepo).Scan(&at); err != nil {
			t.Fatalf("read the last read of the default branch of %s: %v", apitest.CloseRepo, err)
		}
		return at
	}
	var judged atomic.Int32
	*api.ServerAfterCloseWorkflowReadForTest(rig.Served) = func(context.Context, string) { judged.Add(1) }
	before, read := rig.Github.Requests(), readAt()
	testserver.WantClosed(t, testwait.Receive(t, "the close", rig.startClose(t, t.Context(), rig.Handler)), core.CloseOutcomeClosedForTest)
	return closeAfterMerge{requests: rig.Github.Requests().Since(before), judgments: judged.Load(), branchRead: readAt().After(read)}
}

// A close soon after its merge, while the merge waits for a read of its repository's default branch,
// reads the branch before it reads its checks, so it judges once and reads each check once: on each
// credential it sends the check reads, repository reads and credential requests that main's close
// sends, and the one read of the branch that the merge owes, which
// TestRepositoryBranchReadsOfClosesStayWithinMains counts against main's hourly read. Main's path is
// the same close where the branch's last read is 10 minutes old, so nothing waits, as on main. The
// fixture answers no request 304, so GitHub charges each one. A close that judged again after its
// read, reading its checks again, fails here.
func TestACloseSoonAfterItsMergeReadsItsChecksOnce(t *testing.T) {
	t.Parallel()
	for _, credential := range []struct {
		name   string
		source githubapp.RepositoryTokenSource
	}{
		{name: "the GitHub App"},
		{name: "the results reader alone", source: func(context.Context, string, string) (string, int64, time.Time, error) {
			return apitest.AfterMergeReadToken, 77, time.Now().Add(time.Hour), nil
		}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			t.Parallel()
			waits := closeSoonAfterItsMerge(t, credential.source, 3*time.Hour)
			mains := closeSoonAfterItsMerge(t, credential.source, 10*time.Minute)
			t.Logf("%s: the close whose merge waits sent %d requests, all charged: %d check reads, %d repository reads and %d credential requests, "+
				"read the branch: %t, and judged %d times; main's path sent %d, all charged: %d check reads, %d repository reads and %d credential requests, "+
				"read the branch: %t, and judged %d times",
				credential.name, waits.requests.All(), waits.requests.Checks, waits.requests.Repository, waits.requests.Credential, waits.branchRead, waits.judgments,
				mains.requests.All(), mains.requests.Checks, mains.requests.Repository, mains.requests.Credential, mains.branchRead, mains.judgments)
			if mains.requests.Checks == 0 {
				t.Fatal("UNKNOWN: the close on main's path read no check from GitHub, so a second reading of its checks could not show")
			}
			if mains.branchRead {
				t.Fatal("UNKNOWN: the close on main's path read the default branch, so it is not main's path")
			}
			if !waits.branchRead {
				t.Fatal("the close whose merge waits did not read the default branch that its merge waits for")
			}
			if waits.requests.Repository-1 > mains.requests.Repository {
				t.Errorf("the close whose merge waits read the repository %d times besides the owed read of its branch, over main's %d",
					waits.requests.Repository-1, mains.requests.Repository)
			}
			if waits.requests.Checks > mains.requests.Checks || waits.requests.Credential > mains.requests.Credential {
				t.Errorf("the close whose merge waits sent %d check reads and %d credential requests, over main's %d and %d",
					waits.requests.Checks, waits.requests.Credential, mains.requests.Checks, mains.requests.Credential)
			}
			if waits.requests.All()-1 > mains.requests.All() {
				t.Errorf("the close whose merge waits sent %d requests besides the owed read of its branch, over main's %d",
					waits.requests.All()-1, mains.requests.All())
			}
			if waits.judgments != 1 || mains.judgments != 1 {
				t.Errorf("the close judged %d times where its merge waits and %d times on main's path, want once each", waits.judgments, mains.judgments)
			}
		})
	}
}
