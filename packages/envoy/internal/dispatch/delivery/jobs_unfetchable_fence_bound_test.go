package delivery

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// jobsListingsPerPass is the number of logical jobs listings of one run that one pass of the
// reconcile lease's holder sends, for a run whose jobs-unfetchable mark the former holder could
// not write because its lease had ended (MarkRunJobsUnfetchable writes under the lease's fence). A
// pass is one take of the lease (leasedPass, runOnce). It lists a run's jobs once, however many
// copies of the run its listings carry and whatever GitHub answers: its workflow-run listing visits
// one copy of each run (oneCopyPerRun, after the skip list is read from every copy), and its
// backfill lists no jobs of a run whose jobs the pass already asked GitHub for (passJobsListings,
// by run id, for any answer and any attempt). Each listing is GET
// /repos/{owner}/{repo}/actions/runs/{run_id}/jobs?filter=latest, signed with the installation
// access token of the repository's App installation, so GitHub charges it to that installation's
// primary REST rate limit, not to the App's JWT.
//
// One logical listing is one HTTP request plus the client's standard retry, which is the same at
// main 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa and at this branch: a request that GitHub answers
// 502 or 504, or one that ends in a network timeout (an error in whose chain Timeout() is true,
// nettimeout.InChain, internal/nettimeout/nettimeout.go:5-20), is asked again after a back-off, up
// to githubPageAttempts (3) requests in all (retryGitHubPage and askRetryableGitHubPage,
// internal/dispatch/delivery/github_pages.go:15-19 and :73-97, reached through pageRetrySent at
// :43-57 and askGitHubPage at :66-71 from listWorkflowRunJobs, github_runs.go:369-383; main's
// github_pages.go:15-19 and :57-81, reached through pageRetry from ListWorkflowRunJobs). A request
// whose answer timed out can have reached GitHub, so that retry can be charged, as main's is.
//
// The successor lists the run's jobs once in each pass until a listing gets a final answer: 404,
// which marks the run, or a whole 200 made after the run ended, every job of which finished or
// which lists no jobs at all, which proves its stored jobs (UpsertRunJobs). A listing that GitHub
// answers 500, which the client does not ask again, leaves the run unmarked and unproved, so the
// next pass lists it again, as main's next pass lists any run whose jobs listing failed. Main's
// successor lists none, because its former holder's mark stands.
const jobsListingsPerPass = 1

// takeoverRunsPerPass is the number of PR-checks workflow-run listing requests that each pass of
// main's successor sends in this test, where the former holder's mark makes it skip run 901: the
// pass's workflow-run listing, one page since GitHub counts one run, and one page for each of its
// backfill's backfillWindowsPerPass windows. No pass of this branch's successor sends more. A pass
// that lists run 901's jobs without a final answer holds its backfill at the run
// (backfillCheckWindow) after the backfill's first window, and the next pass reads that window's
// runs from the carry and lists only the windows after it.
const takeoverRunsPerPass = 1 + backfillWindowsPerPass

// takeoverJobsRow is one way GitHub answers the successor's jobs listings of the run.
type takeoverJobsRow struct {
	name string
	// copies is how many times each workflow-run listing carries the run.
	copies int
	// first is the status GitHub answers the successor's first jobs request with, 0 for the 404
	// every other jobs request gets; 200 answers it with no jobs, or with unfinished's job.
	first int
	// unfinished answers the successor's first jobs request, a 200, with the run's one job not yet
	// finished, and each later one of its jobs requests 200 with that job finished, in place of the
	// 404.
	unfinished bool
	// timeout loses GitHub's answer to the successor's first jobs request on the way back: the
	// request reached GitHub, which charged it, and the successor's client reads a network timeout.
	timeout bool
	// rerun lists attempt 1 of the run until GitHub answers the successor's first jobs request, and
	// attempt 2 after it, as GitHub lists a run re-run between the two listings.
	rerun bool
	// perPass is the successor's jobs requests in each of its three passes, each charged.
	perPass [3]int
	// runsPerPass is the successor's PR-checks workflow-run listing requests in each of its three
	// passes, each at most takeoverRunsPerPass, main's.
	runsPerPass [3]int
	// proves is a final 200 in place of the 404: it proves the run's jobs, and no mark is written.
	proves bool
}

