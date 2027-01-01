package delivery

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// jobsListingsPerTakeover is the number of jobs listings of one run that the holders of the
// reconcile lease send after a takeover, for a run whose jobs-unfetchable mark the former holder
// could not write because its lease had ended (MarkRunJobsUnfetchable writes under the lease's
// fence). Each listing is GET /repos/{owner}/{repo}/actions/runs/{run_id}/jobs, signed with the
// installation access token of the repository's App installation, so GitHub charges it to that
// installation's primary REST rate limit, not to the App's JWT.
const jobsListingsPerTakeover = 1

// The jobs-unfetchable mark of a run is written under the reconcile lease's fence. So a former
// holder whose lease ended while GitHub answered 404 to its jobs listing writes no mark, and the
// successor lists that run's jobs again, where a mark written without the fence would skip the
// run. This test measures that cost at the fake GitHub: after the takeover, the successor sends
// exactly jobsListingsPerTakeover listings of the run's jobs over three passes, each signed with
// the installation access token of installation fake.installID, the credential whose rate limit
// the listing spends. Each pass takes the lease again and advances its generation, so the three
// passes are three takes of the lease, and each of them lists the workflow's runs. The successor's
// own mark is written under its current fence, and that mark stops the later passes from listing
// the run's jobs again. Fails on main's unfenced mark (the former holder's mark sticks, so the
// case does not occur) and on a mark that never sticks (the successor lists the jobs every pass).
func TestATakeoverListsTheJobsOfARunWhoseMarkItsFormerHolderLostOnce(t *testing.T) {
	t.Parallel()
	const run = 901
	const jobsPath = "/repos/acme/widgets/actions/runs/901/jobs"
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		prChecksRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": []any{listedRun(run, 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z")}})
		},
		"GET " + jobsPath: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		},
	})
	isJobsListing := func(r *http.Request) bool { return r.URL.Path == jobsPath }
	isRunsListing := func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs")
	}

	// Each process has its own client, so each tally holds that process's requests alone. The
	// former holder's first jobs listing waits until the test lets it go on, and so does the
	// successor's first runs listing. Both clients wait for an answer until the test gives up,
	// not the client's own 20 s bound, so a waiting request does not fail with a timeout.
	formerJobs := &requestTally{match: isJobsListing, installation: fake.installID}
	formerHandle, formerEntered, releaseFormer := holdFirstRequest(isJobsListing, formerJobs.count(fake.mux.ServeHTTP))
	successorJobs := &requestTally{match: isJobsListing, installation: fake.installID}
	successorRuns := &requestTally{match: isRunsListing, installation: fake.installID}
	successorHandle, successorEntered, releaseSuccessor := holdFirstRequest(isRunsListing, successorRuns.count(successorJobs.count(fake.mux.ServeHTTP)))
	wait := githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))
	former := NewReconcile(pool, newAppClient(t, githubtest.Spec{Handle: formerHandle}, wait), events.NewBroker(), NewAttributor())
	successor := NewReconcile(pool, newAppClient(t, githubtest.Spec{Handle: successorHandle}, wait), events.NewBroker(), NewAttributor())

	// The former holder's pass is leasedPass's own call (duty.ExclusiveFenced with r.runOnce),
	// which also reads the cause that ended the pass's context.
	formerLeases := deliveryTestLeases(t, pool)
	formerEnded := make(chan struct{})
	var formerRan bool
	var formerCause error
	go func() {
		defer close(formerEnded)
		formerRan = duty.ExclusiveFenced(ctx, nil, formerLeases, deliveryReconcileLease, time.Now(), duty.LeasePeriod(former.tickInterval()), func(ctx context.Context) {
			former.runOnce(ctx)
			formerCause = context.Cause(ctx)
		})
	}()
	t.Cleanup(func() {
		releaseFormer()
		<-formerEnded
	})
	testwait.Receive(t, "the former holder's jobs listing of run 901", formerEntered)
	dutytest.LoseLease(t, pool, deliveryReconcileLease)

	// The successor takes the lease and advances its generation before its pass starts. Its pass
	// then waits at its runs listing until the former holder's pass has ended.
	pass, reads := leasedReconciles(t, ctx, pool, successor)
	firstEnded := make(chan struct{})
	go func() {
		defer close(firstEnded)
		pass()
	}()
	t.Cleanup(func() {
		releaseSuccessor()
		<-firstEnded
	})
	testwait.Receive(t, "the successor's runs listing, after it took the lease", successorEntered)
	releaseFormer()
	testwait.Receive(t, "the former holder's pass to end", formerEnded)

	// The case this bound is for: the former holder listed the jobs once, GitHub answered 404, the
	// fence refused the former holder's mark and ended its pass, and the run has no mark.
	formerSent := formerJobs.snapshot()
	formerMarked := runJobsUnfetchable(t, ctx, pool, "acme/widgets", run)
	if formerSent.sent != 1 || formerRan || !errors.Is(formerCause, duty.ErrFenced) || formerMarked {
		t.Errorf("the former holder listed the jobs of run %d %d times, its pass ran %t and ended by %v, and the run is marked %t; "+
			"want one listing, its mark refused by %v, and no mark: the case that this bound is for did not occur",
			run, formerSent.sent, formerRan, formerCause, formerMarked, duty.ErrFenced)
	}

	// Each successor pass ran: it recorded its attempt at reading GitHub, and it listed the runs,
	// run 901 among them.
	requirePassListedRuns := func(n, runsBefore int) {
		t.Helper()
		recorded := reads.take()
		listed := successorRuns.snapshot().sent - runsBefore
		if len(recorded) != 1 || listed < 1 {
			t.Errorf("the successor's pass %d recorded %d attempts at reading GitHub and listed the runs %d times; want one attempt and at least one listing",
				n, len(recorded), listed)
		}
	}
	releaseSuccessor()
	testwait.Receive(t, "the successor's first pass to end", firstEnded)
	requirePassListedRuns(1, 0)
	if !runJobsUnfetchable(t, ctx, pool, "acme/widgets", run) {
		t.Errorf("after the successor's first pass, run %d has no jobs-unfetchable mark; want the successor's own mark, written under its current fence", run)
	}
	for n := 2; n <= 3; n++ {
		runsBefore := successorRuns.snapshot().sent
		pass()
		requirePassListedRuns(n, runsBefore)
	}
	got := successorJobs.snapshot()
	t.Logf("TAKEOVER-JOBS-LISTINGS run %d: former holder %d; successor %d over 3 passes that listed the runs %d times (%d charged, %d signed with installation %d's token)",
		run, formerSent.sent, got.sent, successorRuns.snapshot().sent, got.charged, got.installationSigned, fake.installID)
	if got.sent != jobsListingsPerTakeover || got.charged != jobsListingsPerTakeover {
		t.Errorf("after the takeover the successor listed the jobs of run %d %d times (%d charged), want exactly %d",
			run, got.sent, got.charged, jobsListingsPerTakeover)
	}
	if got.installationSigned != got.sent {
		t.Errorf("%d of the successor's %d jobs listings were signed with installation %d's token, want all of them",
			got.installationSigned, got.sent, fake.installID)
	}
}

