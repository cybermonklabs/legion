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
)

const progressKey = "listing"

type listingProgress struct {
	At         time.Time `json:"at"`
	Judged     int64     `json:"judged,omitempty"`
	Owed       []stretch `json:"owed,omitempty"`
	OlderFirst bool      `json:"older_first,omitempty"`
}

type stretch struct {
	Next   string    `json:"next"`
	Bound  time.Time `json:"bound"`
	Judged int64     `json:"judged,omitempty"`
}

func (p listingProgress) held() bool { return !p.At.IsZero() }

func (p listingProgress) same(q listingProgress) bool {
	return p.At.Equal(q.At) && p.Judged == q.Judged && p.OlderFirst == q.OlderFirst &&
		slices.EqualFunc(p.Owed, q.Owed, func(a, b stretch) bool {
			return a.Next == b.Next && a.Bound.Equal(b.Bound) && a.Judged == b.Judged
		})
}

const maxOwed = 4

func keepOwed(owed []stretch) []stretch {
	kept := make([]stretch, 0, len(owed))
	for _, next := range owed {
		if i := slices.IndexFunc(kept, func(k stretch) bool { return k.Next == next.Next }); i >= 0 {
			kept[i] = merge(kept[i], next)
			continue
		}
		kept = append(kept, next)
	}
	for len(kept) > maxOwed {
		i := len(kept) - 3
		kept[i] = merge(kept[i], kept[i+1])
		kept = slices.Delete(kept, i+1, i+2)
	}
	return kept
}

func merge(a, b stretch) stretch {
	bound, judged := a.Bound, a.Judged
	if b.Bound.Before(bound) {
		bound = b.Bound
	}
	if b.Judged != 0 && (judged == 0 || b.Judged < judged) {
		judged = b.Judged
	}
	return stretch{Next: a.Next, Bound: bound, Judged: judged}
}

func mergeAll(owed []stretch) stretch {
	merged := owed[0]
	for _, next := range owed[1:] {
		merged = merge(merged, next)
	}
	return merged
}

type segment struct {
	from    string
	bound   time.Time
	head    bool
	stored  bool
	answers bool
	// last says the pages of OK attempts are read for a due delivery near its expiry
	// (lastReadBackCall).
	last   bool
	judged int64
	late   *lateness
}

func (s segment) status() githubapp.DeliveryStatus {
	if s.answers {
		return githubapp.Successes
	}
	return githubapp.Failures
}

func (s segment) ends(attempt githubapp.Delivery) bool {
	return attempt.DeliveredAt.Before(s.bound) && (s.judged == 0 || attempt.ID <= s.judged)
}

func (s segment) owedFrom(next string) stretch {
	return stretch{Next: next, Bound: s.bound, Judged: s.judged}
}

const defaultDecisions = 10_000

const defaultListingPages = 600

const appBudgetFloorPercent = 30

func budgetFloor(limit int64) int64 {
	return limit * appBudgetFloorPercent / 100
}

func underBudgetFloor(rate githubapp.RateHeaders) bool {
	return rate.HasRemaining && rate.Remaining < budgetFloor(rate.Limit)
}

type candidateOrder uint8

const (
	fromHead candidateOrder = iota
	fromRetry
	fromBacklog
	fromIndexedBacklog
)

type deliveryCandidate struct {
	attempt githubapp.Delivery
	first   time.Time
	below   *lateAttempt
	order   candidateOrder
	ready   bool
}

func recoveryPriority(event string) bool {
	return event == "pull_request" || event == "workflow_run"
}

func retryDeadline(event string, first time.Time) (deadline time.Time, priority bool) {
	if !recoveryPriority(event) {
		return time.Time{}, false
	}
	return first.Add(retention - Interval), true
}

