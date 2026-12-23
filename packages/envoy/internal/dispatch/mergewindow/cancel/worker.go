package cancel

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	askingEvery       = 15 * time.Second
	askingListAfter   = 30 * time.Second
	askingBound       = 3 * time.Minute
	refEvery          = 5 * time.Second
	refBound          = time.Minute
	snapshotGap       = 10 * time.Second
	eventBudget       = 5 * time.Minute
	defaultClaimSpan  = time.Minute
	defaultRenewEvery = 20 * time.Second
	passGap           = time.Second
	storeRetry        = 5 * time.Second
	attemptTries      = 3
	purgeEvery        = time.Hour
	recordTimeout     = 10 * time.Second
)

// GitHubCaller is the caller kind of every call to GitHub the merge-group cancel's worker makes
// (githubrate.WithCaller), which the rate reading and the github_rate messages count it by.
const GitHubCaller = "merge_group_cancel"

var errStopped = errors.New("the pass no longer holds the event's claim")

var errDeadline = errors.New("the event's deadline passed before the pass could decide it")

var errShutdown = errors.New("the process is stopping")

// Worker is the merge-group cancel's claiming worker: one pass at start, then one on each wake of
// Channel and at each due time a pass returned (Run). A pass claims the due open events one at a
// time (Claim), each durably before any GitHub request, works each, and returns the earliest time
// it can claim an open event (NextDue).
//
// The durable claim is the one exclusion between processes: the loop takes no lease. Every claim,
// renewal and record is one statement on DB, and no transaction or connection is held across a
// GitHub request or a wait. While a pass works an event, a renewal beside it extends the claim on
// a hold mark of its own (poolguard.ForConcurrentRead). Each request ends by the earlier of the
// claim's request deadline, as last confirmed, and the event's deadline, and the client's own
// request timeout bounds it too; a pass whose claim has expired or been taken starts no further
// request, so a renewal that comes late ends in a hand-over once the old claim and its request
// deadline have passed, never in a second call.
//
// A pass that defers its event to a later due time (a read of the asking run or of the removed
// branch again, the second snapshot, a store statement tried again, a rate limit's end) leaves it
// waiting under its claim for this worker (Wait), the claim and its request deadline lasting the
// claim span past that time, so while this worker is healthy no other worker takes the event, and
// the next pass of this worker takes it back at that time (Claim). Its process stopping, the
// worker releases every event it left waiting (Run); a worker that stops with no release leaves
// each to another worker once its claim and request deadline have passed.
//
// A checks_requested event finds its own merge_group run by its branch and head, and hands it,
// the unfinished merge-group runs and the unfinished replacement dispatches on queue branches to
// mergegroupcancel.DecideStarted; a destroyed event reads the removed branch and its base twice,
// ten seconds apart, once the branch no longer names the destroyed head, finds the runs of that
// head, compares each unfinished head with the base, and hands them to
// mergegroupcancel.DecideRemoval. Each finds its runs among those the intake recorded from their
// workflow_run deliveries (RecordRun), reading each by its ID, so the decision judges each as
// GitHub answers it, and lists them from GitHub only where no delivery was recorded: at the
// asking run's first look 30 s or more after the receipt and at its last look, and for a
// destroyed head of no recorded run. The decision is the shared one, never a rule of the worker's
// own. Each force-cancel the decision gives is recorded attempting before its POST, a
// compare-and-set on the run's row as the pass read it (RecordAttempt), and its answer after it
// (RecordAnswer): a 202 or a 409 is never asked again.
type Worker struct {
	DB      DB
	GitHub  *githubapp.CancelClient
	Entries []Entry
	Wake    <-chan struct{}
	Clock   clock.Clock
	Log     *slog.Logger

	claimSpan, renewEvery time.Duration

	mu      sync.Mutex
	id      string
	purgeAt time.Time
	scopes  map[string]time.Time
}

// Run runs the worker until ctx ends: a pass at once, then on each wake and at each due time a
// pass returned, never two passes closer than passGap (duty.RunWoken, with no lease). Once ctx
// has ended and the last pass has returned, it releases the events the worker left waiting
// (ReleaseWaiting), past the end of ctx and bounded by recordTimeout, so a worker of another
// process takes each at its due time.
func (w *Worker) Run(ctx context.Context) {
	tracked := poolguard.WithTransactionTracking(ctx)
	duty.RunWoken(tracked, duty.WokenLoop{
		Wake: w.Wake, MinGap: passGap, Clock: w.Clock, Pass: w.Pass,
	})
	releasing, cancel := context.WithTimeout(context.WithoutCancel(tracked), recordTimeout)
	defer cancel()
	released, err := ReleaseWaiting(releasing, w.DB, w.identity())
	switch {
	case err != nil:
		w.log().Error("dispatch: merge group cancel: release the events this worker left waiting", "error", err)
	case released > 0:
		w.log().Info("dispatch: merge group cancel: the process is stopping; the events this worker left waiting are released for another process to take at their due times",
			"events", released)
	}
}

