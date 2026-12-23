package redeliver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

// The listing is how a sweep reads GitHub's attempts: one page of up to 100 at a time, newest
// first, deciding the deliveries of each page before it asks for the next, so what a sweep holds
// is one page, the deliveries it decided, and the deliveries whose OK redelivery it listed
// (sweepRun.delivered), never the attempts it listed. A running sweep reads the newest attempts
// first, back to the newest one the last complete sweep judged less listingLookback, then acts on
// the deliveries its index says are due, and only then reads on into the stretches earlier sweeps
// left unfinished, the oldest first: a backlog larger than one sweep's requests holds back no newer
// failure and no due retry. It keeps how far its listing got (listingProgress), so a listing a
// failure, a rate limit or a cap cut short is taken up by the next sweep at the first page this one
// did not finish.

// progressKey holds a running sweep's listing progress (listingProgress), under the hook's own
// key (Sweeper.key). The bucket holds it only while a listing is unfinished: the sweep that ends one
// writes its cursor and deletes it.
const progressKey = "listing"

// listingProgress is how far the running sweeps' listing has got. At is the start of the sweep
// whose listing last read the newest attempts, and Judged GitHub's id of the newest attempt that
// sweep had judged (sweepRun.judged), zero when it had none: the next sweep lists the newest
// attempts back to At less cursorOverlap and at no attempt GitHub lists above Judged, as it lists
// back to a cursor. Owed are the stretches sweeps left unfinished, newest first, at most maxOwed:
// the pages of a head that a cap or the backlog's share cut short, and what is left of the
// stretches before. Every attempt from At back to the oldest bound but those in Owed was decided by
// a sweep that finished its page. Each stretch is read from its own page down to its own end, so a
// sweep reads nothing again that lies between two of them; an older build reads them as one, from
// the newest one's page down past the end of each, which holds them all.
type listingProgress struct {
	At     time.Time `json:"at"`
	Judged int64     `json:"judged,omitempty"`
	Owed   []stretch `json:"owed,omitempty"`
}

// stretch is a part of GitHub's listing still owed: from the page link Next down to the first
// attempt older than Bound and, when Judged is not zero, no newer by GitHub's id than the attempt
// it names (segment.ends). Judged is the one the head a sweep left unfinished named, so the sweep
// that takes up the rest of that head still reads an attempt GitHub lists above it, whatever its
// time, as the head would have.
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

// maxOwed is the most stretches the listing's progress keeps (keepOwed). A sweep whose head is cut
// short adds one, the head's unread pages, and the sweeps read the oldest first, so the stretches
// grow past a few only while the failures outrun the cap sweep after sweep. Past maxOwed the two
// oldest are kept as one (merge), whose sweep reads again what lies between them.
const maxOwed = 4

// keepOwed is owed, newest first, as the progress keeps it: two stretches that start at the same
// page kept as one, as a head cut short again at the page an earlier one was leaves them, and past
// maxOwed the two oldest kept as one. Neither leaves an attempt unread that either stretch owed
// (merge).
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

// merge is the stretches a, the newer, and b read as one: from a's page down past the end of each
// (segment.ends), below the older bound and, where either names a judged attempt, no newer by id
// than the older one named. It reads again what lies between them, which sweeps decided.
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

// mergeAll is every stretch of owed, newest first, read as one, from the first one's page (merge).
func mergeAll(owed []stretch) stretch {
	merged := owed[0]
	for _, next := range owed[1:] {
		merged = merge(merged, next)
	}
	return merged
}

// segment is one stretch of GitHub's listing a sweep reads: from the page link from, or from the
// newest page when from is empty, down to the first attempt older than bound (ends). head is the
// stretch of the newest attempts the sweep reads first; stored is a stretch owed (readOwed), whose
// link a sweep kept: one the bucket's progress named, or a cut head's unread pages. judged is
// GitHub's id of the newest attempt the sweep before judged (cursorRecord.Judged), on a head whose
// cursor names one and on the rest of such a head that a later sweep takes up (stretch.Judged), and
// zero when there is none. late, on a head alone, measures how late GitHub logged the failed
// attempts it lists (lateness), nil when it measures nothing. answers is the stretch of GitHub's OK
// attempts the sweep reads for the answers to its requests (answerWindow); every other stretch
// lists the failed attempts alone.
type segment struct {
	from    string
	bound   time.Time
	head    bool
	stored  bool
	answers bool
	judged  int64
	late    *lateness
}

// status is the listing the segment reads: GitHub's OK attempts for an answers segment, and its
// failed ones for every other. A stored segment's link names its own (githubapp.Client.DeliveryPage).
func (s segment) status() githubapp.DeliveryStatus {
	if s.answers {
		return githubapp.Successes
	}
	return githubapp.Failures
}

