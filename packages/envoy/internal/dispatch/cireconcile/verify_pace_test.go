package cireconcile

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roundtrip"
)

type timedReads struct {
	base  http.RoundTripper
	clock *clocktest.Fake
	paths map[string]bool

	mu   sync.Mutex
	took []time.Time
}

func (r *timedReads) RoundTrip(request *http.Request) (*http.Response, error) {
	if r.paths[githubtest.Path(request.URL.Path)] {
		r.mu.Lock()
		r.took = append(r.took, r.clock.Now())
		r.mu.Unlock()
	}
	return r.base.RoundTrip(request)
}

func (r *timedReads) arrivals() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.took)
}

type lateWaits struct {
	*clocktest.Fake

	mu      sync.Mutex
	pending []lateWait
	budgets map[*lateBudget]bool
}

type lateWait struct {
	at      time.Time
	release context.CancelFunc
}

type lateBudget struct {
	clock.Timer
	late *lateWaits
}

func (c *lateWaits) AfterFunc(d time.Duration, f func()) clock.Timer {
	budget := &lateBudget{late: c}
	budget.arm(true)
	budget.Timer = c.Fake.AfterFunc(d, func() {
		budget.arm(false)
		f()
	})
	return budget
}

func (b *lateBudget) arm(running bool) {
	b.late.mu.Lock()
	defer b.late.mu.Unlock()
	if running {
		b.late.budgets[b] = true
	} else {
		delete(b.late.budgets, b)
	}
}

func (b *lateBudget) Stop() bool {
	b.arm(false)
	return b.Timer.Stop()
}

func (b *lateBudget) Reset(d time.Duration) bool {
	b.arm(true)
	return b.Timer.Reset(d)
}

func (c *lateWaits) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	wait, release := context.WithCancel(ctx)
	c.mu.Lock()
	c.pending = append(c.pending, lateWait{at: at, release: release})
	c.mu.Unlock()
	return wait, release
}

func (c *lateWaits) waitingAll() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending) > 0 && len(c.pending) >= len(c.budgets)
}

type unevenLookups struct {
	githubapp.Limits
	late *lateWaits

	mu     sync.Mutex
	looked int
}

var lookupTimes = []time.Duration{150 * time.Millisecond, 0, 90 * time.Millisecond, 0, 0, 30 * time.Millisecond}

func (l *unevenLookups) lookUp(ctx context.Context) {
	l.mu.Lock()
	took := lookupTimes[l.looked%len(lookupTimes)]
	l.looked++
	l.mu.Unlock()
	if took > 0 && l.late != nil {
		wait, release := l.late.WithDeadline(ctx, l.late.Now().Add(took))
		<-wait.Done()
		release()
	}
}

func (l *unevenLookups) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.lookUp(ctx)
	return l.Limits.Wait(ctx, scope)
}

func (l *unevenLookups) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.lookUp(ctx)
	return l.Limits.SharedWait(ctx, scope)
}

func (c *lateWaits) releaseLate(by time.Duration) {
	c.mu.Lock()
	target := c.Now().Add(by)
	if earliest := slices.MinFunc(c.pending, func(a, b lateWait) int { return a.at.Compare(b.at) }); earliest.at.After(target) {
		target = earliest.at
	}
	c.mu.Unlock()
	c.Set(target)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pending = slices.DeleteFunc(c.pending, func(wait lateWait) bool {
		if wait.at.After(target) {
			return false
		}
		wait.release()
		return true
	})
}