// requestTally counts, at the fake GitHub, one process's GET requests that match accepts: every
// request, every request GitHub charges (every answer but a 304), and every request signed with an
// installation token of installation.
type requestTally struct {
	match        func(*http.Request) bool
	installation int64

	mu     sync.Mutex
	counts requestCounts
}

type requestCounts struct {
	sent, charged, installationSigned int
}

func (l *requestTally) count(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answered := &tallyWriter{ResponseWriter: w, status: http.StatusOK}
		next(answered, r)
		if r.Method != http.MethodGet || !l.match(r) {
			return
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		l.counts.sent++
		if answered.status != http.StatusNotModified {
			l.counts.charged++
		}
		if installationIDFromToken(r) == l.installation {
			l.counts.installationSigned++
		}
	}
}

func (l *requestTally) snapshot() requestCounts {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.counts
}

// holdFirstRequest answers as next does. The first request that match accepts closes entered and
// waits for release before next answers it.
func holdFirstRequest(match func(*http.Request) bool, next http.HandlerFunc) (handle http.HandlerFunc, entered <-chan struct{}, release func()) {
	enter, let := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	handle = func(w http.ResponseWriter, r *http.Request) {
		if match(r) && held.CompareAndSwap(false, true) {
			close(enter)
			<-let
		}
		next(w, r)
	}
	return handle, enter, sync.OnceFunc(func() { close(let) })
}