// ends reports whether attempt lies past the end of the segment: older than its bound and, on a
// segment that names a judged attempt, no newer than that attempt by GitHub's id. An attempt GitHub
// lists above the judged one is one no sweep has judged, whatever its time.
func (s segment) ends(attempt githubapp.Delivery) bool {
	return attempt.DeliveredAt.Before(s.bound) && (s.judged == 0 || attempt.ID <= s.judged)
}

// owedFrom is the rest of the segment from the page link next, kept as progress: it ends where the
// segment ends, judged attempt included, so no sweep that takes it up ends it sooner.
func (s segment) owedFrom(next string) stretch {
	return stretch{Next: next, Bound: s.bound, Judged: s.judged}
}

// defaultDecisions is how many deliveries a sweep decides, at most, before it stops at the end of a
// page and leaves the rest of its listing to the next sweep (Sweeper.MaxDecisions). The sweep keeps
// every delivery it decided, so that one listed on two pages is decided once, and this is what
// bounds that set however many deliveries fail.
const defaultDecisions = 10_000

// defaultListingPages is how many pages of GitHub's listing one sweep reads, at most, before it
// leaves the rest to the next sweep (Sweeper.MaxListingPages). A sweep lists the failed attempts
// since the sweep before, nearly always one page, and the OK attempts since the last read for an
// answer, nearly always one sweep's worth, or back to a request whose next one is due, up to 54
// minutes of them; what the cap bounds is the first listing after a gap in which every delivery
// failed -- the listener down for hours -- which is as long as the gap, and at 100 attempts a page
// and 4,500 deliveries a minute six hours of it is 16,200 requests in one sweep, sent under the
// App's own key beside its token mints. 600 pages is about 13 minutes of attempts at that rate, and
// a sweep that stops here keeps its progress, so the next sweep takes up where it stopped and the
// head's newest attempts are still read first.
const defaultListingPages = 600

// appBudgetReserve sets the part of the App's budget a sweep leaves to the App's other calls
// signed with its JWT, the token mints and installation lookups every installation token needs:
// one appBudgetReserve-th of the X-RateLimit-Limit GitHub answers the sweep's own calls with. A
// sweep whose last answer leaves less than that sends GitHub nothing more and leaves the rest of
// its listing to the next sweep.
const appBudgetReserve = 5

// sweepRun is one sweep: what it read, what it decided and how far its listing got.
type sweepRun struct {
	s        *Sweeper
	ctx      context.Context
	now      time.Time
	report   Report
	requests int
	// decided holds each delivery this sweep decided, so a delivery the listing returns on more
	// than one page, or that both the listing and the index name, is decided once.
	decided map[string]bool
	// delivered holds each delivery whose OK redelivery the listing returned, which GitHub lists
	// before the failed attempts it delivered, since it is newer, so a failed attempt of it on a
	// later page closes it rather than asks for it again. No cap bounds it: redeliveries are what
	// grow it, not the webhook's traffic, at most the sweeps' 300 requests each for the 72 hours
	// GitHub keeps, about 260,000, and those a person asks GitHub for.
	delivered map[string]bool
	// progress is how far this sweep's listing got, and saved what the bucket holds.
	progress, saved listingProgress
	// unfinished is a page this sweep could not finish: its listing's progress stays at it.
	unfinished bool
	// owed are the stretches of the listing the sweep reads after its head and its due deliveries,
	// the oldest first (readOwed), kept newest first as the progress keeps them (keepOwed): those
	// the bucket's progress named, and the head's unread pages once a cap or the backlog's share
	// cuts it short. headLast is the link of the head's last page, "" for its first.
	owed     []stretch
	headLast string
	// budgetUnknown is an answer this sweep got that named no App budget (observe).
	budgetUnknown bool
	// judged is the newest failed attempt GitHub has listed to a running sweep: the first of the
	// head's first page when the head reads it, else the one the cursor named. A complete sweep
	// writes it with its cursor, and a sweep that moves its progress past a head page with that
	// progress.
	judged *judgedAttempt
	// answers is what this sweep's listing of OK attempts read for the answers to its requests, and
	// awaiting the requests whose answers it read for, by GUID (awaited).
	// answersRead is the last stretch of OK attempts this sweep read ending clear, every page of it
	// finished; answersStop is the link of the first page of it the sweep did not finish when it
	// did not end clear, empty when that is the newest page. answersHeld is the bucket holding
	// a progress of OK attempts (answersProgress).
	answers     answerWindow
	awaiting    map[string]awaitedRequest
	answersRead bool
	answersStop string
	answersHeld bool
}

