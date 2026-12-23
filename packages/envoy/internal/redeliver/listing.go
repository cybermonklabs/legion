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
	At     time.Time `json:"at"`
	Judged int64     `json:"judged,omitempty"`
	Owed   []stretch `json:"owed,omitempty"`
}

type stretch struct {
	Next   string    `json:"next"`
	Bound  time.Time `json:"bound"`
	Judged int64     `json:"judged,omitempty"`
}

func (p listingProgress) held() bool { return !p.At.IsZero() }

func (p listingProgress) same(q listingProgress) bool {
	return p.At.Equal(q.At) && p.Judged == q.Judged && slices.EqualFunc(p.Owed, q.Owed, func(a, b stretch) bool {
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
		n := len(kept)
		kept = append(kept[:n-2], merge(kept[n-2], kept[n-1]))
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
	judged  int64
	late    *lateness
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

const appBudgetReserve = 5

type sweepRun struct {
	s               *Sweeper
	ctx             context.Context
	now             time.Time
	report          Report
	requests        int
	decided         map[string]bool
	delivered       map[string]bool
	progress, saved listingProgress
	unfinished      bool
	owed            []stretch
	headLast        string
	budgetUnknown   bool
	judged          *judgedAttempt
	answers         answerWindow
	awaiting        map[string]awaitedRequest
	answersRead     bool
	answersStop     string
	answersHeld     bool
}

func (s *Sweeper) newRun(ctx context.Context) *sweepRun {
	run := &sweepRun{
		s: s, now: s.now(),
		report:  Report{Complete: true},
		decided: map[string]bool{}, delivered: map[string]bool{},
	}
	run.ctx = githubapp.WithRequestObserver(ctx, run.observe)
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

func (r *sweepRun) halted() bool {
	if r.requests >= r.maxRequests() {
		return true
	}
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

func (r *sweepRun) atDecisionCap() bool {
	return len(r.decided) >= r.maxDecisions()
}

func (r *sweepRun) atPageCap() bool {
	return r.report.ListingRequests >= r.maxListingPages()
}

func (r *sweepRun) atBacklogShare(seg segment) bool {
	return len(r.owed) > 0 && (seg.head || seg.answers) && r.report.ListingRequests >= max(1, r.maxListingPages()/2)
}

func (r *sweepRun) resume(held listingProgress) {
	r.progress, r.saved = held, held
	if len(held.Owed) == 0 {
		return
	}
	r.report.Resumed = true
	r.owed = keepOwed(held.Owed)
	for i := range r.owed {
		r.owed[i].Bound = later(r.owed[i].Bound, r.now.Add(-retention))
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (r *sweepRun) read(seg segment) (limited bool, err error) {
	link := seg.from
	if seg.answers {
		r.answersRead, r.answersStop = false, link
	}
	unfinished := false
	for {
		if r.halted() || r.atDecisionCap() || r.atPageCap() || r.atBacklogShare(seg) {
			r.report.Complete = false
			if seg.head && link != "" {
				r.owed = keepOwed(append([]stretch{seg.owedFrom(link)}, r.owed...))
			}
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
		r.report.ListingRequests++
		if seg.answers {
			r.report.AnswerRequests++
		}
		page, err := r.s.GitHub.DeliveryPage(r.ctx, seg.status(), link)
		if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
			return true, nil
		}
		if err != nil && seg.stored && link == seg.from && r.ctx.Err() == nil {
			r.s.Logger.Warn("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead",
				append(r.s.hookAttrs(), "bound", seg.bound.Format(time.RFC3339), "error", err)...)
			r.giveUp()
			seg = segment{from: r.headLast, bound: r.owed[0].Bound, judged: r.owed[0].Judged}
			link = seg.from
			continue
		}
		if err != nil {
			return false, r.listingFailed(seg, err)
		}
		if seg.head && link == "" && len(page.Attempts) > 0 && !seg.ends(page.Attempts[0]) {
			newest := page.Attempts[0]
			r.judged = &judgedAttempt{ID: newest.ID, DeliveredAt: newest.DeliveredAt}
		}
		reached, finished, limited, err := r.decidePage(page.Attempts, seg)
		if limited || err != nil {
			return limited, err
		}
		if !finished && r.halted() {
			r.report.Complete = false
			return false, nil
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

func (r *sweepRun) listingFailed(seg segment, err error) error {
	return fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
}

func (r *sweepRun) decidePage(attempts []githubapp.Delivery, seg segment) (reached, finished, limited bool, err error) {
	failed := map[string][]githubapp.Delivery{}
	var order []string
	okHere := map[string]bool{}
	below := map[string]*lateAttempt{}
	var redelivered []string
	for _, attempt := range attempts {
		if seg.ends(attempt) {
			reached = true
			break
		}
		seg.late.listed(attempt)
		r.report.DeliveriesInWindow++
		guid := attempt.GUID
		if attempt.Status == "OK" {
			okHere[guid] = true
			_, awaited := r.awaiting[guid]
			if (attempt.Redelivery || awaited) && !r.delivered[guid] {
				r.delivered[guid] = true
				redelivered = append(redelivered, guid)
			}
			continue
		}
		r.report.Listed++
		if _, seen := failed[guid]; !seen {
			order = append(order, guid)
			below[guid] = seg.late.below(attempt)
		}
		failed[guid] = append(failed[guid], attempt)
	}
	finished = true
	for _, guid := range order {
		if r.decided[guid] {
			continue
		}
		if r.halted() {
			return reached, false, false, nil
		}
		left, limited, err := r.act(guid, failed[guid], okHere[guid] || r.delivered[guid], below[guid])
		if limited || err != nil {
			return reached, false, limited, err
		}
		finished = finished && !left
	}
	for _, guid := range redelivered {
		if _, listedFailed := failed[guid]; listedFailed || r.decided[guid] {
			continue
		}
		if r.halted() {
			return reached, false, false, nil
		}
		delivery, found, err := r.s.openRedelivered(guid, r.now)
		if err != nil {
			return reached, false, false, err
		}
		if !found {
			continue
		}
		left, limited, err := r.act(guid, []githubapp.Delivery{delivery}, true, nil)
		if limited || err != nil {
			return reached, false, limited, err
		}
		finished = finished && !left
	}
	return reached, finished, false, nil
}

func (r *sweepRun) act(guid string, attempts []githubapp.Delivery, delivered bool, below *lateAttempt) (left, limited bool, err error) {
	if refused := r.s.keyRefusal(guid, r.now); refused != nil {
		r.s.Logger.Warn("webhook redelivery left out a delivery whose GUID the bucket cannot key",
			"guid", githubapp.ShownBody(guid), "error", refused)
		return false, false, nil
	}
	r.decided[guid] = true
	var late func(context.Context) context.Context
	if below != nil && below.past {
		late = r.lateContext
	}
	decision, requested, err := r.s.decide(r.ctx, guid, attempts, delivered, r.now, late, r.answers)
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
		owed := r.owed[r.reading()]
		limited, err := r.read(segment{from: owed.Next, bound: owed.Bound, stored: true, judged: owed.Judged})
		if limited || err != nil || len(r.owed) == n {
			return limited, err
		}
	}
	return false, nil
}

func (r *sweepRun) reading() int { return len(r.owed) - 1 }

func (r *sweepRun) keepProgress() {
	if !r.progress.same(r.saved) {
		r.saveProgress()
	}
}

func (r *sweepRun) dropProgress() {
	if r.saved.held() {
		r.progress = listingProgress{}
		r.saveProgress()
	}
}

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
		r.s.Logger.Warn("webhook redelivery listing progress not written; the next sweep reads again what this one read", "error", bucketErr(err))
		return
	}
	r.saved = r.progress
}

func (s *Sweeper) readProgress(key string) (listingProgress, error) {
	progress, _, err := readState[listingProgress](s.state, s.key(key), "listing progress")
	return progress, err
}
