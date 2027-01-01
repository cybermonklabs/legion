package delivery

import (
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

// takeoverJobsPerPass is the number of jobs listing requests of run 901 that each pass of the
// successor sends in this test, main's and this branch's alike: none, since the former holder's
// jobs-unfetchable mark stands and each pass skips the run's jobs (ListRunIDsSkippingJobs).
var takeoverJobsPerPass = [3]int{0, 0, 0}

// takeoverRunsPerPass is the number of PR-checks workflow-run listing requests that each pass of
// the successor sends in this test, main's and this branch's alike: the pass's workflow-run
// listing, one page since GitHub counts one run, and one page for each of its backfill's
// backfillWindowsPerPass windows.
const takeoverRunsPerPass = 1 + backfillWindowsPerPass

// takeoverJobsRow is one way GitHub would answer the successor's jobs listing of the run, were the
// successor to send it.
type takeoverJobsRow struct {
	name string
	// copies is how many times each workflow-run listing carries the run.
	copies int
	// first is the status GitHub would answer the successor's first jobs request with, 0 for the
	// 404 every other jobs request gets. A 200 carries firstListing.
	first        int
	firstListing string
	// laterListing, where it is not empty, is the 200 GitHub would answer each later one of the
	// successor's jobs requests with, in place of the 404.
	laterListing string
	// timeout would lose GitHub's answer to the successor's first jobs request on the way back: the
	// request reached GitHub, which charged it, and the successor's client reads a network timeout.
	timeout bool
	// rerun lists attempt 1 of the run until GitHub answers the successor's first jobs request, and
	// attempt 2 after it, as GitHub lists a run re-run between the two listings.
	rerun bool
}

// The jobs-unfetchable mark of a run (MarkRunJobsUnfetchable) is main's write, outside the
// reconcile lease's fence. So a former holder whose lease ended while GitHub answered 404 to its
// jobs listing still marks the run, and its successor skips the run's jobs, as main's does. This
// test measures the takeover at the fake GitHub, against main's counts. The former holder lists the
// jobs of run 901 while the successor takes the lease and advances its generation (duty.
// ExclusiveFenced); then GitHub answers the former holder 404. The former holder sends one request
// for each copy of the run its listing carries, as main's does, each signed with the installation
// access token of installation fake.installID; and the run is marked. Each of the successor's
// three passes, three takes of the lease, then sends exactly main's requests: takeoverJobsPerPass
// (none) for the run's jobs, and takeoverRunsPerPass (25) PR-checks workflow-run listing requests.
// The run stays marked, and no jobs of it are proved.
//
// Each row names how GitHub would answer the successor's jobs request, were it sent. These are the
// answers whose cost this branch once bounded, while it wrote the mark under the fence. Main's
// successor sends no such request in any of them, and this branch's matches it. Fails in every row
// on a mark written under the fence (duty.ExecFenced), which refuses the former holder's mark: the
// run is not marked after the former holder's pass, and the successor's first pass sends at least
// one request for the run's jobs, where main's sends none.
func TestATakeoverSkipsTheJobsOfARunItsFormerHolderMarkedAfterItsLeaseEnded(t *testing.T) {
	t.Parallel()
	for _, row := range []takeoverJobsRow{
		{name: "one copy of the run, answered 404", copies: 1},
		{name: "the run listed twice, answered 404", copies: 2},
		{name: "one copy of the run, answered 502 then 404", copies: 1, first: http.StatusBadGateway},
		{name: "one copy of the run, answered 504 then 404", copies: 1, first: http.StatusGatewayTimeout},
		{name: "one copy of the run, its answer lost to a network timeout, then 404", copies: 1, timeout: true},
		{name: "one copy of the run, answered 500 then 404", copies: 1, first: http.StatusInternalServerError},
		{name: "one copy of the run, answered 200 with no jobs", copies: 1, first: http.StatusOK, firstListing: noJobsListing},
		{name: "one copy of the run, answered 200 short of its total, then whole", copies: 1, first: http.StatusOK,
			firstListing: shortJobListing, laterListing: finishedJobListing},
		{name: "one copy of the run, answered 200 with its job unfinished, then with it finished", copies: 1, first: http.StatusOK,
			firstListing: unfinishedJobListing, laterListing: finishedJobListing},
		{name: "attempt 1 answered 500, attempt 2 listed after it, then 404", copies: 1, first: http.StatusInternalServerError, rerun: true},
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
	if row.laterListing != "" {
		successorGitHub = answerEvery(isJobsListing, row.laterListing, successorGitHub)
	}
	if row.first != 0 {
		successorGitHub = answerFirst(isJobsListing, row.first, row.firstListing, successorGitHub)
	}
	if row.rerun {
		successorGitHub = afterFirst(isJobsListing, func() { reran.Store(true) }, successorGitHub)
	}

	// Each process has its own client, so each tally holds that process's requests alone. The
	// former holder's first jobs listing waits until the test lets it go on, and so does the
	// successor's first runs listing. Both clients wait for an answer until the test gives up,
	// not the client's own 20 s bound, so a waiting request does not fail with a timeout. Each
	// request that reaches the successor's tallies counts as a request GitHub charges.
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

	// The former holder's pass is leasedPass's own call (duty.ExclusiveFenced with r.runOnce).
	formerLeases := deliveryTestLeases(t, pool)
	formerEnded := make(chan struct{})
	go func() {
		defer close(formerEnded)
		duty.ExclusiveFenced(ctx, nil, formerLeases, deliveryReconcileLease, time.Now(), duty.LeasePeriod(former.tickInterval()), former.runOnce)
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

	// GitHub answered the former holder 404 after the successor had advanced the lease's
	// generation, and the former holder marked the run, as main's does: the mark is main's write,
	// outside the fence. It sent one jobs request for each copy of the run its listing carries, as
	// main's does: the skip list is read before the copies are visited.
	formerSent := formerJobs.snapshot()
	if marked := runJobsUnfetchable(t, ctx, pool, "acme/widgets", run); !marked || formerSent.sent != row.copies || formerSent.installationSigned != row.copies {
		t.Errorf("the former holder sent %d requests for the jobs of run %d (%d signed with installation %d's token), and the run is marked %t; "+
			"want %d requests, one for each copy as main's, signed with that token, and the former holder's mark, written after its lease ended as main writes it",
			formerSent.sent, run, formerSent.installationSigned, fake.installID, marked, row.copies)
	}

	// Each successor pass ran: it recorded its attempt at reading GitHub, and it sent exactly main's
	// PR-checks workflow-run listing requests.
	var runsSent [3]int
	requirePassListedRuns := func(n, runsBefore int) {
		t.Helper()
		recorded := reads.take()
		listed := successorRuns.snapshot().sent - runsBefore
		runsSent[n-1] = listed
		if len(recorded) != 1 || listed != takeoverRunsPerPass {
			t.Errorf("the successor's pass %d recorded %d attempts at reading GitHub and sent %d PR-checks workflow-run listing requests; "+
				"want one attempt and exactly main's %d requests", n, len(recorded), listed, takeoverRunsPerPass)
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
	t.Logf("TAKEOVER-JOBS-LISTINGS run %d, %s: former holder %d; successor %v over 3 passes whose PR-checks runs listings were %v requests; main's %v and %d each",
		run, row.name, formerSent.sent, sent, runsSent, takeoverJobsPerPass, takeoverRunsPerPass)
	if sent != takeoverJobsPerPass || got.sent != 0 || got.charged != 0 {
		t.Errorf("after the takeover the successor's three passes sent %v requests for the jobs of run %d (%d in all, %d charged), want exactly main's %v",
			sent, run, got.sent, got.charged, takeoverJobsPerPass)
	}
	marked := runJobsUnfetchable(t, ctx, pool, "acme/widgets", run)
	var proved bool
	if err := pool.QueryRow(ctx, `select jobs_final_digest is not null from delivery_runs where repo = 'acme/widgets' and run_id = $1`, run).Scan(&proved); err != nil {
		t.Fatalf("read the proof of run %d's jobs: %v", run, err)
	}
	if !marked || proved {
		t.Errorf("after the successor's passes, run %d is marked jobs-unfetchable %t and its jobs are proved %t; want the former holder's mark and no proof",
			run, marked, proved)
	}
}

// noJobsListing, shortJobListing, unfinishedJobListing and finishedJobListing are 200 answers to a
// listing of run 901's jobs: no jobs, one finished job of a total of two, its one job not yet
// finished, and that job finished.
const (
	noJobsListing        = `{"total_count":0,"jobs":[]}`
	shortJobListing      = `{"total_count":2,"jobs":[{"name":"build","status":"completed","conclusion":"success","started_at":"2024-01-01T02:01:00Z","completed_at":"2024-01-01T02:09:00Z"}]}`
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