func compareCandidates(a, b deliveryCandidate) int {
	if pa, pb := recoveryPriority(a.attempt.Event), recoveryPriority(b.attempt.Event); pa != pb {
		if pa {
			return -1
		}
		return 1
	} else if pa {
		if order := a.first.Compare(b.first); order != 0 {
			return order
		}
	}
	if a.order != b.order {
		return int(a.order) - int(b.order)
	}
	if a.order == fromBacklog {
		return 0
	}
	if order := b.attempt.DeliveredAt.Compare(a.attempt.DeliveredAt); order != 0 {
		return order
	}
	if a.attempt.ID > b.attempt.ID {
		return -1
	}
	if a.attempt.ID < b.attempt.ID {
		return 1
	}
	return 0
}

type sweepRun struct {
	s               *Sweeper
	ctx             context.Context
	now             time.Time
	report          Report
	requests        int
	queue           []deliveryCandidate
	queued          map[string]int
	due             map[string]bool
	ready           int
	decided         map[string]bool
	delivered       map[string]bool
	progress, saved listingProgress
	unfinished      bool
	owed            []stretch
	oldestStarted   bool
	headLast        string
	budgetUnknown   bool
	judged          *judgedAttempt
	answers         answerWindow
	awaiting        map[string]awaitedRequest
	answersRead     bool
	answersStop     string
	answersHeld     bool
	// refusedAsked counts the requests the run sent for deliveries the listener answered 400 or
	// 422 (refusedRequests).
	refusedAsked int
	// pools are the calls the run took from the hook's hourly allowance and has not sent, by the
	// kind of call they are for (calls.go); callsOut says why the run may take no more, and
	// shareUsed which kinds used their share. clockStamp is the bucket's clock the run last read,
	// at clockAt by the run's own clock (readBucketClock).
	pools      [callKinds]callPool
	callsOut   error
	shareUsed  [callKinds]bool
	clockStamp time.Time
	clockAt    time.Time
	// ctx carries the permit of the redelivery requests (requestCall), listingCtx that of the pages
	// of failed attempts, readBackCtx that of the pages of OK attempts, and lastReadBackCtx that of
	// the pages of OK attempts a due delivery near its expiry waits for.
	listingCtx, readBackCtx, lastReadBackCtx context.Context
}

func (s *Sweeper) newRun(ctx context.Context) *sweepRun {
	run := &sweepRun{
		s: s, now: s.now(),
		report:    Report{Complete: true},
		decided:   map[string]bool{},
		delivered: map[string]bool{},
		queued:    map[string]int{},
	}
	observed := githubapp.WithRequestObserver(ctx, run.observe)
	run.ctx = githubapp.WithRESTRequestPermit(observed, run.permit(requestCall))
	run.listingCtx = githubapp.WithRESTRequestPermit(observed, run.permit(listingCall))
	run.readBackCtx = githubapp.WithRESTRequestPermit(observed, run.permit(readBackCall))
	run.lastReadBackCtx = githubapp.WithRESTRequestPermit(observed, run.permit(lastReadBackCall))
	return run
}

func (r *sweepRun) observe(answer githubapp.RequestAnswer) { r.observeAs(answer, Caller) }

func (r *sweepRun) observeAs(answer githubapp.RequestAnswer, caller string) {
	r.report.AppCalls++
	call := "redeliver"
	if answer.Method == "GET" {
		call = "list"
	}
	r.s.Requests.Inc([2]string{"call", call}, [2]string{"caller", caller})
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

func (r *sweepRun) maxListingPages() int {
	if r.s.MaxListingPages > 0 {
		return r.s.MaxListingPages
	}
	return defaultListingPages
}

func (r *sweepRun) budgetHalted() bool {
	rate := r.report.AppRate
	if !underBudgetFloor(rate) {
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
				"floor", budgetFloor(rate.Limit), "until", until.UTC().Format(time.RFC3339))...)
		r.s.holdForBudget(r.ctx, until)
	}
	return true
}

