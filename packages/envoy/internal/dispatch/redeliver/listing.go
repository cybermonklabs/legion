package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// Discovery can checkpoint a page before a request is made because open failures
// are already in the due index. The POST cap therefore never stops a GET.

// Keep listing progress until the cursor can move, even if discovery finished
// and only requests remain. Otherwise the next sweep would reread the listing.
const progressKey = "listing"

// sinceProgressKey holds the progress of the sweeps given a window of their own (Options.Since),
// apart from the running sweep's: where one stopped at its cap, which the next one takes up after
// its own window. A sweep given a window that ends its listing whole deletes it.
const sinceProgressKey = "since"

// Owed is newest first so an older reader can resume both stretches using the
// first link and the oldest bound. That reader ignores OlderFirst.
type listingProgress struct {
	At         time.Time `json:"at"`
	Owed       []stretch `json:"owed,omitempty"`
	OlderFirst bool      `json:"older_first,omitempty"`
}

// stretch is a part of GitHub's listing still owed: from the page link Next down to the first
// attempt older than Bound.
type stretch struct {
	Next  string    `json:"next"`
	Bound time.Time `json:"bound"`
}

func (p listingProgress) held() bool { return !p.At.IsZero() }

func (p listingProgress) same(q listingProgress) bool {
	return p.At.Equal(q.At) && p.OlderFirst == q.OlderFirst &&
		slices.EqualFunc(p.Owed, q.Owed, func(a, b stretch) bool {
			return a.Next == b.Next && a.Bound.Equal(b.Bound)
		})
}

// segment is one stretch of GitHub's listing a sweep reads. A non-head segment
// checkpoints into the stretch it resumed.
type segment struct {
	bound time.Time
	owed  *stretch
}

// The discovery cap leaves the current page whole so it can save a page link.
const defaultDecisions = 10_000

// appBudgetReserve sets the part of the App's budget a sweep leaves to the App's other calls
// signed with its JWT, the token mints and installation lookups every installation token needs:
// one appBudgetReserve-th of the X-RateLimit-Limit GitHub answers the sweep's own calls with. A
// sweep whose last answer leaves less than that sends GitHub nothing more and leaves the rest of
// its listing to the next sweep.
const appBudgetReserve = 5

type deliveryCandidate struct {
	attempt githubapp.Delivery
	first   time.Time
	order   candidateOrder
}

type candidateOrder uint8

const (
	fromHead candidateOrder = iota
	fromRetry
	fromBacklog
)

func (d deliveryCandidate) priority() bool {
	return d.attempt.Event == "pull_request" || d.attempt.Event == "workflow_run"
}

func compareCandidates(a, b deliveryCandidate) int {
	if a.priority() {
		if !b.priority() {
			return -1
		}
		return a.first.Compare(b.first)
	}
	if b.priority() {
		return 1
	}
	if a.order != b.order {
		return int(a.order) - int(b.order)
	}
	return b.attempt.DeliveredAt.Compare(a.attempt.DeliveredAt)
}

// sweepRun is one sweep: what it read, what it decided and how far its listing got.
type sweepRun struct {
	s          *Sweeper
	ctx        context.Context
	now        time.Time
	dryRun     bool
	continuous bool
	report     Report
	requests   int
	queue      []deliveryCandidate
	queued     map[string]int
	ready      int
	decided    map[string]bool
	// Remember successes from any stretch until the requests are chosen. The
	// number of redeliveries, not the webhook's ordinary traffic, bounds this set.
	delivered map[string]bool

	saved listingProgress
	// Only the newer stretch can absorb a remainder of the head. The older
	// stretch must keep its place even if failures keep filling the head.
	headOwed, newer, older stretch
	headAt                 time.Time
	olderFirst, takeTurn   bool
	// headLast lets an unreadable saved link resume without rereading the whole head.
	headLast string
	// budgetUnknown is an answer this sweep got that named no App budget (observe).
	budgetUnknown bool
	// progressKey is the key the sweep keeps its listing's progress under (progressKey or
	// sinceProgressKey), empty for a dry run, which writes none.
	progressKey string
	// headBound is where the head ends, and headAdvanced a head page the progress moved past.
	headBound    time.Time
	headAdvanced bool
	// due holds the open records the index says are due, which the listing may never name again:
	// the listing leaves them their share of the App's budget (discoveryCapped), and a listed one
	// is not counted twice (enqueue).
	due map[string]bool
}