// newRun starts a sweep. Its context observes every request the sweep's GitHub client sends
// (githubapp.WithRequestObserver), each one signed with the App's JWT, for the App's budget its
// answers name and the requests metric (observe).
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

// observeAs counts one request the sweep sent GitHub, in the report and under caller in the
// requests metric, and keeps the App's budget its answer named. An answer that names none leaves
// the budget unknown, and the floor nothing to judge, which the sweeper says once, at INFO
// (budgetUnknownSaid): GitHub may answer every call of an App's JWT so, a lasting condition and not
// a fault, and a line every sweep would say the same 720 times a day. The client calls it on the
// goroutine that sent the request, the sweep's own.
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

// halted is the sweep at its cap of redelivery requests, or at the floor of the App's budget its
// last answer named (appBudgetReserve): it sends GitHub nothing more. The first time the floor
// halts it, it says so, and holds every sweep of its own until GitHub resets the budget
// (holdForBudget), since each would spend a listing request of the part it leaves.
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

// holdForBudget holds every sweep until GitHub resets the App's budget, GitHub's X-RateLimit-Reset
// or an interval on when the answer named none, so no sweep sends a request while the budget stays
// under the floor. It is the hold any limit sets (limitHeld), with no strike: it is not GitHub's
// refusal. A hold already later stands, whichever sweep wrote it (updateHold).
func (s *Sweeper) holdForBudget(_ context.Context, until time.Time) {
	if _, err := s.updateHold(holdUntil(until)); err != nil {
		s.Logger.Warn("webhook redelivery hold for the App's budget not recorded; the next sweep may spend a request before the budget resets",
			append(s.hookAttrs(), "until", until.UTC().Format(time.RFC3339), "error", bucketErr(err))...)
	}
}

// atDecisionCap is a sweep that has decided as many deliveries as it keeps.
func (r *sweepRun) atDecisionCap() bool {
	return len(r.decided) >= r.maxDecisions()
}

// atPageCap is a sweep that has read as many pages of GitHub's listing as one sweep may
// (defaultListingPages). Every page of the sweep counts, its head, its due deliveries' and its
// backlog's alike, since the cap is on what one sweep asks GitHub for.
func (r *sweepRun) atPageCap() bool {
	return r.report.ListingRequests >= r.maxListingPages()
}

// atBacklogShare is a sweep holding stretches earlier sweeps left unfinished (owed) whose head or
// listing of OK attempts, read before those stretches, has taken its share of the cap: half the
// cap, and at least one page. A head after a cut reads again every failure newer than the cut
// sweep's start less cursorOverlap, and a burst there could otherwise take the whole cap of every
// sweep with failures already decided and leave the stretches unread until the burst left the
// head. A head this share cuts short keeps its unread pages as a stretch of their own, which the
// sweep reads after the older ones (read, advance).
func (r *sweepRun) atBacklogShare(seg segment) bool {
	return len(r.owed) > 0 && (seg.head || seg.answers) && r.report.ListingRequests >= max(1, r.maxListingPages()/2)
}

// resume takes up the progress the bucket holds: the stretches earlier sweeps left unfinished,
// each read from its own page down to its own end (readOwed), as keepOwed keeps them. Nothing
// GitHub no longer keeps is listed.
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

// read reads seg page by page and decides each page's deliveries before it reads the next. It
// answers whether a rate limit stopped the sweep. A cap ends the read early and leaves the sweep
// incomplete: the request cap or the App budget's floor part way through a page, which the next
// sweep reads again, and the decision cap at the end of one. A head a cap or the backlog's share
// ends early keeps the pages it did not reach as a stretch of their own (owed), which the sweep
// reads after the older ones. A stored stretch whose first page fails for anything but a rate
// limit or the sweep's own end -- GitHub refuses or fails it, or this client no longer follows its
// link (another API base since) -- is given up, with every stretch still owed, for one stretch
// from the head's last page down past the end of each (merge): the head read everything newer than
// that page this sweep, so the stretch holds all they still owed. A link kept failing would
// otherwise stop every sweep there, before its due deliveries, until the progress aged out of the
// bucket. A stretch of OK attempts keeps its own progress (readAnswers): read reports it ending
// clear, every page finished (sweepRun.answersRead), and otherwise the link of its first page not
// finished (sweepRun.answersStop), which the next sweep reads again; reading a page of them again
// closes nothing twice.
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
		// Every listing request but the sweep's first waits ListingPace, so one sweeper sends at most
		// a minute's worth of them under GitHub's 900 points a minute for the endpoint, and two that
		// overlap during a rollout do too.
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