func (s *Sweeper) holdForBudget(_ context.Context, until time.Time) {
	now := s.now()
	revise := holdUntil(until)
	var wrote bool
	next, err := s.updateHold(func(current hold) (hold, bool) {
		next, changed := revise(current)
		wrote = changed
		return next, changed
	})
	if err != nil {
		s.Logger.Warn("webhook redelivery hold for the App's budget not recorded; the next sweep may spend a request before the budget resets",
			append(s.hookAttrs(), "until", until.UTC().Format(time.RFC3339), "error", bucketErr(err))...)
	} else if wrote {
		s.reportHold(next, now, githubrate.CauseBudgetFloor, 0)
	}
}

func (r *sweepRun) discoveryCapped() bool {
	rate := r.report.AppRate
	return len(r.queue)+len(r.decided) >= r.maxDecisions() ||
		rate.HasRemaining && rate.Remaining-budgetFloor(rate.Limit)+1 <= int64(min(r.ready+len(r.due), r.maxRequests()))
}

func (r *sweepRun) atPageCap() bool {
	return r.report.ListingRequests >= r.maxListingPages()
}

// atBacklogShare stops the head of the listing and the read-back at half the sweep's page cap while
// the listing owes older pages, so the owed pages get the other half. A read-back for a delivery near
// its expiry (segment.last) does not stop here: the hook's hourly allowance and the page cap bound
// it, and a stop here could let the delivery expire with calls left in the hour.
func (r *sweepRun) atBacklogShare(seg segment) bool {
	return len(r.owed) > 0 && (seg.head || (seg.answers && !seg.last)) && r.report.ListingRequests >= max(1, r.maxListingPages()/2)
}