// newRun starts a sweep. Its context observes every request the sweep's GitHub client sends
// (githubapp.WithRequestObserver), each one signed with the App's JWT, for the App's budget its
// answers name (observe).
func (s *Sweeper) newRun(ctx context.Context, opts Options) *sweepRun {
	run := &sweepRun{
		s: s, now: s.now(), dryRun: opts.DryRun, continuous: opts.Since.IsZero(),
		report: Report{Complete: true},
		queued: map[string]int{}, decided: map[string]bool{}, delivered: map[string]bool{},
	}
	switch {
	case opts.DryRun:
	case run.continuous:
		run.progressKey = progressKey
	default:
		run.progressKey = sinceProgressKey
	}
	run.ctx = githubapp.WithRequestObserver(ctx, run.observe)
	return run
}

// observe counts one request the sweep sent GitHub and keeps the App's budget its answer named.
// An answer that names none leaves the budget unknown, and the floor nothing to judge, which the
// sweeper says once, at INFO (budgetUnknownSaid): GitHub may answer every call of an App's JWT so,
// a lasting condition and not a fault, and a line every sweep would say the same 720 times a day.
// The client calls it on the goroutine that sent the request, the sweep's own.
func (r *sweepRun) observe(answer githubapp.RequestAnswer) {
	r.report.AppCalls++
	if answer.Rate.HasRemaining && answer.Rate.HasLimit {
		r.report.AppRate = answer.Rate
		return
	}
	if answer.Answer == 0 || r.budgetUnknown {
		return
	}
	r.budgetUnknown = true
	if !r.s.budgetUnknownSaid.CompareAndSwap(false, true) {
		return
	}
	r.s.Logger.Info("webhook redelivery sweep got an answer that names no App budget; it cannot hold to the budget's floor until an answer does",
		append(r.s.hookAttrs(), "status", answer.Answer, "path", answer.PathTemplate)...)
}

func (r *sweepRun) maxRequests() int {
	if r.s.MaxRequests > 0 {
		return r.s.MaxRequests
	}
	return defaultRequests
}

func (r *sweepRun) maxDecisions() int {
	if r.s.MaxDecisions > 0 {
		return r.s.MaxDecisions
	}
	return defaultDecisions
}

// A hold protects the App's reserve across processes, not just for this sweep.
func (r *sweepRun) budgetHalted() bool {
	rate := r.report.AppRate
	if !rate.HasRemaining || rate.Remaining >= rate.Limit/appBudgetReserve {
		return false
	}
	if !r.report.BudgetStop {
		r.report.BudgetStop = true
		until := r.now.Add(Interval)
		if rate.HasReset {
			until = time.Unix(rate.Reset, 0)
		}
		r.s.Logger.Warn("webhook redelivery sweep stopped short of the App's budget floor, leaving the rest to the App's other calls; the next sweep takes up where it stopped",
			append(r.s.hookAttrs(), "rate_resource", rate.Resource, "rate_limit", rate.Limit, "rate_remaining", rate.Remaining,
				"floor", rate.Limit/appBudgetReserve, "until", until.UTC().Format(time.RFC3339))...)
		if !r.dryRun {
			r.s.holdForBudget(r.ctx, until)
		}
	}
	return true
}

// holdForBudget records a hold on the sweep's own backoff until GitHub resets the App's budget,
// GitHub's X-RateLimit-Reset or an interval on when the answer named none, so no sweep sends a
// request while the budget stays under the floor. It is a limit like any other the sweep reads
// (limitHeld): the next sweep sends nothing before it. Its cause is the floor under the App's
// budget (budget_floor), and it is reported as a hold on the App's webhook redelivery calls alone
// (ReportHold).
func (s *Sweeper) holdForBudget(ctx context.Context, until time.Time) {
	if s.Limits == nil {
		return
	}
	wait := until.Sub(s.now())
	if wait <= 0 {
		return
	}
	recorded, err := s.Limits.Record(ctx, s.backoffScope(), wait, githubrate.CauseBudgetFloor)
	if err != nil {
		s.Logger.Warn("webhook redelivery hold for the App's budget not recorded; the next sweep may spend a request before the budget resets",
			append(s.hookAttrs(), "until", until.UTC().Format(time.RFC3339), "error", err)...)
		return
	}
	s.reportHold(recorded, 0)
}