// The jobs-unfetchable mark of a run is written under the reconcile lease's fence. So a former
// holder whose lease ended while GitHub answered 404 to its jobs listing writes no mark, and the
// successor lists that run's jobs again, where a mark written without the fence would skip the
// run. This test measures that cost at the fake GitHub: after the takeover, each of the
// successor's three passes sends exactly the jobs requests its row names, each signed with the
// installation access token of installation fake.installID, the credential whose rate limit the
// listing spends. Each pass takes the lease again and advances its generation, so the three passes
// are three takes of the lease. Each of them lists the workflow's runs and then backfills, and the
// backfill's listing holds the run too. The successor's own mark, or its proof of the run's jobs,
// is written under its current fence, and stops the later passes from listing the run's jobs
// again. The rows count HTTP requests exactly:
//
//   - one copy of the run, GitHub answering 404: one request, in the first pass;
//   - the run listed twice in one workflow-run listing (a page shift), GitHub answering 404: still
//     one request, where visiting each copy lists the jobs once per copy, as main does too, since
//     the skip list is read before either copy is visited;
//   - GitHub answering the successor's first jobs request 502, or 504, and then 404: two requests
//     in the first pass, the one listing and the client's standard retry;
//   - GitHub's answer to the successor's first jobs request lost to a network timeout, then 404:
//     two requests in the first pass, the one listing and the client's standard retry;
//   - GitHub answering the successor's first jobs request 200 with no jobs: one request, in the
//     first pass, whose answer is final and proves the run has no jobs, so no later pass lists
//     them and no mark is written;
//   - GitHub answering the successor's first jobs request 200 with the run's job unfinished, and
//     later ones with it finished: one request in the first pass, whose answer is not final, so
//     its backfill holds at the run, and one in the second pass, whose answer is final. This is
//     the bound a 200 that is not final leaves: one listing in each pass until GitHub answers one
//     whole, with every job finished, where main's successor lists none;
//   - GitHub answering the successor's first jobs request 500, and then 404: one request in the
//     first pass, whose backfill lists no jobs of the run the pass listed, and one in the second
//     pass, which lists the run again;
//   - GitHub answering the successor's first jobs request, of attempt 1, 500, and listing attempt 2
//     after it, then answering 404: one request in the first pass, whose backfill lists no jobs of
//     the run's attempt 2, and one in the second pass.
//
// Each row also counts the successor's PR-checks workflow-run listing requests in each pass
// exactly, each at most main's takeoverRunsPerPass (25): 25 in each pass where a pass's jobs
// listing gets a final answer; 2, 24 and 25 where the first pass's gets 500, or a 200 that is not
// final, whose backfill holds at the run after its first window and whose next pass reads that
// window from the carry.
//
// Fails on main's unfenced mark (the former holder's mark sticks, so the case does not occur), on
// a mark that never sticks (the successor lists the jobs every pass), on a listing visited once
// per copy of its run, on a backfill that lists the jobs of a run its pass listed, whether the
// listing failed or GitHub answered it with jobs not final, and whichever attempt it named, on a
// 200 with no jobs that proves nothing (the successor lists the jobs again in its second pass, and
// its first backfill holds), on a client that does not ask a 502, a 504 or a timed-out request
// again, and on a retry of a 404. The former holder's own count is not this bound: it lists the
// jobs once or more, as main's former holder does.
func TestATakeoverListsTheJobsOfARunWhoseMarkItsFormerHolderLostOnce(t *testing.T) {
	t.Parallel()
	final := [3]int{takeoverRunsPerPass, takeoverRunsPerPass, takeoverRunsPerPass}
	held := [3]int{2, takeoverRunsPerPass - 1, takeoverRunsPerPass}
	for _, row := range []takeoverJobsRow{
		{name: "one copy of the run, answered 404", copies: 1, perPass: [3]int{jobsListingsPerPass, 0, 0}, runsPerPass: final},
		{name: "the run listed twice, answered 404", copies: 2, perPass: [3]int{jobsListingsPerPass, 0, 0}, runsPerPass: final},
		{name: "one copy of the run, answered 502 then 404", copies: 1, first: http.StatusBadGateway,
			perPass: [3]int{2 * jobsListingsPerPass, 0, 0}, runsPerPass: final},
		{name: "one copy of the run, answered 504 then 404", copies: 1, first: http.StatusGatewayTimeout,
			perPass: [3]int{2 * jobsListingsPerPass, 0, 0}, runsPerPass: final},
		{name: "one copy of the run, its answer lost to a network timeout, then 404", copies: 1, timeout: true,
			perPass: [3]int{2 * jobsListingsPerPass, 0, 0}, runsPerPass: final},
		{name: "one copy of the run, answered 500 then 404", copies: 1, first: http.StatusInternalServerError,
			perPass: [3]int{jobsListingsPerPass, jobsListingsPerPass, 0}, runsPerPass: held},
		{name: "one copy of the run, answered 200 with no jobs", copies: 1, first: http.StatusOK, proves: true,
			perPass: [3]int{jobsListingsPerPass, 0, 0}, runsPerPass: final},
		{name: "one copy of the run, answered 200 with its job unfinished, then with it finished", copies: 1, first: http.StatusOK, unfinished: true, proves: true,
			perPass: [3]int{jobsListingsPerPass, jobsListingsPerPass, 0}, runsPerPass: held},
		{name: "attempt 1 answered 500, attempt 2 listed after it, then 404", copies: 1, first: http.StatusInternalServerError, rerun: true,
			perPass: [3]int{jobsListingsPerPass, jobsListingsPerPass, 0}, runsPerPass: held},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			measureTakeoverJobsListings(t, row)
		})
	}
}

