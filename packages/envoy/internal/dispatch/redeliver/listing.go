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

// The listing is how a sweep reads GitHub's attempts: one page of up to 100 at a time, newest
// first, deciding the deliveries of each page before it asks for the next, so what a sweep holds
// is one page, the deliveries it decided, and the deliveries whose OK redelivery it listed
// (sweepRun.delivered), never the attempts it listed. A running sweep reads the newest attempts
// first, back to the newest one the last complete sweep judged less listingLookback, then acts on
// the deliveries its index says are due, and only then reads on into any older stretch an earlier
// sweep left unfinished: a backlog larger than one sweep's requests holds back no newer failure and
// no due retry. It keeps how far its listing got (listingProgress), so a listing a failure, a rate
// limit or a cap cut short is taken up by the next sweep at the first page this one did not finish.

// progressKey holds a running sweep's listing progress (listingProgress), under the hook's own
// key (Sweeper.key). The bucket holds it only while a listing is unfinished: the sweep that ends one
// writes its cursor and deletes it.
const progressKey = "listing"

// sinceProgressKey holds the progress of the sweeps given a window of their own (Options.Since),
// apart from the running sweep's: where one stopped at its cap, which the next one takes up after
// its own window. A sweep given a window that ends its listing whole deletes it.
const sinceProgressKey = "since"

// listingProgress is how far the running sweeps' listing has got. At is the start of the sweep
// whose listing last read the newest attempts, and Judged GitHub's id of the newest attempt that
// sweep had judged (sweepRun.judged), zero when it had none: the next sweep lists the newest
// attempts back to At less cursorOverlap and at no attempt GitHub lists above Judged, as it lists
// back to a cursor. Owed are the older stretches sweeps left unfinished, newest first, at most two:
// every attempt from At back to the oldest bound but those in Owed was decided by a sweep that
// finished its page.
type listingProgress struct {
	At     time.Time `json:"at"`
	Judged int64     `json:"judged,omitempty"`
	Owed   []stretch `json:"owed,omitempty"`
}

// stretch is a part of GitHub's listing still owed: from the page link Next down to the first
// attempt older than Bound and, when Judged is not zero, no newer by GitHub's id than the attempt
// it names (segment.ends). Judged is the one the head a sweep left unfinished named, so the sweep
// that takes up the rest of that head still reads an attempt GitHub lists above it, whatever its
// time, as the head would have. Check, on the rest of the day's lateness check's head, is what
// that check measures against, so the sweep that takes it up goes on finding what the look-back
// missed.
type stretch struct {
	Next   string      `json:"next"`
	Bound  time.Time   `json:"bound"`
	Judged int64       `json:"judged,omitempty"`
	Check  *checkState `json:"check,omitempty"`
}

// checkState is the day's lateness check as an owed stretch keeps it (lateCheck): where
// listingLookback would have ended the check's head, End and EndJudged, the time GitHub gave the
// attempt the cursor named judged, JudgedAt, and whether the check had read past that end, Past.
type checkState struct {
	End       time.Time `json:"end"`
	EndJudged int64     `json:"end_judged,omitempty"`
	JudgedAt  time.Time `json:"judged_at"`
	Past      bool      `json:"past,omitempty"`
}

func (p listingProgress) held() bool { return !p.At.IsZero() }

func (p listingProgress) same(q listingProgress) bool {
	return p.At.Equal(q.At) && p.Judged == q.Judged && slices.EqualFunc(p.Owed, q.Owed, func(a, b stretch) bool {
		return a.Next == b.Next && a.Bound.Equal(b.Bound) && a.Judged == b.Judged && sameCheck(a.Check, b.Check)
	})
}

func sameCheck(a, b *checkState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.End.Equal(b.End) && a.EndJudged == b.EndJudged && a.JudgedAt.Equal(b.JudgedAt) && a.Past == b.Past
}

// segment is one stretch of GitHub's listing a sweep reads: from the page link from, or from the
// newest page when from is empty, down to the first attempt older than bound (ends). head is the
// stretch of the newest attempts the sweep reads first; stored is one the bucket's progress named,
// whose link an earlier sweep kept. judged is GitHub's id of the newest attempt the sweep before
// judged (cursorRecord.Judged), on a head whose cursor names one and on the rest of such a head
// that a later sweep takes up (stretch.Judged), and zero when there is none. check is the day's
// lateness check, on its head and on the rest of that head a later sweep takes up, and nil on
// every other segment.
type segment struct {
	from   string
	bound  time.Time
	head   bool
	stored bool
	judged int64
	check  *lateCheck
}

// ends reports whether attempt lies past the end of the segment: older than its bound and, on a
// segment that names a judged attempt, no newer than that attempt by GitHub's id. An attempt GitHub
// lists above the judged one is one no sweep has judged, whatever its time.
func (s segment) ends(attempt githubapp.Delivery) bool {
	return attempt.DeliveredAt.Before(s.bound) && (s.judged == 0 || attempt.ID <= s.judged)
}