func (r *sweepRun) discoveryCapped() bool {
	if r.budgetHalted() {
		return true
	}
	rate := r.report.AppRate
	// Leave enough of the App's remaining calls above the floor for the requests
	// already discovered. Without this reserve a long listing could use them all.
	if !r.dryRun && rate.HasRemaining && rate.Remaining-rate.Limit/appBudgetReserve+1 <= int64(min(r.ready+len(r.due), r.maxRequests())) {
		return true
	}
	return r.continuous && len(r.queue)+len(r.decided) >= r.maxDecisions()
}

func (r *sweepRun) resume(held listingProgress, headBound time.Time) segment {
	r.saved, r.headAt, r.headBound = held, held.At, headBound
	r.olderFirst = held.OlderFirst
	r.report.Since = headBound
	if len(held.Owed) > 0 {
		r.report.Resumed = true
		r.older = held.Owed[len(held.Owed)-1]
		if len(held.Owed) > 1 {
			r.newer = held.Owed[0]
		}
		floor := r.now.Add(-retention)
		for _, owed := range held.Owed {
			bound := later(owed.Bound, floor)
			if bound.Before(r.report.Since) {
				r.report.Since = bound
			}
		}
	}
	return segment{bound: headBound}
}

func (r *sweepRun) readListing(head segment) (limited bool, err error) {
	floor := r.now.Add(-retention)
	older := segment{owed: &r.older, bound: later(r.older.Bound, floor)}
	newer := segment{owed: &r.newer, bound: later(r.newer.Bound, floor)}
	order := [3]segment{head, newer, older}
	if r.continuous && !r.older.Bound.IsZero() {
		r.takeTurn = !r.dryRun
		if r.olderFirst {
			order = [3]segment{older, head, newer}
		}
	}
	for _, seg := range order {
		if seg.owed != nil && seg.owed.Bound.IsZero() {
			continue
		}
		if limited, err := r.read(seg); limited || err != nil {
			return limited, err
		}
	}
	return false, nil
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// If GitHub rejects a saved link, read on from the last page of the head,
// or the newest attempts if the head has not been read yet.
func (r *sweepRun) read(seg segment) (limited bool, err error) {
	var link string
	resuming := seg.owed != nil
	if resuming {
		link = seg.owed.Next
	}
	unfinished := false
	for {
		if r.discoveryCapped() {
			r.report.Complete = false
			return false, nil
		}
		if err := r.s.limitHeld(r.ctx); err != nil {
			if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
				return true, nil
			}
			return false, r.listingFailed(seg, err)
		}
		if r.takeTurn {
			r.olderFirst = !r.olderFirst
			r.takeTurn = false
		}
		r.report.ListingRequests++
		page, err := r.s.GitHub.DeliveryPage(r.ctx, link)
		if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
			return true, nil
		}
		if err != nil && resuming && r.ctx.Err() == nil {
			r.s.Logger.Warn("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead",
				append(r.s.hookAttrs(), "bound", seg.bound.Format(time.RFC3339), "error", err)...)
			resuming = false
			link = r.headLast
			continue
		}
		if err != nil {
			return false, r.listingFailed(seg, err)
		}
		reached, finished, err := r.discoverPage(page.Attempts, seg)
		if err != nil {
			return false, err
		}
		ended := reached || page.Next == ""
		unfinished = unfinished || !finished
		if !unfinished && r.progressKey != "" {
			r.advance(seg, page.Next, ended)
		}
		if ended {
			if seg.owed == nil {
				r.headLast = link
			}
			return false, nil
		}
		resuming = false
		link = page.Next
	}
}

// listingFailed is the error of a listing request that failed with err, which the running
// sweep's attempt at reading GitHub records (githubreads).
func (r *sweepRun) listingFailed(seg segment, err error) error {
	err = fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
	githubreads.NoteFailure(r.ctx, err)
	return err
}