// resume takes up held, the listing progress to list from, and stored, the progress the bucket
// holds, which each later save compares with.
func (r *sweepRun) resume(held, stored listingProgress) {
	r.progress, r.saved = held, stored
	if len(held.Owed) == 0 {
		return
	}
	r.report.Resumed = true
	r.owed = keepOwed(held.Owed)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (r *sweepRun) readListing(head segment, due []openRecord, heldAnswers answersProgress) (bool, error) {
	var listErr error
	if r.progress.OlderFirst && len(r.owed) > 0 {
		limited, err := r.readOldest()
		if limited {
			return true, err
		}
		listErr = err
	}
	if listErr == nil {
		limited, err := r.read(head)
		if limited {
			return true, err
		}
		if err != nil && !r.oldestStarted && len(r.owed) > 0 {
			r.progress.OlderFirst = true
		}
		listErr = err
	}
	awaiting := r.awaited(due)
	if len(awaiting) > 0 || heldAnswers.held() {
		if limited, err := r.readAnswers(awaiting, heldAnswers); limited || err != nil {
			return limited, errors.Join(listErr, err)
		}
	}
	if listErr != nil {
		return false, listErr
	}
	return r.readOwed()
}

// errRepeatedLink is a page whose next link the same stretch of the listing has followed already:
// following it would read the same pages again until the page cap.
var errRepeatedLink = errors.New("GitHub's next page link repeats one this stretch of the listing followed already")

func (r *sweepRun) read(seg segment) (limited bool, err error) {
	link := seg.from
	if seg.answers {
		r.answersRead, r.answersStop = false, link
	}
	unfinished := false
	followed := map[string]bool{}
	for {
		discoveryCapped := !seg.answers && r.discoveryCapped()
		if r.budgetHalted() || r.atPageCap() || discoveryCapped || r.atBacklogShare(seg) {
			r.stopReading(seg, link, discoveryCapped)
			return false, nil
		}
		if r.s.ListingPace > 0 && r.report.ListingRequests > 0 {
			if err := r.s.clock().Sleep(r.ctx, r.s.ListingPace); err != nil {
				return false, err
			}
		}
		if err := r.s.limitHeld(r.ctx); err != nil {
			if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
				return true, nil
			}
			return false, r.listingFailed(seg, err)
		}
		kind, ctx := listingCall, r.listingCtx
		if seg.answers {
			kind, ctx = readBackCall, r.readBackCtx
			if seg.last {
				kind, ctx = lastReadBackCall, r.lastReadBackCtx
			}
		}
		if !r.mayCall(kind) {
			r.stopReading(seg, link, false)
			return false, nil
		}
		if !seg.head && !seg.answers {
			r.oldestStarted = true
			r.progress.OlderFirst = false
		}
		r.report.ListingRequests++
		if seg.answers {
			r.report.AnswerRequests++
		}
		callCtx, cancel := r.s.callContext(ctx)
		page, err := r.s.GitHub.DeliveryPage(callCtx, seg.status(), link)
		cancel()
		if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
			return true, nil
		}
		if callsRefused(err) {
			// The allowance refused a transport attempt of this page, as a redirect at its last
			// call: the page was not read, and a later sweep reads it.
			r.stopReading(seg, link, false)
			return false, nil
		}
		if err != nil && seg.stored && link == seg.from && r.ctx.Err() == nil {
			r.s.Logger.Warn("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead",
				append(r.s.hookAttrs(), "bound", seg.bound.Format(time.RFC3339), "error", err)...)
			r.giveUp()
			seg = segment{from: r.headLast, bound: r.owed[0].Bound, judged: r.owed[0].Judged}
			link = seg.from
			followed = map[string]bool{}
			continue
		}
		if err != nil {
			return false, r.listingFailed(seg, err)
		}
		followed[link] = true
		if page.Next != "" && followed[page.Next] {
			return false, r.listingFailed(seg, errRepeatedLink)
		}
		if seg.head && link == "" && len(page.Attempts) > 0 && !seg.ends(page.Attempts[0]) {
			newest := page.Attempts[0]
			r.judged = &judgedAttempt{ID: newest.ID, DeliveredAt: newest.DeliveredAt}
		}
		reached, finished, limited, err := r.decidePage(page.Attempts, seg)
		if limited || err != nil {
			return limited, err
		}
		ended := reached || page.Next == ""
		if seg.answers {
			unfinished = unfinished || !finished
			if !unfinished {
				r.answersStop = page.Next
			}
			if ended {
				r.answersRead = !unfinished
			}
		} else {
			r.advance(seg, finished, page.Next, ended)
		}
		if ended {
			if seg.head {
				r.headLast = link
			}
			return false, nil
		}
		link = page.Next
	}
}

// stopReading leaves the rest of seg from link to a later sweep: the run is not complete, and the
// head's unread stretch is owed. discoveryCapped says the run stopped at its decision cap, so a
// resumed run that read none of the older stretches reads them first next time.
func (r *sweepRun) stopReading(seg segment, link string, discoveryCapped bool) {
	r.report.Complete = false
	if discoveryCapped && r.report.Resumed && len(r.owed) > 0 && !r.oldestStarted {
		r.progress.OlderFirst = true
	}
	if seg.head && link != "" {
		r.owed = keepOwed(append([]stretch{seg.owedFrom(link)}, r.owed...))
	}
}

func (r *sweepRun) listingFailed(seg segment, err error) error {
	return fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
}