// Pass claims and works every due open event, one at a time, and answers the earliest time the
// worker can claim an open event next, or the zero time when none is open. A store statement that
// fails asks for the next pass storeRetry on.
func (w *Worker) Pass(ctx context.Context) time.Time {
	c := w.clock()
	w.purgeRetained(ctx, c.Now())
	worked := map[int64]bool{}
	for ctx.Err() == nil {
		now := c.Now()
		span := w.span()
		claimed, ok, err := Claim(ctx, w.DB, w.identity(), now, now.Add(span), now.Add(span))
		if err != nil {
			if ctx.Err() != nil {
				return time.Time{}
			}
			w.log().Error("dispatch: merge group cancel: claim a due event", "error", err)
			return now.Add(storeRetry)
		}
		if !ok {
			break
		}
		if worked[claimed.ID] && claimed.PreviousOwner == "" {
			next := now.Add(storeRetry)
			if err := Wait(ctx, w.DB, claimed.ID, claimed.Owner, w.identity(), Progress{NextDueAt: next}, next.Add(span)); err != nil {
				w.log().Error("dispatch: merge group cancel: leave an event due again waiting", "event_id", claimed.ID, "error", err)
			}
			return next
		}
		worked[claimed.ID] = true
		w.work(ctx, claimed)
	}
	next, ok, err := NextDue(ctx, w.DB, w.identity())
	if err != nil {
		if ctx.Err() != nil {
			return time.Time{}
		}
		w.log().Error("dispatch: merge group cancel: read when the next event falls due", "error", err)
		return c.Now().Add(storeRetry)
	}
	if !ok {
		return time.Time{}
	}
	return next
}

func (w *Worker) clock() clock.Clock {
	if w.Clock == nil {
		return clock.Real()
	}
	return w.Clock
}

func (w *Worker) log() *slog.Logger {
	if w.Log == nil {
		return slog.Default()
	}
	return w.Log
}

func (w *Worker) span() time.Duration {
	if w.claimSpan > 0 {
		return w.claimSpan
	}
	return defaultClaimSpan
}

func (w *Worker) renewal() time.Duration {
	if w.renewEvery > 0 {
		return w.renewEvery
	}
	return defaultRenewEvery
}

func (w *Worker) identity() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.id == "" {
		w.id = uuid.NewString()
	}
	return w.id
}

func (w *Worker) listed(e Event) bool {
	return slices.Contains(w.Entries, Entry{Repo: e.Repo, Workflow: e.Workflow})
}

func (w *Worker) purgeRetained(ctx context.Context, now time.Time) {
	w.mu.Lock()
	due := !now.Before(w.purgeAt)
	if due {
		w.purgeAt = now.Add(purgeEvery)
	}
	w.mu.Unlock()
	if !due {
		return
	}
	events, calls, runs, err := Purge(ctx, w.DB, now)
	switch {
	case err != nil && ctx.Err() == nil:
		w.log().Error("dispatch: merge group cancel: purge the events and calls past their retention", "retention", Retention, "error", err)
	case events > 0 || calls > 0 || runs > 0:
		w.log().Info("dispatch: merge group cancel: purged the events and calls past their retention", "retention", Retention,
			"events", events, "calls", calls, "runs", runs)
	}
}

func (w *Worker) logScope(log *slog.Logger, repo, permissions string, expires time.Time) {
	key := repo + " " + permissions
	w.mu.Lock()
	if w.scopes == nil {
		w.scopes = map[string]time.Time{}
	}
	described := w.scopes[key].Equal(expires)
	w.scopes[key] = expires
	w.mu.Unlock()
	if !described {
		log.Info("dispatch: merge group cancel token scope", "token_repository", repo, "permissions", permissions, "expires_at", expires)
	}
}

type pass struct {
	w           *Worker
	ev          Event
	token       string
	owner, name string
	clock       clock.Clock
	log         *slog.Logger
	hold        *hold
	process     context.Context
	deadline    time.Time
}

func (p *pass) stopping() bool {
	return p.process.Err() != nil
}

