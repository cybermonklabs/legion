package redeliver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

const progressKey = "listing"

const sinceProgressKey = "since"

type listingProgress struct {
	At         time.Time `json:"at"`
	Owed       []stretch `json:"owed,omitempty"`
	OlderFirst bool      `json:"older_first,omitempty"`
}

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

type segment struct {
	bound time.Time
	owed  *stretch
}

const defaultDecisions = 10_000

const appBudgetReserve = 5

type deliveryCandidate struct {
	attempt githubapp.Delivery
	first   time.Time
	asked   bool
	due     bool
	closed  bool
}

func ciResult(event string) bool {
	return event == "check_run" || event == "check_suite" || event == "workflow_job"
}

func unprocessable(attempt githubapp.Delivery) bool {
	return groupOf(attempt.Event, attempt.StatusCode) == unprocessableGroup
}

type deliveryGroup int

const (
	eventGroup deliveryGroup = iota
	ciResultGroup
	unprocessableGroup
)

func groupOf(event string, status int) deliveryGroup {
	switch {
	case status == http.StatusUnprocessableEntity:
		return unprocessableGroup
	case ciResult(event):
		return ciResultGroup
	}
	return eventGroup
}

const lastChance = 24 * time.Hour

func compareCandidates(a, b deliveryCandidate, now time.Time) int {
	group := func(d deliveryCandidate) deliveryGroup { return groupOf(d.attempt.Event, d.attempt.StatusCode) }
	newestFirst := func(d deliveryCandidate) bool {
		return group(d) == ciResultGroup && !d.asked && now.Before(d.first.Add(retention-lastChance))
	}
	age := a.first.Compare(b.first)
	if newestFirst(a) && newestFirst(b) {
		age = -age
	}
	return cmp.Or(
		cmp.Compare(group(a), group(b)),
		falseFirst(a.asked, b.asked),
		falseFirst(newestFirst(a), newestFirst(b)),
		age,
	)
}

func falseFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}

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
	delivered  map[string]bool

	saved                  listingProgress
	headOwed, newer, older stretch
	headAt                 time.Time
	olderFirst, takeTurn   bool
	headLast               string
	budgetUnknown          bool
	budgetHeldUntil        time.Time
	progressKey            string
	headBound              time.Time
	headAdvanced           bool
	due                    map[string]bool
}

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