func (r *sweepRun) decidePage(attempts []githubapp.Delivery, seg segment) (reached, finished, limited bool, err error) {
	failed := map[string]int{}
	var failures []deliveryCandidate
	var redelivered []string
	order := fromBacklog
	if seg.head {
		order = fromHead
	}
	for _, attempt := range attempts {
		if seg.ends(attempt) {
			reached = true
			break
		}
		seg.late.listed(attempt)
		r.report.DeliveriesInWindow++
		guid := attempt.GUID
		if attempt.Status == "OK" {
			_, awaited := r.awaiting[guid]
			if (attempt.Redelivery || awaited) && !r.delivered[guid] {
				r.delivered[guid] = true
				redelivered = append(redelivered, guid)
			}
			continue
		}
		r.report.Listed++
		if i, seen := failed[guid]; seen {
			failures[i].first = earliest(failures[i].first, attempt.DeliveredAt)
		} else {
			failed[guid] = len(failures)
			failures = append(failures, deliveryCandidate{
				attempt: attempt, first: attempt.DeliveredAt, below: seg.late.below(attempt), order: order,
			})
		}
	}
	finished = true
	for _, candidate := range failures {
		guid := candidate.attempt.GUID
		if r.decided[guid] {
			continue
		}
		if r.delivered[guid] {
			left, limited, err := r.act(candidate, true)
			if limited || err != nil {
				return reached, false, limited, err
			}
			finished = finished && !left
			continue
		}
		left, err := r.discover(candidate)
		if err != nil {
			return reached, false, false, err
		}
		finished = finished && !left
	}
	for _, guid := range redelivered {
		if _, listedFailed := failed[guid]; listedFailed || r.decided[guid] {
			continue
		}
		delivery, found, err := r.s.openRedelivered(guid, r.now)
		if err != nil {
			return reached, false, false, err
		}
		if !found {
			continue
		}
		candidate := deliveryCandidate{attempt: delivery, first: delivery.DeliveredAt}
		if i, queued := r.queued[guid]; queued {
			candidate = r.queue[i]
		}
		left, limited, err := r.act(candidate, true)
		if limited || err != nil {
			return reached, false, limited, err
		}
		finished = finished && !left
	}
	return reached, finished, false, nil
}

func (r *sweepRun) discover(candidate deliveryCandidate) (left bool, err error) {
	guid := candidate.attempt.GUID
	if !r.canKey(guid) {
		return false, nil
	}
	current, revision, err := r.s.readRecord(guid)
	if err != nil {
		return true, err
	}
	first := firstDeliveredAt(current, time.Time{})
	candidate.first = earliest(first, candidate.first)
	live := current.InFlight && r.s.now().Before(current.claimEndsAt())
	newestUnclaimed := candidate.attempt.ID > current.Delivery.ID &&
		!current.InFlight && current.LastAttemptAt.IsZero() && current.Attempts+current.Refusals == 0 && current.Seen == 0
	if !current.closed() && (!current.open() || candidate.first.Before(first) || newestUnclaimed) {
		if live {
			r.report.Complete, left = false, true
		} else {
			if !current.open() || newestUnclaimed {
				current.Delivery = candidate.attempt
			}
			current.FirstDeliveredAt = candidate.first
			if _, written, err := r.s.writeRecord(guid, &current, revision, r.now); !written {
				if err != nil && !errors.Is(err, errNotWritten) {
					return true, err
				}
				r.report.Complete = false
				r.decided[guid] = true
				return true, nil
			}
		}
	}
	candidate.ready = !current.closed() && !live && !r.now.Before(current.NextAttemptAt) &&
		r.now.Before(candidate.first.Add(retention))
	r.enqueue(candidate)
	return left, nil
}

func (r *sweepRun) canKey(guid string) bool {
	if refused := r.s.keyRefusal(guid, r.now); refused != nil {
		r.s.Logger.Warn("webhook redelivery left out a delivery whose GUID the bucket cannot key",
			"guid", githubapp.ShownBody(guid), "error", refused)
		return false
	}
	return true
}