func TestTheVerifyLoopStartsAtMostOneRequestEachVerifyPace(t *testing.T) {
	t.Parallel()
	const wantPace = 200 * time.Millisecond
	h := newVerifyHarness(t, verdictAppID)
	h.github.setGrant(map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read", "statuses": "read"})
	pulls := make([]fakePull, 0, verifyAnswerConcurrency)
	for number := range int64(verifyAnswerConcurrency) {
		pulls = append(pulls, head(51+number))
	}
	running := head(71)
	reading := []fakePull{head(61), head(62)}
	h.listHeads(append(append(slices.Clone(pulls), running), reading...)...)
	paced := clocktest.New(time.Now())
	transport := http.DefaultTransport.(*http.Transport).Clone()
	t.Cleanup(transport.CloseIdleConnections)
	reads := &timedReads{base: transport, clock: paced, paths: map[string]bool{}}
	timeHead := func(pull fakePull) {
		reads.paths[runsOf(pull)] = true
		reads.paths[suitesOf(pull)] = true
		reads.paths["/repos/"+gitHubRepository+"/commits/"+pull.sha+"/status"] = true
	}
	for i, pull := range pulls {
		run := runAt(pull, int64(300+i), "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
		h.github.setCheckRuns(gitHubRepository, pull.sha, run)
		h.post("check_run", webhookFor("check_run", run, pull.number), fmt.Sprintf("d%d", i))
		timeHead(pull)
	}
	run := runAt(running, 500, "ci-ok", "completed", "success", "2026-11-22T00:05:00Z")
	suite := atHead(gitHubRepository, running.sha, checkSuite(902, "in_progress", "", actionsApp, "2026-11-22T00:05:01Z"))
	suite["latest_check_runs_count"] = 1
	h.github.setCheckRuns(gitHubRepository, running.sha, run)
	h.github.setCheckSuites(gitHubRepository, running.sha, suite)
	h.github.setPull(gitHubRepository, running.number, "open", running.sha)
	h.post("check_run", webhookFor("check_run", run, running.number), "d-running")
	timeHead(running)
	namedPull := fmt.Sprintf("/repos/%s/pulls/%d", gitHubRepository, running.number)
	reads.paths[namedPull] = true
	for i, pull := range reading {
		h.github.setCheckRuns(gitHubRepository, pull.sha, runAt(pull, int64(400+i), "deploy", "completed", "success", "2026-11-22T00:05:00Z"))
		h.writeReadRequest(pull)
		timeHead(pull)
	}
	requests := make([]contracts.CIVerifyRequest, len(pulls))
	for i, pull := range pulls {
		requests[i] = h.waitForRequestOf(pull.sha, 0)
	}
	if request := h.waitForRequestOf(running.sha, 0); request.ClaimID == "" {
		t.Fatalf("the verify request of #%d names no claim, so no hold of it reads its pull request: %+v", running.number, request)
	}
	late := &lateWaits{Fake: paced, budgets: map[*lateBudget]bool{}}
	lookups := &unevenLookups{Limits: h.reconciler.Limits}
	h.reconciler.GitHub = h.github.client(lookups, githubapp.WithHTTPClient(&http.Client{Transport: reads}))
	h.mintToken(h.reconciler)
	lookups.late = late
	h.reconciler.passClock = late
	h.reconciler.VerifyPace = VerifyRequestPace

	passed := make(chan struct{})
	go func() {
		defer close(passed)
		h.reconciler.Verify(h.ctx)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the end of the verify pass", passed) })
	for {
		ended := testwait.Until(t, "every running answer waiting on its turn or its shared-limit lookup, or the pass's end", func() (bool, bool) {
			select {
			case <-passed:
				return true, true
			default:
			}
			return false, late.waitingAll()
		})
		if ended {
			break
		}
		late.releaseLate(2 * VerifyRequestPace)
	}

	arrivals := reads.arrivals()
	offsets := make([]time.Duration, len(arrivals))
	for i, at := range arrivals {
		offsets[i] = at.Sub(arrivals[0])
	}
	t.Logf("the verify pass's requests started at %v from its first, on the pace clock", offsets)
	if want := 3*(len(pulls)+1+len(reading)) + 1; len(arrivals) != want {
		t.Fatalf("the verify pass sent %d requests, want %d: the check runs, check suites and statuses of the %d heads waiting, the one held and the %d held on a read request, and one read of the held head's pull request",
			len(arrivals), want, len(pulls), len(reading))
	}
	if got := h.github.countPath(namedPull); got != 1 {
		t.Fatalf("the verify pass read the pull request of the held head %d times, want once", got)
	}
	for i := 1; i < len(offsets); i++ {
		if gap := offsets[i] - offsets[i-1]; gap < wantPace {
			t.Fatalf("requests %d and %d of the verify pass started %v apart, want at least %v", i, i+1, gap, wantPace)
		}
	}
	for i, pull := range pulls {
		if state := h.stateAt(gitHubRepository, pull.number, pull.sha); state == nil || state.VerifiedRev != requests[i].Revision {
			t.Fatalf("the record of #%d is %+v, want VerifiedRev at its request's %d", pull.number, state, requests[i].Revision)
		}
	}
	if listed := h.readRequests(); len(listed) != 0 {
		t.Fatalf("the verify pass left read requests unanswered: %+v", listed)
	}
}

func inMemoryGitHub(t *testing.T, pem string) (*fakeGitHub, *githubapp.Client) {
	t.Helper()
	github := newFakeGitHub(t)
	github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem}, "https://github.test",
		githubapp.WithHTTPClient(&http.Client{Transport: roundtrip.Handler(http.HandlerFunc(github.serve))}))
	if err != nil || client == nil {
		t.Fatalf("new client: %v", err)
	}
	return github, client
}

func TestALimitedRequestThatStartsLateSendsNothingToGitHub(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	lookup := "/repos/" + gitHubRepository + "/installation"
	t.Run("alone, on a repository whose installation is not cached", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			github, client := inMemoryGitHub(t, pem)
			r := &Reconciler{VerifyPace: VerifyRequestPace}
			_ = r.verifyTurn(context.Background(), nil)
			late, done := r.requestBudget(context.Background(), time.Now())
			defer done()

			_, _, err := client.RepositoryTokenWithStatuses(late, gitHubOwner, gitHubName)
			synctest.Wait()

			if sent := github.received(); len(sent) != 0 {
				t.Fatalf("a limited request whose first GitHub request came %v after its start-by sent %+v (its error: %v); want nothing sent",
					VerifyRequestPace, sent, err)
			}
			if cause := context.Cause(late); cause != errVerifyStartLate {
				t.Fatalf("the late request ended with %v, want %v", cause, errVerifyStartLate)
			}
		})
	})
	t.Run("an on-time request that shares its installation lookup still gets its token", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			github, client := inMemoryGitHub(t, pem)
			r := &Reconciler{VerifyPace: VerifyRequestPace}
			_ = r.verifyTurn(context.Background(), nil)
			late, doneLate := r.requestBudget(context.Background(), time.Now())
			defer doneLate()
			onTime, doneOnTime := r.requestBudget(context.Background(), time.Time{})
			defer doneOnTime()
			lateEnded := make(chan struct{})
			go func() {
				defer close(lateEnded)
				_, _, _ = client.RepositoryTokenWithStatuses(late, gitHubOwner, gitHubName)
			}()
			synctest.Wait()

			token, _, err := client.RepositoryTokenWithStatuses(onTime, gitHubOwner, gitHubName)
			<-lateEnded

			if err != nil || token == "" {
				t.Fatalf("the on-time request that joined a late request's installation lookup got (%q, %v), want its token: another request's refusal is not its own",
					token, err)
			}
			if got := github.countPath(lookup); got != 1 {
				t.Fatalf("GitHub answered %d installation lookups, want the on-time request's one", got)
			}
		})
	})
}