type disposition int

const (
	dispositionWait disposition = iota
	dispositionDecide
	dispositionLost
	dispositionRelease
	dispositionLapse
)

type result struct {
	disposition         disposition
	outcome             Outcome
	why                 string
	next                time.Time
	first, second, last *RefSnapshot
	asking              *runSeen
	answers             []string
	runsFrom            string
}

type runSeen struct {
	ID        int64
	CreatedAt time.Time
}

func (w *Worker) work(ctx context.Context, claimed Claimed) {
	ev := claimed.Event
	reason := ev.Reason
	if reason == "" {
		reason = "absent"
	}
	p := &pass{
		w: w, ev: ev, token: ev.Owner, clock: w.clock(), process: ctx, deadline: ev.ReceivedAt.Add(eventBudget),
		log: w.log().With("event_id", ev.ID, "delivery_guid", ev.GUID, "action", string(ev.Action), "repo", ev.Repo,
			"workflow", ev.Workflow, "head_ref", ev.HeadRef, "head_sha", ev.HeadSHA, "reason", reason, "received_at", ev.ReceivedAt),
	}
	p.owner, p.name, _ = strings.Cut(ev.Repo, "/")
	tagged := githubrate.WithCaller(ctx, GitHubCaller)
	p.hold = p.startHold(tagged)
	if claimed.PreviousOwner != "" {
		if r, ended := p.takeOver(ctx, claimed.PreviousOwner); ended {
			p.finish(ctx, r)
			return
		}
	}
	p.finish(ctx, p.run(p.hold.ctx))
}

func (p *pass) takeOver(ctx context.Context, previous string) (result, bool) {
	calls, err := MarkUnknown(ctx, p.w.DB, p.ev.ID, p.token)
	switch {
	case errors.Is(err, ErrNotOwner):
		return result{disposition: dispositionLost}, true
	case err != nil:
		p.log.Error("dispatch: merge group cancel: mark the force-cancels a taken-over pass left attempting unknown", "error", err)
		return p.lapse(result{}, "the force-cancels the taken-over pass left attempting could not be marked unknown"), true
	}
	p.log.Info("dispatch: merge group cancel: took the event over from a pass whose claim and request deadline had passed",
		"previous_owner", previous, "unknown_attempts", len(calls))
	for _, call := range calls {
		p.log.Warn("dispatch: merge group cancel: the earlier force-cancel's result is unknown; the run is read before it is asked again",
			"run_id", call.RunID, "attempted_at", call.AttemptedAt, "attempt_owner", call.Owner)
	}
	return result{}, false
}

func (p *pass) run(ctx context.Context) result {
	switch {
	case !p.w.listed(p.ev):
		return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "no DISPATCH_MERGE_GROUP_CANCELS entry names the event's repository and workflow"}
	case p.owner == "" || p.name == "":
		return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "the event's repository is no owner/name"}
	case p.ev.Action == ChecksRequested:
		return p.started(ctx)
	case p.ev.Action == Destroyed:
		return p.removed(ctx)
	}
	return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: fmt.Sprintf("the cancel acts on no %q event", p.ev.Action)}
}

func (p *pass) finish(ctx context.Context, r result) {
	p.hold.stop()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	now := p.clock.Now()
	progress := func(next time.Time) Progress { return Progress{NextDueAt: next, First: r.first, Second: r.second} }
	persist := func(next time.Time) error {
		return Persist(ctx, p.w.DB, p.ev.ID, p.token, progress(next))
	}
	waits := func() {
		p.log.Info("dispatch: merge group cancel waits", "next_due_at", r.next, "why", r.why,
			"first_snapshot", snapshotAttr(r.first), "second_snapshot", snapshotAttr(r.second), "last_read", snapshotAttr(r.last))
	}
	var err error
	switch r.disposition {
	case dispositionLapse:
		if r.first != nil || r.second != nil {
			if err := persist(now); err != nil {
				p.log.Error("dispatch: merge group cancel: persist the snapshots of an event whose claim is left to lapse", "error", err)
			}
		}
		p.log.Warn("dispatch: merge group cancel: the claim is left to lapse, with the event neither released nor decided, so the pass that takes it over once the claim and its request deadline have passed marks the force-cancels left attempting unknown",
			"why", r.why, "claim_expires_at", p.hold.expiry(), "answers", r.answers)
		return
	case dispositionLost:
		if err := Release(ctx, p.w.DB, p.ev.ID, p.token); err != nil && !errors.Is(err, ErrNotOwner) {
			p.log.Error("dispatch: merge group cancel: release an event whose claim was lost", "error", err)
		}
		p.outcomeLine(r, "stopped", "the pass's claim expired or another pass took the event, so it makes no further request")
		return
	case dispositionDecide:
		if r.first != nil || r.second != nil {
			err = persist(now)
		}
		if err == nil {
			err = Decide(ctx, p.w.DB, p.ev.ID, p.token, now, r.outcome)
		}
		if err == nil {
			p.outcomeLine(r, string(r.outcome), r.why)
			return
		}
	case dispositionRelease:
		if err = persist(r.next); err == nil {
			err = Release(ctx, p.w.DB, p.ev.ID, p.token)
		}
		if err == nil {
			waits()
			return
		}
	case dispositionWait:
		if err = Wait(ctx, p.w.DB, p.ev.ID, p.token, p.w.identity(), progress(r.next), r.next.Add(p.w.span())); err == nil {
			waits()
			return
		}
	}
	if errors.Is(err, ErrNotOwner) {
		p.outcomeLine(r, "stopped", "another pass took the event before this one recorded its work")
		return
	}
	p.log.Error("dispatch: merge group cancel: record the work of an event", "outcome", r.outcome, "next_due_at", r.next, "error", err)
}