func measureTakeoverJobsListings(t *testing.T, row takeoverJobsRow) {
	const run = 901
	const jobsPath = "/repos/acme/widgets/actions/runs/901/jobs"
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	var reran atomic.Bool
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		prChecksRunsRoute: func(w http.ResponseWriter, _ *http.Request) {
			attempt, started, ended := 0, "2024-01-01T02:00:00Z", "2024-01-01T02:10:00Z"
			if row.rerun {
				attempt = 1
				if reran.Load() {
					attempt, started, ended = 2, "2024-01-01T02:20:00Z", "2024-01-01T02:30:00Z"
				}
			}
			listed := make([]any, 0, row.copies)
			for range row.copies {
				listed = append(listed, listedRun(run, attempt, started, ended))
			}
			mustEncode(t, w, map[string]any{"total_count": 1, "workflow_runs": listed})
		},
		"GET " + jobsPath: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
		},
	})
	// The fake GitHub sees each path without its own prefix, and the successor's transport with it.
	isJobsListing := func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, jobsPath) }
	isRunsListing := func(r *http.Request) bool {
		return strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs")
	}
	isChecksRunsListing := func(r *http.Request) bool {
		return isRunsListing(r) && strings.HasSuffix(r.URL.Path, "/pr-checks.yml/runs")
	}
	var successorGitHub http.HandlerFunc = fake.mux.ServeHTTP
	firstJobs := noJobsListing
	if row.unfinished {
		successorGitHub = answerEvery(isJobsListing, finishedJobListing, successorGitHub)
		firstJobs = unfinishedJobListing
	}
	if row.first != 0 {
		successorGitHub = answerFirst(isJobsListing, row.first, firstJobs, successorGitHub)
	}
	if row.rerun {
		successorGitHub = afterFirst(isJobsListing, func() { reran.Store(true) }, successorGitHub)
	}

	// Each process has its own client, so each tally holds that process's requests alone. The
	// former holder's first jobs listing waits until the test lets it go on, and so does the
	// successor's first runs listing. Both clients wait for an answer until the test gives up,
	// not the client's own 20 s bound, so a waiting request does not fail with a timeout. A 502, a
	// 504, a 500, or a request whose answer the successor loses, reaches the successor's tallies,
	// which count it as a request GitHub charges.
	formerJobs := &requestTally{match: isJobsListing, installation: fake.installID}
	formerHandle, formerEntered, releaseFormer := holdFirstRequest(isJobsListing, formerJobs.count(fake.mux.ServeHTTP))
	successorJobs := &requestTally{match: isJobsListing, installation: fake.installID}
	successorRuns := &requestTally{match: isChecksRunsListing, installation: fake.installID}
	successorHandle, successorEntered, releaseSuccessor := holdFirstRequest(isRunsListing, successorRuns.count(successorJobs.count(successorGitHub)))
	wait := githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))
	successorOptions := []githubapp.Option{wait}
	if row.timeout {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		t.Cleanup(transport.CloseIdleConnections)
		successorOptions = append(successorOptions, githubapp.WithHTTPClient(&http.Client{Transport: &timeOutFirstAnswer{match: isJobsListing, next: transport}}))
	}
	former := NewReconcile(pool, newAppClient(t, githubtest.Spec{Handle: formerHandle}, wait), events.NewBroker(), NewAttributor())
	successor := NewReconcile(pool, newAppClient(t, githubtest.Spec{Handle: successorHandle}, successorOptions...), events.NewBroker(), NewAttributor())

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

	// The case this bound is for: the former holder listed the jobs, GitHub answered 404, the
	// fence refused the former holder's mark and ended its pass, and the run has no mark. How many
	// requests the former holder sent is main's count, not this bound.
	formerSent := formerJobs.snapshot()
	formerMarked := runJobsUnfetchable(t, ctx, pool, "acme/widgets", run)
	if formerSent.sent < 1 || formerRan || !errors.Is(formerCause, duty.ErrFenced) || formerMarked {
		t.Errorf("the former holder listed the jobs of run %d %d times, its pass ran %t and ended by %v, and the run is marked %t; "+
			"want a listing, its mark refused by %v, and no mark: the case that this bound is for did not occur",
			run, formerSent.sent, formerRan, formerCause, formerMarked, duty.ErrFenced)
	}

	// Each successor pass ran: it recorded its attempt at reading GitHub, and it sent exactly the
	// PR-checks workflow-run listing requests its row names, never more than main's.
	var runsSent [3]int
	requirePassListedRuns := func(n, runsBefore int) {
		t.Helper()
		recorded := reads.take()
		listed := successorRuns.snapshot().sent - runsBefore
		runsSent[n-1] = listed
		if len(recorded) != 1 || listed != row.runsPerPass[n-1] || listed > takeoverRunsPerPass {
			t.Errorf("the successor's pass %d recorded %d attempts at reading GitHub and sent %d PR-checks workflow-run listing requests; "+
				"want one attempt and exactly %d requests, at most main's %d", n, len(recorded), listed, row.runsPerPass[n-1], takeoverRunsPerPass)
		}
	}
	var sent [3]int
	releaseSuccessor()
	testwait.Receive(t, "the successor's first pass to end", firstEnded)
	requirePassListedRuns(1, 0)
	sent[0] = successorJobs.snapshot().sent
	for n := 2; n <= 3; n++ {
		runsBefore, jobsBefore := successorRuns.snapshot().sent, successorJobs.snapshot().sent
		pass()
		requirePassListedRuns(n, runsBefore)
		sent[n-1] = successorJobs.snapshot().sent - jobsBefore
	}
	got := successorJobs.snapshot()
	t.Logf("TAKEOVER-JOBS-LISTINGS run %d, %s: former holder %d; successor %v over 3 passes whose PR-checks runs listings were %v requests, main's %d each (%d charged, %d signed with installation %d's token)",
		run, row.name, formerSent.sent, sent, runsSent, takeoverRunsPerPass, got.charged, got.installationSigned, fake.installID)
	if want := row.perPass[0] + row.perPass[1] + row.perPass[2]; sent != row.perPass || got.charged != want {
		t.Errorf("after the takeover the successor's three passes sent %v requests for the jobs of run %d (%d charged), want exactly %v (%d charged)",
			sent, run, got.charged, row.perPass, want)
	}
	marked := runJobsUnfetchable(t, ctx, pool, "acme/widgets", run)
	var proved bool
	if err := pool.QueryRow(ctx, `select jobs_final_digest is not null from delivery_runs where repo = 'acme/widgets' and run_id = $1`, run).Scan(&proved); err != nil {
		t.Fatalf("read the proof of run %d's jobs: %v", run, err)
	}
	switch {
	case row.proves && (marked || !proved):
		t.Errorf("after the successor's passes, run %d is marked jobs-unfetchable %t and its jobs are proved %t; want no mark and its final 200's proof of no jobs",
			run, marked, proved)
	case !row.proves && !marked:
		t.Errorf("after the successor's passes, run %d has no jobs-unfetchable mark; want the successor's own mark, written under its current fence", run)
	}
	if got.installationSigned != got.sent {
		t.Errorf("%d of the successor's %d jobs requests were signed with installation %d's token, want all of them",
			got.installationSigned, got.sent, fake.installID)
	}
}