func (r *sweepRun) stopAtBudgetFloor() bool {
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
		r.budgetHeldUntil = until
		r.s.Logger.Warn("webhook redelivery sweep stopped short of the App's budget floor, leaving the rest to the App's other calls; the next sweep takes up where it stopped",
			append(r.s.hookAttrs(), "rate_resource", rate.Resource, "rate_limit", rate.Limit, "rate_remaining", rate.Remaining,
				"floor", rate.Limit/appBudgetReserve, "until", until.UTC().Format(time.RFC3339))...)
		if !r.dryRun {
			r.s.holdForBudget(r.ctx, until)
		}
	}
	return true
}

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
	if r.stopAtBudgetFloor() {
		return true
	}
	rate := r.report.AppRate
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
		if err := r.s.mayAsk(r.ctx); err != nil {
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
		page, err := r.s.GitHub.DeliveryPage(r.s.whileLeased(r.ctx), link)
		if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
			return true, nil
		}
		if err != nil && resuming && r.ctx.Err() == nil && !errors.Is(err, errLeaseLost) {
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
			failures = append(failures, deliveryCandidate{attempt: attempt, first: attempt.DeliveredAt})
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
		if recordUnread(err) {
			r.report.Complete = false
			r.decided[guid] = true
			finished = false
			continue
		}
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
		left, _, err := r.act(delivery, true)
		return left, err
	}
	guid := delivery.attempt.GUID
	current, revision, err := r.s.readRecord(guid)
	if recordUnread(err) {
		r.report.Complete = false
		r.decided[guid] = true
		return true, nil
	}
	if err != nil {
		return true, err
	}
	first := firstDeliveredAt(current, time.Time{})
	delivery.first = firstDeliveredAt(current, delivery.first)
	delivery.asked = current.asked()
	delivery.closed = current.closed()
	live := current.InFlight && r.s.now().Before(current.claimEndsAt())
	rescheduled := current.open() && delivery.attempt.DeliveredAt.After(current.Delivery.DeliveredAt) &&
		unprocessable(delivery.attempt) != unprocessable(current.Delivery)
	if !r.dryRun && !current.closed() && (!current.open() || delivery.first.Before(first) || rescheduled) {
		if live {
			left = true
		} else {
			current.InFlight, current.ClaimedAt = false, time.Time{}
			if !current.open() || rescheduled {
				current.Delivery = delivery.attempt
			}
			if requests := current.Attempts + current.Refusals; rescheduled && requests > 0 {
				current.NextAttemptAt = delivery.nextAttemptAt(current.LastAttemptAt, requests, r.now)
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
	delivery.due = !current.closed() && !live && !r.now.Before(current.NextAttemptAt) && r.now.Before(delivery.first.Add(retention))
	r.enqueue(delivery)
	return left, nil
}

func (r *sweepRun) enqueue(delivery deliveryCandidate) {
	guid := delivery.attempt.GUID
	if i, ok := r.queued[guid]; ok {
		queued := &r.queue[i]
		if delivery.first.Before(queued.first) {
			queued.first = delivery.first
		}
		if delivery.attempt.DeliveredAt.After(queued.attempt.DeliveredAt) {
			queued.attempt = delivery.attempt
		}
		queued.asked = queued.asked || delivery.asked
		return
	}
	if delivery.due && !r.due[guid] {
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
		r.enqueue(deliveryCandidate{
			attempt: open.record.Delivery,
			first:   firstDeliveredAt(open.record, time.Time{}),
			asked:   open.record.asked(),
			due:     !r.now.Before(attention(open.record)),
		})
	}
	now := r.s.now()
	expired := func(d deliveryCandidate) bool { return !now.Before(d.first.Add(retention)) }
	r.report.Due = &KindCounts{}
	for _, delivery := range r.queue {
		if delivery.due && !expired(delivery) && !r.decided[delivery.attempt.GUID] {
			r.report.Due.add(delivery.attempt.Event, delivery.attempt.StatusCode)
		}
	}
	slices.SortStableFunc(r.queue, func(a, b deliveryCandidate) int {
		return cmp.Or(falseFirst(expired(a), expired(b)), compareCandidates(a, b, now))
	})
	for _, delivery := range r.queue {
		guid := delivery.attempt.GUID
		if r.decided[guid] {
			continue
		}
		if (r.requests >= r.maxRequests() || r.stopAtBudgetFloor()) && !expired(delivery) {
			r.report.Complete = false
			r.report.Capped = r.report.Capped || delivery.due
			continue
		}
		if _, limited, err := r.act(delivery, r.delivered[guid]); limited || err != nil {
			return limited, err
		}
	}
	if !r.report.Complete && r.stopAtBudgetFloor() {
		r.report.Capped = false
	}
	return false, nil
}

func (r *sweepRun) act(delivery deliveryCandidate, delivered bool) (left, limited bool, err error) {
	guid := delivery.attempt.GUID
	r.decided[guid] = true
	decision, requested, err := r.s.decide(r.ctx, delivery, delivered, r.now, r.dryRun)
	if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
		r.report.Decisions = append(r.report.Decisions, decision)
		return true, true, nil
	}
	switch {
	case errors.Is(err, errNotWritten), recordUnread(err):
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

func (r *sweepRun) dropProgress() {
	if r.progressKey != "" && r.saved.held() {
		r.headAt = time.Time{}
		r.headOwed, r.newer, r.older = stretch{}, stretch{}, stretch{}
		r.saveProgress()
	}
}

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
	_, err := overReconnects(r.s.state, neverSent, func() (uint64, error) {
		if !p.held() {
			return 0, r.s.state.KeyValue.Delete(key)
		}
		value, err := json.Marshal(p)
		if err != nil {
			return 0, err
		}
		return r.s.state.KeyValue.Put(key, value)
	})
	if err != nil {
		r.s.Logger.Warn("webhook redelivery listing progress not written; the next sweep reads again what this one read", "error", bucketErr(err))
		return
	}
	r.saved = listingProgress{At: p.At, Owed: append(r.saved.Owed[:0], p.Owed...), OlderFirst: p.OlderFirst}
}

func (s *Sweeper) readProgress(key string) (listingProgress, error) {
	progress, _, err := readState[listingProgress](s.state, s.key(key), "listing progress")
	return progress, err
}