func (p *pass) outcomeLine(r result, outcome, why string) {
	attrs := []any{"outcome", outcome, "why", why, "answers", r.answers,
		"first_snapshot", snapshotAttr(r.first), "second_snapshot", snapshotAttr(r.second), "last_read", snapshotAttr(r.last)}
	if r.asking != nil {
		attrs = append(attrs, "asking_run_id", r.asking.ID, "asking_run_created_at", r.asking.CreatedAt)
	}
	if r.runsFrom != "" {
		attrs = append(attrs, "runs_read_from", r.runsFrom)
	}
	p.log.Info("dispatch: merge group cancel outcome", attrs...)
}

func snapshotAttr(s *RefSnapshot) slog.Value {
	if s == nil {
		return slog.StringValue("none")
	}
	branch, base := s.Branch, s.Base
	if branch == "" {
		branch = "gone"
	}
	if base == "" {
		base = "unknown"
	}
	return slog.GroupValue(slog.Time("at", s.At), slog.String("branch", branch), slog.String("base", base))
}

type hold struct {
	ctx    context.Context
	cancel context.CancelFunc
	quit   chan struct{}
	done   sync.WaitGroup

	mu          sync.Mutex
	until, ends time.Time
	lost        bool
}

func (p *pass) startHold(ctx context.Context) *hold {
	h := &hold{until: p.ev.ClaimExpiresAt, ends: p.ev.RequestDeadline, quit: make(chan struct{})}
	h.ctx, h.cancel = context.WithCancel(ctx)
	renewing, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		p.log.Error("dispatch: merge group cancel: the claim cannot be renewed beside the pass; it lasts its span", "claim_expires_at", h.until, "error", err)
		return h
	}
	h.done.Go(func() { p.renew(renewing, h) })
	return h
}

func (p *pass) renew(ctx context.Context, h *hold) {
	timer := p.clock.NewTimer(p.w.renewal())
	defer timer.Stop()
	for {
		select {
		case <-h.quit:
			return
		case <-timer.C():
		}
		now := p.clock.Now()
		until := now.Add(p.w.span())
		err := Renew(ctx, p.w.DB, p.ev.ID, p.token, now, until, until)
		h.mu.Lock()
		switch {
		case err == nil:
			h.until, h.ends = later(h.until, until), later(h.ends, until)
		case errors.Is(err, ErrNotOwner):
			h.lost = true
		}
		h.mu.Unlock()
		switch {
		case errors.Is(err, ErrNotOwner):
			p.log.Warn("dispatch: merge group cancel: the claim was lost; the pass makes no further request", "error", err)
			h.cancel()
			return
		case err != nil:
			p.log.Warn("dispatch: merge group cancel: renew the claim", "claim_expires_at", h.expiry(), "error", err)
		}
		timer.Reset(p.w.renewal())
	}
}

func (h *hold) stop() {
	select {
	case <-h.quit:
	default:
		close(h.quit)
	}
	h.done.Wait()
	h.cancel()
}

func (h *hold) expiry() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.until
}

func (h *hold) live(now time.Time) (time.Time, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost || !now.Before(h.until) || !now.Before(h.ends) {
		return time.Time{}, false
	}
	return h.ends, true
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}