func (r *sweepRun) discoverPage(attempts []githubapp.Delivery, seg segment) (reached, finished bool, err error) {
	failed := map[string]int{}
	var failures []deliveryCandidate
	okHere := map[string]bool{}
	var redelivered []string
	order := fromBacklog
	if seg.owed == nil {
		order = fromHead
	}
	for _, attempt := range attempts {
		if attempt.DeliveredAt.Before(seg.bound) {
			reached = true
			break
		}
		r.report.DeliveriesInWindow++
		guid := attempt.GUID
		if attempt.Status == "OK" {
			okHere[guid] = true
			if attempt.Redelivery && !r.delivered[guid] {
				r.delivered[guid] = true
				redelivered = append(redelivered, guid)
			}
			continue
		}
		r.report.Listed++
		if i, seen := failed[guid]; seen {
			failures[i].first = attempt.DeliveredAt
		} else {
			failed[guid] = len(failures)
			failures = append(failures, deliveryCandidate{attempt: attempt, first: attempt.DeliveredAt, order: order})
		}
	}
	finished = true
	for _, delivery := range failures {
		guid := delivery.attempt.GUID
		if r.decided[guid] {
			continue
		}
		if !r.canKey(guid) {
			continue
		}
		left, err := r.discover(delivery, okHere[guid] || r.delivered[guid])
		if err != nil {
			return reached, false, err
		}
		finished = finished && !left
	}
	for _, guid := range redelivered {
		if _, listedFailed := failed[guid]; listedFailed || r.decided[guid] {
			continue
		}
		delivery, found, err := r.s.openRedelivered(guid, r.now)
		if err != nil {
			return reached, false, err
		}
		if found {
			left, _, err := r.act(deliveryCandidate{attempt: delivery}, true)
			if err != nil {
				return reached, false, err
			}
			finished = finished && !left
		}
	}
	return reached, finished, nil
}

func (r *sweepRun) canKey(guid string) bool {
	if refused := r.s.keyRefusal(guid, r.now); refused != nil {
		r.s.Logger.Warn("webhook redelivery left out a delivery whose GUID the bucket cannot key",
			"guid", githubapp.ShownBody(guid), "error", refused)
		return false
	}
	return true
}

func (r *sweepRun) discover(delivery deliveryCandidate, delivered bool) (left bool, err error) {
	if delivered {
		// An OK page must not be checkpointed past a live claim before the
		// success can close the record. The index cannot tell us about the OK.
		left, _, err := r.act(delivery, true)
		return left, err
	}
	guid := delivery.attempt.GUID
	current, revision, err := r.s.readRecord(guid)
	if err != nil {
		return true, err
	}
	first := firstDeliveredAt(current, time.Time{})
	delivery.first = firstDeliveredAt(current, delivery.first)
	live := current.InFlight && r.s.now().Before(current.claimEndsAt())
	if !r.dryRun && !current.closed() && (!current.open() || delivery.first.Before(first)) {
		if live {
			left = true
		} else {
			if !current.open() {
				current.Delivery = delivery.attempt
			}
			current.FirstDeliveredAt = delivery.first
			_, written, _ := r.s.writeRecord(guid, &current, revision, r.s.now())
			if !written {
				r.report.Complete = false
				r.decided[guid] = true
				return true, nil
			}
		}
		if left {
			r.report.Complete = false
		}
	}
	r.enqueue(delivery, !current.closed() && !live && !r.now.Before(current.NextAttemptAt) && r.now.Before(delivery.first.Add(retention)))
	return left, nil
}

func (r *sweepRun) enqueue(delivery deliveryCandidate, ready bool) {
	guid := delivery.attempt.GUID
	if i, ok := r.queued[guid]; ok {
		queued := &r.queue[i]
		if delivery.first.Before(queued.first) {
			queued.first = delivery.first
		}
		promoteToHead := delivery.order == fromHead && queued.order != fromHead
		if delivery.attempt.DeliveredAt.After(queued.attempt.DeliveredAt) ||
			(promoteToHead && delivery.attempt.DeliveredAt.Equal(queued.attempt.DeliveredAt)) {
			queued.attempt = delivery.attempt
		}
		if promoteToHead {
			queued.order = fromHead
		}
		return
	}
	if ready && !r.due[guid] {
		r.ready++
	}
	r.queued[guid] = len(r.queue)
	r.queue = append(r.queue, delivery)
}