func (r *sweepRun) enqueue(candidate deliveryCandidate) {
	guid := candidate.attempt.GUID
	if i, ok := r.queued[guid]; ok {
		queued := &r.queue[i]
		queued.first = earliest(queued.first, candidate.first)
		if candidate.attempt.DeliveredAt.After(queued.attempt.DeliveredAt) ||
			(candidate.attempt.DeliveredAt.Equal(queued.attempt.DeliveredAt) && candidate.attempt.ID > queued.attempt.ID) {
			queued.attempt, queued.below = candidate.attempt, candidate.below
		}
		queued.order = min(queued.order, candidate.order)
		if candidate.ready && !queued.ready && !r.due[guid] {
			r.ready++
		}
		queued.ready = queued.ready || candidate.ready
		return
	}
	if candidate.ready && !r.due[guid] {
		r.ready++
	}
	r.queued[guid] = len(r.queue)
	r.queue = append(r.queue, candidate)
}

func (r *sweepRun) requestDue(unlisted []openRecord) (limited bool, err error) {
	for _, open := range unlisted {
		if r.decided[open.guid] {
			continue
		}
		if _, queued := r.queued[open.guid]; !queued && !r.canKey(open.guid) {
			continue
		}
		order := fromIndexedBacklog
		if open.record.Attempts+open.record.Refusals > 0 || open.record.InFlight {
			order = fromRetry
		}
		r.enqueue(deliveryCandidate{
			attempt: open.record.Delivery,
			first:   firstDeliveredAt(open.record, time.Time{}),
			order:   order,
		})
	}
	now := r.s.now()
	expired := func(candidate deliveryCandidate) bool { return !now.Before(candidate.first.Add(retention)) }
	// A delivery GitHub keeps no longer than expiringWithin more is asked for before the others,
	// oldest expiry first: the calls the hook's hourly allowance holds now may be the last it has
	// before that delivery expires.
	expiring := func(candidate deliveryCandidate) bool {
		return !now.Before(candidate.first.Add(retention - expiringWithin))
	}
	slices.SortStableFunc(r.queue, func(a, b deliveryCandidate) int {
		if ea, eb := expired(a), expired(b); ea != eb {
			if ea {
				return 1
			}
			return -1
		}
		if ea, eb := expiring(a), expiring(b); ea != eb {
			if ea {
				return -1
			}
			return 1
		} else if ea {
			if order := a.first.Compare(b.first); order != 0 {
				return order
			}
		}
		return compareCandidates(a, b)
	})
	for _, candidate := range r.queue {
		guid := candidate.attempt.GUID
		if r.decided[guid] {
			continue
		}
		if (r.requests >= r.maxRequests() || r.budgetHalted()) && !r.delivered[guid] && !expired(candidate) {
			r.report.Complete = false
			continue
		}
		if _, limited, err := r.act(candidate, r.delivered[guid]); limited || err != nil {
			return limited, err
		}
	}
	for _, open := range unlisted {
		if !r.decided[open.guid] && open.at.Before(minute(r.now.Add(-cursorOverlap))) {
			r.report.Complete = false
		}
	}
	if r.budgetHalted() {
		r.report.Complete = false
	}
	return false, nil
}