// noJobsListing, unfinishedJobListing and finishedJobListing are 200 answers to a listing of run
// 901's jobs: no jobs, its one job not yet finished, and that job finished.
const (
	noJobsListing        = `{"total_count":0,"jobs":[]}`
	unfinishedJobListing = `{"total_count":1,"jobs":[{"name":"build","status":"in_progress","started_at":"2024-01-01T02:01:00Z"}]}`
	finishedJobListing   = `{"total_count":1,"jobs":[{"name":"build","status":"completed","conclusion":"success","started_at":"2024-01-01T02:01:00Z","completed_at":"2024-01-01T02:09:00Z"}]}`
)

// answerFirst answers the first request that match accepts with status, and every other request as
// next does. A 200 carries listing; any other status is a server error.
func answerFirst(match func(*http.Request) bool, status int, listing string, next http.HandlerFunc) http.HandlerFunc {
	var answered atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		if match(r) && answered.CompareAndSwap(false, true) {
			w.WriteHeader(status)
			if status == http.StatusOK {
				_, _ = w.Write([]byte(listing))
				return
			}
			_, _ = w.Write([]byte(`{"message":"Server Error"}`))
			return
		}
		next(w, r)
	}
}

// answerEvery answers each request that match accepts 200 with listing, and every other request
// as next does.
func answerEvery(match func(*http.Request) bool, listing string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if match(r) {
			_, _ = w.Write([]byte(listing))
			return
		}
		next(w, r)
	}
}

// afterFirst answers as next does, and calls then once next has answered the first request that
// match accepts.
func afterFirst(match func(*http.Request) bool, then func(), next http.HandlerFunc) http.HandlerFunc {
	var answered atomic.Bool
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r)
		if match(r) && answered.CompareAndSwap(false, true) {
			then()
		}
	}
}

// timeOutFirstAnswer sends every request on to GitHub through next, and loses GitHub's answer to
// the first request that match accepts on the way back: the client reads a network timeout
// (answerTimedOut) for a request GitHub received, answered and charged.
type timeOutFirstAnswer struct {
	match func(*http.Request) bool
	next  http.RoundTripper
	lost  atomic.Bool
}

func (t *timeOutFirstAnswer) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.next.RoundTrip(r)
	if err != nil || !t.match(r) || !t.lost.CompareAndSwap(false, true) {
		return response, err
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	return nil, answerTimedOut{}
}

// answerTimedOut is the network timeout of a request whose answer never arrived.
type answerTimedOut struct{}

func (answerTimedOut) Error() string   { return "the answer to the request timed out" }
func (answerTimedOut) Timeout() bool   { return true }
func (answerTimedOut) Temporary() bool { return true }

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