func (r *sweepRun) requestDue(unlisted []openRecord) (limited bool, err error) {
	for _, open := range unlisted {
		if r.decided[open.guid] {
			continue
		}
		if _, listed := r.queued[open.guid]; !listed && !r.canKey(open.guid) {
			continue
		}
		order := fromBacklog
		if open.record.Attempts+open.record.Refusals > 0 || open.record.InFlight {
			order = fromRetry
		}
		r.enqueue(deliveryCandidate{
			attempt: open.record.Delivery,
			first:   firstDeliveredAt(open.record, time.Time{}),
			order:   order,
		}, false)
	}
	// A delivery past GitHub's 72 hours costs no request, so it goes after every one still worth one.
	now := r.s.now()
	expired := func(d deliveryCandidate) bool { return !now.Before(d.first.Add(retention)) }
	slices.SortStableFunc(r.queue, func(a, b deliveryCandidate) int {
		if ea, eb := expired(a), expired(b); ea != eb {
			if ea {
				return 1
			}
			return -1
		}
		return compareCandidates(a, b)
	})
	for _, delivery := range r.queue {
		guid := delivery.attempt.GUID
		if r.decided[guid] {
			continue
		}
		// A delivery past GitHub's 72 hours sends GitHub nothing, so it is still settled once the
		// requests are spent; only the others wait for the next sweep.
		if (r.requests >= r.maxRequests() || r.budgetHalted()) && !expired(delivery) {
			r.report.Complete = false
			continue
		}
		if _, limited, err := r.act(delivery, r.delivered[guid]); limited || err != nil {
			return limited, err
		}
	}
	if !r.report.Complete {
		r.budgetHalted()
	}
	return false, nil
}

// act decides one delivery and adds the decision to the report. It answers whether the delivery
// is left to a later sweep -- a write of its state the bucket refused, or GitHub's OK attempt a live
// claim kept this sweep from recording, which a later listing may no longer return -- and whether
// a rate limit stopped the sweep. Either leaves the sweep incomplete.
func (r *sweepRun) act(delivery deliveryCandidate, delivered bool) (left, limited bool, err error) {
	guid := delivery.attempt.GUID
	r.decided[guid] = true
	decision, requested, err := r.s.decide(r.ctx, delivery, delivered, r.now, r.dryRun)
	if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
		r.report.Decisions = append(r.report.Decisions, decision)
		return true, true, nil
	}
	switch {
	case errors.Is(err, errNotWritten):
		// The delivery's last write did not land, so it is decided again: the cursor stays
		// where it was, and the rest of the window is still worth deciding now. A decision
		// that carries an outcome reached that outcome before the write failed -- GitHub's
		// answer to a request, or a delivery past the 72 hours -- so it is reported; one
		// that carries none settled nothing, and is left out rather than counted as a
		// delivery no outcome accounts for.
		r.report.Complete = false
		left = true
		if decision.Outcome != "" {
			r.report.Decisions = append(r.report.Decisions, decision)
		}
	case err != nil:
		return true, false, err
	default:
		r.report.Decisions = append(r.report.Decisions, decision)
		if delivered && decision.Outcome == ClaimedElsewhere {
			r.report.Complete = false
			left = true
		}
	}
	if requested {
		r.requests++
		if r.s.Pace > 0 {
			if err := r.s.clock().Sleep(r.ctx, r.s.Pace); err != nil {
				return true, false, err
			}
		}
	}
	return left, false, nil
}