// owedFrom is the rest of the segment from the page link next, kept as progress: it ends where the
// segment ends, judged attempt included, so no sweep that takes it up ends it sooner, and it keeps
// the day's lateness check the segment carries.
func (s segment) owedFrom(next string) stretch {
	return stretch{Next: next, Bound: s.bound, Judged: s.judged, Check: s.check.state()}
}

// lateCheck is what the day's lateness check measures its listing against (latenessCheckEvery):
// end, where listingLookback would have ended the check's head; judged, the time GitHub gave the
// attempt the cursor named judged, below which it measures how late a missed attempt lies; and
// past, that the listing has read past end, after which a failed attempt no sweep read is one the
// look-back missed (unread).
type lateCheck struct {
	end    segment
	judged time.Time
	past   bool
}

func (c *lateCheck) state() *checkState {
	if c == nil {
		return nil
	}
	return &checkState{End: c.end.bound, EndJudged: c.end.judged, JudgedAt: c.judged, Past: c.past}
}

// lateCheck is the check a stretch keeps, as far past the look-back's end as it had read when
// keepPast, and from before that end otherwise.
func (c *checkState) lateCheck(keepPast bool) *lateCheck {
	if c == nil {
		return nil
	}
	return &lateCheck{end: segment{bound: c.End, judged: c.EndJudged}, judged: c.JudgedAt, past: keepPast && c.Past}
}

// defaultDecisions is how many deliveries a running sweep decides, at most, before it stops at
// the end of a page and leaves the rest of its listing to the next sweep (Sweeper.MaxDecisions).
// The sweep keeps every delivery it decided, so that one listed on two pages is decided once,
// and this is what bounds that set however many deliveries fail. A sweep given a window of its own
// has no such cap: its window bounds what it decides.
const defaultDecisions = 10_000

// appBudgetReserve sets the part of the App's budget a sweep leaves to the App's other calls
// signed with its JWT, the token mints and installation lookups every installation token needs:
// one appBudgetReserve-th of the X-RateLimit-Limit GitHub answers the sweep's own calls with. A
// sweep whose last answer leaves less than that sends GitHub nothing more and leaves the rest of
// its listing to the next sweep.
const appBudgetReserve = 5

// sweepRun is one sweep: what it read, what it decided and how far its listing got.
type sweepRun struct {
	s          *Sweeper
	ctx        context.Context
	now        time.Time
	dryRun     bool
	continuous bool
	report     Report
	requests   int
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
	// backlog is the older stretch the sweep reads after its head and its due deliveries, nil
	// when none is owed; headLast is the link of the head's last page, "" for its first.
	backlog  *segment
	headLast string
	// budgetUnknown is an answer this sweep got that named no App budget (observe).
	budgetUnknown bool
	// progressKey is the key the sweep keeps its listing's progress under (progressKey or
	// sinceProgressKey), empty for a dry run, which writes none.
	progressKey string
	// head is the stretch of the newest attempts this sweep reads first, and headAdvanced a head
	// page the progress moved past.
	head         segment
	headAdvanced bool
	// judged is the newest attempt GitHub has listed to a running sweep: the first of the head's
	// first page when the head reads it, else the one the cursor named. A complete sweep writes it
	// with its cursor, and a sweep that moves its progress past a head page with that progress.
	judged *judgedAttempt
	// checked is the start of the last lateness check, which a complete running sweep writes with
	// its cursor: its own start when it is the day's check, or takes up the rest of one.
	checked time.Time
}

// newRun starts a sweep. Its context observes every request the sweep's GitHub client sends
// (githubapp.WithRequestObserver), each one signed with the App's JWT, for the App's budget its
// answers name (observe).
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
		if !r.dryRun {
			r.s.holdForBudget(r.ctx, until)
		}
	}
	return true
}

// holdForBudget records a hold on the sweep's own backoff until GitHub resets the App's budget,
// GitHub's X-RateLimit-Reset or an interval on when the answer named none, so no sweep sends a
// request while the budget stays under the floor. It is a limit like any other the sweep reads
// (limitHeld): the next sweep sends nothing before it.
func (s *Sweeper) holdForBudget(ctx context.Context, until time.Time) {
	if s.Limits == nil {
		return
	}
	wait := until.Sub(s.now())
	if wait <= 0 {
		return
	}
	if err := s.Limits.Record(ctx, s.backoffScope(), wait); err != nil {
		s.Logger.Warn("webhook redelivery hold for the App's budget not recorded; the next sweep may spend a request before the budget resets",
			append(s.hookAttrs(), "until", until.UTC().Format(time.RFC3339), "error", err)...)
	}
}