// listingFailed is the error of a listing request that failed with err.
func (r *sweepRun) listingFailed(seg segment, err error) error {
	return fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
}

// decidePage decides the deliveries of one page from its attempts above seg's end (segment.ends),
// and answers whether the page reached that end, whether every delivery on it was decided and its
// outcome recorded (finished), and whether a rate limit stopped the sweep. A delivery is decided
// once per sweep, from the page that holds its newest failed attempt. One whose OK redelivery alone
// the page holds, or whose OK attempt of any kind when the sweep read for its answer
// (sweepRun.awaiting), is decided too when its record is open, which closes it (openRedelivered).
// A head that measures lateness takes every attempt it lists into its measure (lateness.listed),
// and decides a delivery whose newest failed attempt lies at or below the judged attempt with what
// the measure says of it (lateness.below), so act counts it late when no sweep had decided the
// delivery from it.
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

// act decides one delivery and adds the decision to the report. It answers whether the delivery
// is left to a later sweep -- a write of its state the bucket refused, or GitHub's OK attempt a live
// claim kept this sweep from recording, which a later listing may no longer return -- and whether
// a rate limit stopped the sweep. Either leaves the sweep incomplete. below, when the delivery's
// newest failed attempt lies at or below the judged attempt (lateness.below), is counted late when
// no sweep had decided the delivery from that attempt (countLate), and a request for one the
// look-back missed is counted under LateCaller. A delivery held for the answer to its last request
// (Decision.held) is not reported and not marked decided, so the sweep decides it again once it has
// read for that answer; one the index loop still holds with its entry below the floor the sweep's
// cursor would set leaves the sweep incomplete (Sweep).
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
// sweep closes it then (decide): its index entry may not be due for most of an hour, by when no
// sweep's listing returns that attempt, and a record left to its entry would be asked for again and
// again until it expired. A delivery has a record only because an attempt of it failed, so the only
// OK attempt it can have after that is a redelivery, the sweep's own or one a person asked GitHub
// for; a read for every OK attempt would cost the bucket a read for nearly every delivery the hook
// receives. A GUID the bucket cannot key holds no record, since no write of one can land, and is
// passed over unread (keyRefusal).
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

// advance moves the listing's progress past a page the sweep read: next is the page after it, and
// ended says the page closed its segment. Once a page is unfinished the progress stays at it,
// whatever later pages this sweep finishes, so the next sweep reads that page again; the sweep
// reads on all the same. The progress is written at each page it passes, so a sweep that dies part
// way leaves the pages it finished behind it, except the end of a head no stretch follows, which
// the sweep writes as its cursor, or as progress when it ends incomplete (keepProgress). A head
// page sets the progress's start and its judged attempt, so the next sweep's head reads every
// attempt GitHub lists above the newest one this sweep judged, whatever its time, and keeps the
// head's pages after it as a stretch ahead of those owed before (keepOwed). A page of a stretch
// owed, the oldest (readOwed), moves that stretch on, or ends it, and leaves every other as it is.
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

// giveUp gives every stretch owed up for one from the head's last page down past the end of each
// (merge), when a stored stretch's first page fails (read), and writes it, unless a page this
// sweep could not finish holds the progress where it was.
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

// readOwed reads the stretches owed, the oldest first, each from its own page down to its own end
// (segment.ends), until a cap stops it: a stretch read to its end leaves owed (advance), and the
// next oldest is read. The oldest are the nearest to the 72 hours GitHub keeps, and the newest
// stretch, a head's unread pages, is read once those end. It answers whether a rate limit stopped
// the sweep.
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

// reading is the place in owed of the stretch the sweep reads: the oldest, the last.
func (r *sweepRun) reading() int { return len(r.owed) - 1 }

// keepProgress writes the progress of a sweep that ends incomplete, when it got further than the
// bucket says.
func (r *sweepRun) keepProgress() {
	if !r.progress.same(r.saved) {
		r.saveProgress()
	}
}

// dropProgress deletes the progress the bucket holds once a sweep ends its listing whole, as it
// writes its cursor.
func (r *sweepRun) dropProgress() {
	if r.saved.held() {
		r.progress = listingProgress{}
		r.saveProgress()
	}
}

// saveProgress writes the progress, or deletes it when none is owed. It is written over whatever
// the bucket holds: two sweepers that overlap each write only pages they finished, so the worst a
// lost or overwritten write does is make a later sweep read again what one of them read. A write
// that fails is logged and no more, for the same reason.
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

// readProgress reads the listing progress held under key, the zero value when none is held.
func (s *Sweeper) readProgress(key string) (listingProgress, error) {
	progress, _, err := readState[listingProgress](s.state, s.key(key), "listing progress")
	return progress, err
}