// openRedelivered reads the record of a delivery whose OK redelivery the listing returned and no
// failed attempt of, and answers the attempt the record holds when the record is still open, so the
// sweep closes it then (decide): its index entry may not be due for most of an hour, by when a
// listing back to the cursor no longer returns that attempt, and a record left to its entry would
// be asked for again and again until it expired. A delivery has a record only because an attempt
// of it failed, so the only OK attempt it can have after that is a redelivery, the sweep's own or
// one a person asked GitHub for; a read for every OK attempt would cost the bucket a read for
// nearly every delivery the hook receives. A GUID the bucket cannot key holds no record, since no
// write of one can land, and is passed over unread (keyRefusal).
func (s *Sweeper) openRedelivered(guid string, now time.Time) (githubapp.Delivery, bool, error) {
	if s.keyRefusal(guid, now) != nil {
		return githubapp.Delivery{}, false, nil
	}
	current, revision, err := s.readRecord(guid)
	if err != nil {
		return githubapp.Delivery{}, false, err
	}
	if revision == 0 || !current.open() {
		return githubapp.Delivery{}, false, nil
	}
	return current.Delivery, true, nil
}

// A checkpoint can skip only pages whose discoveries, including any OK redelivery, are durable.
func (r *sweepRun) advance(seg segment, next string, ended bool) {
	if seg.owed != nil {
		if ended {
			*seg.owed = stretch{}
		} else {
			seg.owed.Next = next
		}
	} else {
		r.headAdvanced = true
		r.headAt = r.now
		if ended {
			r.headOwed = stretch{}
			if !r.owesPages() {
				return
			}
		} else {
			r.headOwed = stretch{Next: next, Bound: seg.bound}
		}
	}
	r.saveProgress()
}

func (r *sweepRun) owesPages() bool {
	return !r.headOwed.Bound.IsZero() || !r.newer.Bound.IsZero() || !r.older.Bound.IsZero()
}

// keepProgress writes the progress of a sweep that ends incomplete, when it got further than the
// bucket says. A sweep given a window whose head finished no page -- a limit, a hold or a cap
// stopped it at its first page -- owes its whole window, kept as a stretch read from the newest
// attempts before whatever an earlier such sweep left, so the next one reads it however far its own
// window has moved on.
func (r *sweepRun) keepProgress() {
	if r.progressKey == "" {
		return
	}
	if r.progressKey == sinceProgressKey && !r.headAdvanced {
		r.headAt = r.now
		r.headOwed = stretch{Bound: r.headBound}
	}
	r.saveProgress()
}

// dropProgress deletes the progress the bucket holds once a sweep ends its listing whole: a running
// sweep that writes its cursor, or a sweep given a window that owes nothing more.
func (r *sweepRun) dropProgress() {
	if r.progressKey != "" && r.saved.held() {
		r.headAt = time.Time{}
		r.headOwed, r.newer, r.older = stretch{}, stretch{}, stretch{}
		r.saveProgress()
	}
}

// Overlapping sweeps checkpoint only pages they finished. Replacing another
// sweep's progress or losing a write can make a later sweep reread pages.
func (r *sweepRun) saveProgress() {
	var owed [2]stretch
	p := listingProgress{At: r.headAt, Owed: owed[:0]}
	newer := r.newer
	if !r.headOwed.Bound.IsZero() {
		newer = r.headOwed
		if !r.newer.Bound.IsZero() && r.newer.Bound.Before(newer.Bound) {
			newer.Bound = r.newer.Bound
		}
	}
	if !newer.Bound.IsZero() {
		p.Owed = append(p.Owed, newer)
	}
	if !r.older.Bound.IsZero() {
		p.Owed = append(p.Owed, r.older)
	}
	p.OlderFirst = len(p.Owed) > 0 && r.olderFirst
	if p.same(r.saved) {
		return
	}

	key := r.s.key(r.progressKey)
	var err error
	if p.held() {
		var value []byte
		if value, err = json.Marshal(p); err == nil {
			_, err = r.s.state.Put(key, value)
		}
	} else {
		err = r.s.state.Delete(key)
	}
	if err != nil {
		r.s.Logger.Warn("webhook redelivery listing progress not written; the next sweep reads again what this one read", "error", bucketErr(err))
		return
	}
	r.saved = listingProgress{At: p.At, Owed: append(r.saved.Owed[:0], p.Owed...), OlderFirst: p.OlderFirst}
}

// readProgress reads the listing progress held under key, the zero value when none is held.
func (s *Sweeper) readProgress(key string) (listingProgress, error) {
	progress, _, err := readState[listingProgress](s.state, s.key(key), "listing progress")
	return progress, err
}