type clearLimits struct{ githubapp.Limits }

func (clearLimits) Wait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, nil
}

func (clearLimits) SharedWait(context.Context, string) (time.Duration, time.Time, error) {
	return 0, time.Time{}, nil
}

// An App call admitted with no slot of the App holds waits for the slot in its admission's
// Confirm. The verify permit reads the holds (RequestPermit's held) before it takes its turn and
// checks its start-by, as the CI repair's permit does: the turn starts when the wait ends, and a
// wait past the start-by sends nothing.
func TestAnAppSlotWaitComesBeforeTheVerifyTurnAndTheStartBy(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	synctest.Test(t, func(t *testing.T) {
		const slotWait = time.Second
		var mu sync.Mutex
		var slotTaken time.Time
		confirm := func(context.Context) (*githubapp.AppAdmission, error) {
			time.Sleep(slotWait)
			mu.Lock()
			slotTaken = time.Now()
			mu.Unlock()
			return &githubapp.AppAdmission{Release: func() {}}, nil
		}
		var first sync.Once
		holds := func(context.Context) (githubapp.AppAdmission, error) {
			withoutSlot := false
			first.Do(func() { withoutSlot = true })
			if withoutSlot {
				return githubapp.AppAdmission{Confirm: confirm}, nil
			}
			return githubapp.AppAdmission{Release: func() {}}, nil
		}
		github := newFakeGitHub(t)
		github.setRepository(gitHubRepository, gitHubRepository, repositoryID)
		client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem}, "https://github.test",
			githubapp.WithHTTPClient(&http.Client{Transport: roundtrip.Handler(http.HandlerFunc(github.serve))}),
			githubapp.WithLimits(clearLimits{}), githubapp.WithAppHolds(holds))
		if err != nil || client == nil {
			t.Fatalf("new client: %v", err)
		}
		r := &Reconciler{VerifyPace: VerifyRequestPace}
		began := time.Now()
		late, done := r.requestBudget(context.Background(), began.Add(slotWait/2))
		defer done()

		_, _, err = client.RepositoryTokenWithStatuses(late, gitHubOwner, gitHubName)
		synctest.Wait()

		if sent := github.received(); len(sent) != 0 {
			t.Fatalf("a limited request whose App slot wait ended %v after its start-by sent %+v (its error: %v); want nothing sent",
				slotWait/2, sent, err)
		}
		if cause := context.Cause(late); cause != errVerifyStartLate {
			t.Fatalf("the request whose slot wait crossed its start-by ended with %v, want %v", cause, errVerifyStartLate)
		}
		mu.Lock()
		taken := slotTaken
		mu.Unlock()
		r.verifyPaceMu.Lock()
		turn := r.verifyStartedAt
		r.verifyPaceMu.Unlock()
		if taken.IsZero() || turn.Before(taken) {
			t.Fatalf("the verify turn began at +%v, before the App slot wait ended at +%v: the wait used the turn",
				turn.Sub(began), taken.Sub(began))
		}
	})
}