// atDecisionCap is a running sweep that has decided as many deliveries as it keeps.
func (r *sweepRun) atDecisionCap() bool {
	return r.continuous && len(r.decided) >= r.maxDecisions()
}

// resume takes up the progress the bucket holds for a sweep whose head is head. It keeps as the
// backlog the stretches an earlier sweep left unfinished, read as one from the newest one's page
// down past the end of each (segment.ends): below the oldest bound and, where a stretch names a
// judged attempt, no newer by id than the oldest one named. That rereads what lies between them,
// already decided, and keeps the progress to two stretches however many sweeps are cut short.
// Nothing GitHub no longer keeps is listed. A stretch that is the rest of the day's lateness
// check's head makes the backlog that check's (lateCheck): taken up alone, as far past the
// look-back's end as the check had read; read on from a newer stretch, from before that end, which
// the backlog then reads past again.
func (r *sweepRun) resume(held listingProgress, head segment) {
	r.progress, r.saved, r.head = held, held, head
	if len(held.Owed) == 0 {
		return
	}
	r.report.Resumed = true
	bound, judged := held.Owed[0].Bound, held.Owed[0].Judged
	check := held.Owed[0].Check.lateCheck(true)
	for _, owed := range held.Owed[1:] {
		if owed.Bound.Before(bound) {
			bound = owed.Bound
		}
		if owed.Judged != 0 && (judged == 0 || owed.Judged < judged) {
			judged = owed.Judged
		}
		if check == nil {
			check = owed.Check.lateCheck(false)
		}
	}
	r.backlog = &segment{from: held.Owed[0].Next, bound: later(bound, r.now.Add(-retention)), stored: true, judged: judged, check: check}
	if check != nil && r.continuous {
		r.report.LatenessCheck = true
		r.checked = r.now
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
// sweep reads again, and the decision cap at the end of one. A stored stretch whose first page
// fails for anything but a rate limit or the sweep's own end -- GitHub refuses or fails it, or this
// client no longer follows its link (another API base since) -- is given up for the stretch from
// the head's last page down to the same bound: the head read everything newer than that page this
// sweep, so the stretch holds all the stored one still owed. A link kept failing would otherwise
// stop every sweep there, before its due deliveries, until the progress aged out of the bucket.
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
			seg.from, seg.stored = r.headLast, false
			r.backlog = &seg
			r.keepBacklog()
			link = seg.from
			continue
		}
		if err != nil {
			return false, r.listingFailed(seg, err)
		}
		if r.continuous && seg.head && link == "" && len(page.Attempts) > 0 && !seg.ends(page.Attempts[0]) {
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

// listingFailed is the error of a listing request that failed with err, which the running
// sweep's attempt at reading GitHub records (githubreads).
func (r *sweepRun) listingFailed(seg segment, err error) error {
	err = fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
	githubreads.NoteFailure(r.ctx, err)
	return err
}

// decidePage decides the deliveries of one page from its attempts above seg's end (segment.ends),
// and answers whether the page reached that end, whether every delivery on it was decided and its
// outcome recorded (finished), and whether a rate limit stopped the sweep. A delivery is decided
// once per sweep, from the page that holds its newest failed attempt. One whose OK redelivery alone
// the page holds is decided too when its record is open, which closes it (openRedelivered). On the
// day's lateness check (seg.check), a delivery whose newest failed attempt lies past where
// listingLookback would have ended the check's head, and that no sweep has decided from that
// attempt or a newer one (unread), is one the look-back missed: it is decided as any other, and
// reported late (act).
func (r *sweepRun) decidePage(attempts []githubapp.Delivery, seg segment) (reached, finished, limited bool, err error) {
	failed := map[string][]githubapp.Delivery{}
	var order []string
	okHere := map[string]bool{}
	pastLookback := map[string]bool{}
	var redelivered []string
	for _, attempt := range attempts {
		if seg.ends(attempt) {
			reached = true
			break
		}
		if seg.check != nil && !seg.check.past && seg.check.end.ends(attempt) {
			seg.check.past = true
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
			pastLookback[guid] = seg.check != nil && seg.check.past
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
		var late *lateCheck
		if pastLookback[guid] {
			unread, err := r.unread(guid, failed[guid][0].ID)
			if err != nil {
				return reached, false, false, err
			}
			if unread {
				late = seg.check
			}
		}
		left, limited, err := r.act(guid, failed[guid], okHere[guid] || r.delivered[guid], late)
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
// a rate limit stopped the sweep. Either leaves the sweep incomplete. A late delivery, one the
// look-back missed (decidePage), is asked for under LateCaller and reported against late, the
// check that found it (reportLate).
func (r *sweepRun) act(guid string, attempts []githubapp.Delivery, delivered bool, late *lateCheck) (left, limited bool, err error) {
	if refused := r.s.keyRefusal(guid, r.now); refused != nil {
		r.s.Logger.Warn("webhook redelivery left out a delivery whose GUID the bucket cannot key",
			"guid", githubapp.ShownBody(guid), "error", refused)
		return false, false, nil
	}
	r.decided[guid] = true
	ctx := r.ctx
	if late != nil {
		ctx = githubrate.WithCaller(ctx, LateCaller)
	}
	decision, requested, err := r.s.decide(ctx, guid, attempts, delivered, r.now, r.dryRun)
	if late != nil && decision.Outcome != "" {
		r.reportLate(decision, late)
	}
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

// unread reports whether no sweep has decided guid's delivery from its failed attempt attempt or a
// newer one: the bucket holds no record of the delivery, or an open record whose newest decided
// attempt (record.Seen) is older. A sweep that decides a delivery from a failed attempt writes that
// attempt to its record (decide), and GitHub keeps no attempt longer than the bucket keeps a
// record. A closed record is settled, whatever attempt it missed. A GUID the bucket cannot key
// has no record either, and act leaves it out.
func (r *sweepRun) unread(guid string, attempt int64) (bool, error) {
	if r.s.keyRefusal(guid, r.now) != nil {
		return false, nil
	}
	current, revision, err := r.s.readRecord(guid)
	if err != nil {
		return false, err
	}
	return revision == 0 || (!current.closed() && attempt > current.Seen), nil
}

// reportLate counts a delivery the look-back missed and logs it with its lateness: how far its
// newest failed attempt lies below the attempt the cursor named judged, by GitHub's times, which
// listingLookback would have to reach for the running sweep to read it.
func (r *sweepRun) reportLate(decision Decision, check *lateCheck) {
	r.report.Late++
	r.s.Logger.Warn("webhook redelivery found a failed attempt the look-back missed",
		append(r.s.attrs(decision), "lateness", check.judged.Sub(decision.DeliveredAt),
			"judged_at", check.judged.Format(time.RFC3339), "lookback", listingLookback, "outcome", string(decision.Outcome))...)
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

// advance moves the listing's progress past a page the running sweep read: next is the page after
// it, and ended says the page closed its segment. Once a page is unfinished the progress stays at
// it, whatever later pages this sweep finishes, so the next sweep reads that page again. The
// progress is written at each page it passes, so a sweep that dies part way leaves the pages it
// finished behind it, except the end of a head no backlog follows, which the sweep writes as its
// cursor, or as progress when it ends incomplete (keepProgress). A head page sets the progress's
// start and its judged attempt, so the next sweep's head reads every attempt GitHub lists above
// the newest one this sweep judged, whatever its time.
func (r *sweepRun) advance(seg segment, finished bool, next string, ended bool) {
	if !finished {
		r.unfinished = true
	}
	if r.unfinished || r.progressKey == "" {
		return
	}
	var owed []stretch
	if !ended {
		owed = []stretch{seg.owedFrom(next)}
	}
	if seg.head {
		r.headAdvanced = true
		r.progress.At = r.now
		if r.judged != nil {
			r.progress.Judged = r.judged.ID
		}
		if r.backlog != nil {
			owed = append(owed, r.backlog.owedFrom(r.backlog.from))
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

// keepBacklog writes the backlog the sweep gave a stored stretch up for, unless a page this sweep
// could not finish holds the progress where it was.
func (r *sweepRun) keepBacklog() {
	if r.unfinished || r.progressKey == "" {
		return
	}
	r.progress.Owed = []stretch{r.backlog.owedFrom(r.backlog.from)}
	r.saveProgress()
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
		owed := []stretch{r.head.owedFrom("")}
		if r.backlog != nil {
			owed = append(owed, r.backlog.owedFrom(r.backlog.from))
		}
		r.progress = listingProgress{At: r.now, Owed: owed}
	}
	if !r.progress.same(r.saved) {
		r.saveProgress()
	}
}

// dropProgress deletes the progress the bucket holds once a sweep ends its listing whole: a running
// sweep that writes its cursor, or a sweep given a window that owes nothing more.
func (r *sweepRun) dropProgress() {
	if r.progressKey != "" && r.saved.held() {
		r.progress = listingProgress{}
		r.saveProgress()
	}
}

// saveProgress writes the progress, or deletes it when none is owed. It is written over whatever
// the bucket holds: two sweepers that overlap each write only pages they finished, so the worst a
// lost or overwritten write does is make a later sweep read again what one of them read. A write
// that fails is logged and no more, for the same reason.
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

// readProgress reads the listing progress held under key, the zero value when none is held.
func (s *Sweeper) readProgress(key string) (listingProgress, error) {
	progress, _, err := readState[listingProgress](s.state, s.key(key), "listing progress")
	return progress, err
}
