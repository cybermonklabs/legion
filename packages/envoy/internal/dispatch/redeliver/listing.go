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

const progressKey = "listing"

const sinceProgressKey = "since"

type listingProgress struct {
	At   time.Time `json:"at"`
	Owed []stretch `json:"owed,omitempty"`
}

type stretch struct {
	Next  string    `json:"next"`
	Bound time.Time `json:"bound"`
}

func (p listingProgress) held() bool { return !p.At.IsZero() }

func (p listingProgress) same(q listingProgress) bool {
	return p.At.Equal(q.At) && slices.EqualFunc(p.Owed, q.Owed, func(a, b stretch) bool {
		return a.Next == b.Next && a.Bound.Equal(b.Bound)
	})
}

type segment struct {
	from   string
	bound  time.Time
	head   bool
	stored bool
}

const defaultDecisions = 10_000

const appBudgetReserve = 5

type sweepRun struct {
	s               *Sweeper
	ctx             context.Context
	now             time.Time
	dryRun          bool
	continuous      bool
	report          Report
	requests        int
	decided         map[string]bool
	delivered       map[string]bool
	progress, saved listingProgress
	unfinished      bool
	backlog         *segment
	headLast        string
	budgetUnknown   bool
	progressKey     string
	headBound       time.Time
	headAdvanced    bool
}

func (s *Sweeper) newRun(ctx context.Context, opts Options) *sweepRun {
	run := &sweepRun{
		s: s, now: s.now(), dryRun: opts.DryRun, continuous: opts.Since.IsZero(),
		report:  Report{Complete: true},
		decided: map[string]bool{}, delivered: map[string]bool{},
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

func (r *sweepRun) atDecisionCap() bool {
	return r.continuous && len(r.decided) >= r.maxDecisions()
}

func (r *sweepRun) resume(held listingProgress, headBound time.Time) segment {
	r.progress, r.saved, r.headBound = held, held, headBound
	head := segment{bound: headBound, head: true}
	if len(held.Owed) == 0 {
		return head
	}
	r.report.Resumed = true
	bound := held.Owed[0].Bound
	for _, owed := range held.Owed[1:] {
		if owed.Bound.Before(bound) {
			bound = owed.Bound
		}
	}
	r.backlog = &segment{from: held.Owed[0].Next, bound: later(bound, r.now.Add(-retention)), stored: true}
	return head
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (r *sweepRun) read(seg segment) (limited bool, err error) {
	link := seg.from
	for {
		if r.halted() || r.atDecisionCap() {
			r.report.Complete = false
			return false, nil
		}
		if err := r.s.limitHeld(r.ctx); err != nil {
			if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
				return true, nil
			}
			return false, r.listingFailed(seg, err)
		}
		r.report.ListingRequests++
		page, err := r.s.GitHub.DeliveryPage(r.ctx, link)
		if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
			return true, nil
		}
		if err != nil && seg.stored && link == seg.from && r.ctx.Err() == nil {
			r.s.Logger.Warn("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead",
				append(r.s.hookAttrs(), "bound", seg.bound.Format(time.RFC3339), "error", err)...)
			seg = segment{from: r.headLast, bound: seg.bound}
			r.backlog = &seg
			r.keepBacklog()
			link = seg.from
			continue
		}
		if err != nil {
			return false, r.listingFailed(seg, err)
		}
		reached, finished, limited, err := r.decidePage(page.Attempts, seg.bound)
		if limited || err != nil {
			return limited, err
		}
		if !finished && r.halted() {
			r.report.Complete = false
			return false, nil
		}
		ended := reached || page.Next == ""
		r.advance(seg, finished, page.Next, ended)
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
	err = fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
	githubreads.NoteFailure(r.ctx, err)
	return err
}

func (r *sweepRun) decidePage(attempts []githubapp.Delivery, bound time.Time) (reached, finished, limited bool, err error) {
	failed := map[string][]githubapp.Delivery{}
	var order []string
	okHere := map[string]bool{}
	var redelivered []string
	for _, attempt := range attempts {
		if attempt.DeliveredAt.Before(bound) {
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
		if _, seen := failed[guid]; !seen {
			order = append(order, guid)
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
		left, limited, err := r.act(guid, failed[guid], okHere[guid] || r.delivered[guid])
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
		left, limited, err := r.act(guid, []githubapp.Delivery{delivery}, true)
		if limited || err != nil {
			return reached, false, limited, err
		}
		finished = finished && !left
	}
	return reached, finished, false, nil
}

func (r *sweepRun) act(guid string, attempts []githubapp.Delivery, delivered bool) (left, limited bool, err error) {
	if refused := r.s.keyRefusal(guid, r.now); refused != nil {
		r.s.Logger.Warn("webhook redelivery left out a delivery whose GUID the bucket cannot key",
			"guid", githubapp.ShownBody(guid), "error", refused)
		return false, false, nil
	}
	r.decided[guid] = true
	decision, requested, err := r.s.decide(r.ctx, guid, attempts, delivered, r.now, r.dryRun)
	if r.s.stoppedAtLimit(r.ctx, &r.report, err, r.dryRun) {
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
	if r.unfinished || r.progressKey == "" {
		return
	}
	var owed []stretch
	if !ended {
		owed = []stretch{{Next: next, Bound: seg.bound}}
	}
	if seg.head {
		r.headAdvanced = true
		r.progress.At = r.now
		if r.backlog != nil {
			owed = append(owed, stretch{Next: r.backlog.from, Bound: r.backlog.bound})
		}
		r.progress.Owed = owed
		if ended && r.backlog == nil {
			return
		}
	} else {
		r.progress.Owed = owed
	}
	r.saveProgress()
}

func (r *sweepRun) keepBacklog() {
	if r.unfinished || r.progressKey == "" {
		return
	}
	r.progress.Owed = []stretch{{Next: r.backlog.from, Bound: r.backlog.bound}}
	r.saveProgress()
}

func (r *sweepRun) keepProgress() {
	if r.progressKey == "" {
		return
	}
	if r.progressKey == sinceProgressKey && !r.headAdvanced {
		owed := []stretch{{Bound: r.headBound}}
		if r.backlog != nil {
			owed = append(owed, stretch{Next: r.backlog.from, Bound: r.backlog.bound})
		}
		r.progress = listingProgress{At: r.now, Owed: owed}
	}
	if !r.progress.same(r.saved) {
		r.saveProgress()
	}
}

func (r *sweepRun) dropProgress() {
	if r.progressKey != "" && r.saved.held() {
		r.progress = listingProgress{}
		r.saveProgress()
	}
}

func (r *sweepRun) saveProgress() {
	key := r.s.key(r.progressKey)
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