func (r *sweepRun) act(candidate deliveryCandidate, delivered bool) (left, limited bool, err error) {
	guid, below := candidate.attempt.GUID, candidate.below
	r.decided[guid] = true
	var late func(context.Context) context.Context
	if below != nil && below.past {
		late = r.lateContext
	}
	decision, requested, err := r.s.decide(r.ctx, candidate, delivered, r.now, late, r.answers, r.refusedAsked < refusedRequests, r.mayRequest)
	if requested && refusedByListener(decision.StatusCode) {
		r.refusedAsked++
	}
	if decision.held {
		delete(r.decided, guid)
		return false, false, nil
	}
	if below != nil && decision.unseen && decision.Outcome != "" {
		r.countLate(decision, *below)
	}
	if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
		r.report.Decisions = append(r.report.Decisions, decision)
		return true, true, nil
	}
	switch {
	case errors.Is(err, errNotWritten):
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

func (r *sweepRun) advance(seg segment, finished bool, next string, ended bool) {
	if !finished {
		r.unfinished = true
	}
	if !seg.head {
		if i := r.reading(); ended {
			r.owed = slices.Delete(r.owed, i, i+1)
		} else {
			r.owed[i].Next = next
		}
	}
	if r.unfinished {
		return
	}
	if !seg.head {
		r.progress.Owed = slices.Clone(r.owed)
		r.saveProgress()
		return
	}
	r.progress.At = r.now
	if r.judged != nil {
		r.progress.Judged = r.judged.ID
	}
	var rest []stretch
	if !ended {
		rest = []stretch{seg.owedFrom(next)}
	}
	r.progress.Owed = keepOwed(append(rest, r.owed...))
	if ended && len(r.owed) == 0 {
		return
	}
	r.saveProgress()
}

func (r *sweepRun) giveUp() {
	merged := mergeAll(r.owed)
	merged.Next = r.headLast
	r.owed = []stretch{merged}
	if r.unfinished {
		return
	}
	r.progress.Owed = []stretch{merged}
	r.saveProgress()
}

func (r *sweepRun) readOwed() (limited bool, err error) {
	for len(r.owed) > 0 {
		n := len(r.owed)
		limited, err := r.readOldest()
		if limited || err != nil || len(r.owed) == n {
			return limited, err
		}
	}
	return false, nil
}

func (r *sweepRun) readOldest() (bool, error) {
	owed := r.owed[r.reading()]
	return r.read(segment{from: owed.Next, bound: later(owed.Bound, r.now.Add(-retention)), stored: true, judged: owed.Judged})
}

func (r *sweepRun) reading() int { return len(r.owed) - 1 }

func (r *sweepRun) keepProgress() {
	if !r.progress.same(r.saved) {
		r.saveProgress()
	}
}

// dropProgress ends the listing progress of a sweep that listed all it owed: it deletes the progress
// the bucket holds, and drops any this Sweeper kept, which no later sweep lists from.
func (r *sweepRun) dropProgress() {
	if !r.saved.held() {
		r.s.kept.setProgress(nil)
		return
	}
	r.progress = listingProgress{}
	r.saveProgress()
}

// saveProgress writes the run's listing progress. A write the bucket refuses is kept, and the next
// sweep of this Sweeper lists from it (Sweeper.progress), so it does not list again what this one
// listed.
func (r *sweepRun) saveProgress() {
	key := r.s.key(progressKey)
	var err error
	if r.progress.held() {
		var value []byte
		if value, err = json.Marshal(r.progress); err == nil {
			_, err = r.s.state.Put(key, value)
		}
	} else {
		err = r.s.state.Delete(key)
	}
	if err != nil {
		r.s.Logger.Warn("webhook redelivery listing progress not written; this process lists on from it at its next sweep", "error", bucketErr(err))
		kept := r.progress
		kept.Owed = slices.Clone(kept.Owed)
		r.s.kept.setProgress(&keptProgress{progress: kept, at: r.now})
		return
	}
	r.s.kept.setProgress(nil)
	r.saved = r.progress
}

func (s *Sweeper) readProgress(key string) (listingProgress, error) {
	progress, _, err := readState[listingProgress](s.state, s.key(key), "listing progress")
	return progress, err
}

// progress reads the listing progress, as readProgress does, and answers the progress to list from
// and the progress the bucket holds. Progress this Sweeper kept after the bucket refused it
// (keptState) is the progress to list from unless a later sweep, of this process or another, has
// listed past it: the bucket holds progress from a later sweep, or durable, the cursor the bucket
// holds, is later than it.
func (s *Sweeper) progress(durable time.Time) (use, stored listingProgress, err error) {
	stored, err = s.readProgress(progressKey)
	if err != nil {
		return stored, stored, err
	}
	_, kept := s.kept.held()
	switch {
	case kept == nil:
		return stored, stored, nil
	case stored.At.After(kept.at) || durable.After(kept.at):
		s.kept.setProgress(nil)
		return stored, stored, nil
	}
	return kept.progress, stored, nil
}
