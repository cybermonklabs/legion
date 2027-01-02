package redeliver

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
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

// maxOwed is main's bound on the stretches a listing keeps owed: the newest and the oldest. A
// sweep that writes its progress merges every stretch between them into the newest (keepOwed), as
// main's saveProgress merged the head's unfinished stretch into the newer one. A resumed sweep
// reads from those two pages alone, each down to its own bound, as main's did (its resume read
// Owed[0] and the last of Owed and dropped those between, resumeOwed), and asks GitHub for no page
// at a cursor saved between them.
const maxOwed = 2

func keepOwed(owed []stretch) []stretch {
	kept := make([]stretch, 0, len(owed))
	for _, next := range owed {
		key := listingPageKey(next.Next)
		if i := slices.IndexFunc(kept, func(k stretch) bool {
			current := listingPageKey(k.Next)
			return current == key
		}); i >= 0 {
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

// resumeOwed is the stretches a resumed sweep reads from held, the stretches its progress saved:
// the first and the last, as main's resume read them, the first down to its own bound. A progress
// that holds more than maxOwed stretches, which no write of this build leaves, drops those between;
// merging them into the first (keepOwed) would follow the first's pages down to a later stretch's
// bound, where main stopped at the first's.
func resumeOwed(held []stretch) []stretch {
	if len(held) > maxOwed {
		held = []stretch{held[0], held[len(held)-1]}
	}
	return keepOwed(held)
}

type segment struct {
	from   string
	bound  time.Time
	head   bool
	stored bool
	owed   int
	judged int64
	late   *lateness
}

func (s segment) ends(attempt githubapp.Delivery) bool {
	return attempt.DeliveredAt.Before(s.bound)
}

func (s segment) owedFrom(next string) stretch {
	return stretch{Next: next, Bound: s.bound, Judged: s.judged}
}

const defaultDecisions = 10_000

const appBudgetReserve = 5

func budgetFloor(limit int64) int64 {
	return limit / appBudgetReserve
}

func underBudgetFloor(rate githubapp.RateHeaders) bool {
	return rate.HasRemaining && rate.Remaining < budgetFloor(rate.Limit)
}

type deliveryCandidate struct {
	attempt githubapp.Delivery
	first   time.Time
	below   *lateAttempt
	asked   bool
	ready   bool
	listed  bool
	closed  bool
}

func retryDeadline(attempt githubapp.Delivery, first time.Time) (time.Time, bool) {
	if ciResult(attempt.Event) && !unprocessable(attempt) {
		return time.Time{}, false
	}
	return first.Add(retention - Interval), true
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
	s               *Sweeper
	ctx             context.Context
	now             time.Time
	report          Report
	manual          bool
	dryRun          bool
	requests        int
	queue           []deliveryCandidate
	queued          map[string]int
	due             map[string]bool
	ready           int
	decided         map[string]bool
	delivered       map[string]bool
	progress, saved listingProgress
	owed            []stretch
	headOwed        stretch
	oldestStarted   bool
	headLast        string
	headReadAt      time.Time
	budgetUnknown   bool
	budgetHeldUntil time.Time
	judged          *judgedAttempt
	answers         answerWindow
	awaiting        map[string]awaitedRequest
	pages           map[string]listingPageRead
}

func (s *Sweeper) newRun(ctx context.Context) *sweepRun {
	run := &sweepRun{
		s: s, now: s.now(),
		report:    Report{Complete: true},
		decided:   map[string]bool{},
		delivered: map[string]bool{},
		queued:    map[string]int{},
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

func (r *sweepRun) stopAtBudgetFloor() bool {
	rate := r.report.AppRate
	floor := budgetFloor(rate.Limit)
	if !underBudgetFloor(rate) {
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
				"floor", floor, "until", until.UTC().Format(time.RFC3339))...)
		if !r.dryRun {
			r.s.holdForBudget(r.ctx, until)
		}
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
	return !r.manual && len(r.queue)+len(r.decided) >= r.maxDecisions() ||
		!r.dryRun && rate.HasRemaining && rate.Remaining-budgetFloor(rate.Limit)+1 <= int64(min(r.ready+len(r.due), r.maxRequests()))
}

func (r *sweepRun) atPageCap() bool {
	return r.s.MaxListingPages > 0 && r.report.ListingRequests >= r.s.MaxListingPages
}

func (r *sweepRun) atBacklogShare(seg segment) bool {
	pages := r.s.MaxListingPages
	return !r.manual && seg.head && len(r.owed) > 0 && pages > 0 &&
		r.report.ListingRequests >= pages-pages/2
}

func (r *sweepRun) resume(held listingProgress) {
	r.progress, r.saved = held, held
	if len(held.Owed) == 0 {
		return
	}
	r.report.Resumed = true
	r.owed = resumeOwed(held.Owed)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func (r *sweepRun) readListing(head segment, due []openRecord) (bool, error) {
	r.awaiting = r.awaited(due)
	defer func() {
		pending := len(r.owed) > 0 || !r.headOwed.Bound.IsZero()
		if pending {
			r.report.Complete = false
		}
		r.answers = answerWindow{
			scheduled: true,
			newest:    !r.headReadAt.IsZero(),
			at:        r.headReadAt,
			pending:   r.s.MaxListingPages > 0 && pending,
		}
	}()
	last := len(r.owed) - 1
	if r.progress.OlderFirst && last >= 0 && r.s.MaxListingPages <= 1 {
		if limited, err := r.readOwedAt(last); limited || err != nil {
			return limited, err
		}
		if last >= len(r.owed) {
			last = -1
		}
	} else {
		last = -1
	}
	if limited, err := r.read(head); limited || err != nil {
		if err != nil && !r.oldestStarted && len(r.owed) > 0 {
			r.progress.OlderFirst = true
		}
		return limited, err
	}
	if r.s.MaxListingPages > 0 {
		for i := len(r.owed) - 1; i >= 0; i-- {
			if i == last {
				continue
			}
			if limited, err := r.readOwedAt(i); limited || err != nil {
				return limited, err
			}
		}
		if !r.headOwed.Bound.IsZero() && !r.atPageCap() && !r.stopAtBudgetFloor() && !r.discoveryCapped() {
			head := r.headOwed
			r.owed = slices.Insert(r.owed, 0, head)
			r.headOwed = stretch{}
			return r.read(segment{from: head.Next, bound: head.Bound, owed: 0})
		}
	} else {
		for i := 0; i < len(r.owed); {
			if i == last {
				break
			}
			count := len(r.owed)
			if limited, err := r.readOwedAt(i); limited || err != nil {
				return limited, err
			}
			if len(r.owed) == count {
				i++
			} else if last >= 0 {
				last--
			}
		}
	}
	return false, nil
}

func (r *sweepRun) read(seg segment) (limited bool, err error) {
	link := seg.from
	unfinished := false
	fallback := seg.stored && link != ""
	visited := make(map[string]bool)
	for {
		key := listingPageKey(link)
		if visited[key] {
			return false, r.listingFailed(seg, errors.New("the webhook delivery listing repeated a page link"))
		}
		visited[key] = true
		read, seen := r.pages[key]
		if !seen {
			discoveryCapped := r.discoveryCapped()
			if r.stopAtBudgetFloor() || r.atPageCap() || discoveryCapped {
				r.report.Complete = false
				if discoveryCapped && len(r.owed) > 0 && !r.oldestStarted {
					r.progress.OlderFirst = true
				}
				return false, nil
			}
			if r.atBacklogShare(seg) {
				return false, nil
			}
			if r.s.ListingPace > 0 && r.report.ListingRequests > 0 {
				if err := r.s.clock().Sleep(r.ctx, r.s.ListingPace); err != nil {
					return false, err
				}
			}
			if err := r.s.mayAsk(r.ctx); err != nil {
				if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
					return true, nil
				}
				return true, r.listingFailed(seg, err)
			}
			if !seg.head && !r.oldestStarted {
				r.oldestStarted = true
				r.progress.OlderFirst = !r.progress.OlderFirst
			}
			r.report.ListingRequests++
			started := r.s.now()
			page, err := r.s.GitHub.DeliveryPage(r.ctx, link)
			if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
				return true, nil
			}
			if err != nil && fallback && r.ctx.Err() == nil {
				r.s.Logger.Warn("webhook redelivery cannot take up the listing an earlier sweep left unfinished; it reads on from the newest attempts instead",
					append(r.s.hookAttrs(), "bound", seg.bound.Format(time.RFC3339), "error", err)...)
				link, fallback = r.headLast, false
				continue
			}
			if err != nil {
				return false, r.listingFailed(seg, err)
			}
			if link == "" && r.headReadAt.IsZero() {
				r.headReadAt = started
			}
			if seg.head && link == "" {
				for _, newest := range page.Attempts {
					if seg.ends(newest) {
						break
					}
					if newest.Status != "OK" {
						if r.judged == nil || newest.ID > r.judged.ID {
							r.judged = &judgedAttempt{ID: newest.ID, DeliveredAt: newest.DeliveredAt}
						}
						break
					}
				}
			}
			read.page = page
		}
		reached, finished, limited, err := r.readPage(key, read, seen, seg)
		if limited || err != nil {
			return limited, err
		}
		ended := reached || read.page.Next == ""
		unfinished = unfinished || !finished
		if !unfinished {
			r.advance(seg, read.page.Next, ended)
		}
		if ended {
			if seg.head {
				r.headLast = link
				if r.manual && !unfinished {
					r.answers = answerWindow{newest: true, at: r.now, back: r.now, low: seg.bound}
				}
			}
			return false, nil
		}
		link, fallback = read.page.Next, false
	}
}

type listingPageRead struct {
	page     githubapp.DeliveryPage
	last     githubapp.Delivery
	finished bool
}

func listingPageKey(link string) string {
	page, err := url.Parse(link)
	if err != nil {
		return link
	}
	q := page.Query()
	if cursor := q.Get("cursor"); cursor != "" && !q.Has("status") {
		page.RawQuery = url.Values{"cursor": {cursor}}.Encode()
	}
	return page.String()
}

func (r *sweepRun) readPage(key string, read listingPageRead, seen bool, seg segment) (reached, finished, limited bool, err error) {
	if seen && read.page.Attempts == nil {
		return seg.ends(read.last), read.finished, false, nil
	}
	reached, finished, limited, err = r.decidePage(read.page.Attempts, seg)
	if limited || err != nil {
		return reached, finished, limited, err
	}
	if !reached {
		if n := len(read.page.Attempts); n > 0 {
			last := read.page.Attempts[n-1]
			read.last = githubapp.Delivery{ID: last.ID, DeliveredAt: last.DeliveredAt}
		}
		read.page.Attempts = nil
	}
	read.finished = finished
	if r.pages == nil {
		r.pages = make(map[string]listingPageRead)
	}
	r.pages[key] = read
	return reached, finished, false, nil
}

func (r *sweepRun) listingFailed(seg segment, err error) error {
	err = fmt.Errorf("list webhook deliveries since %s: %w", seg.bound.Format(time.RFC3339), err)
	githubreads.NoteFailure(r.ctx, err)
	return err
}

func (r *sweepRun) decidePage(attempts []githubapp.Delivery, seg segment) (reached, finished, limited bool, err error) {
	failed := map[string]int{}
	okHere := make(map[string]bool)
	var failures []deliveryCandidate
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
		if i, seen := failed[guid]; seen {
			failures[i].first = earliest(failures[i].first, attempt.DeliveredAt)
		} else {
			failed[guid] = len(failures)
			failures = append(failures, deliveryCandidate{
				attempt: attempt, first: attempt.DeliveredAt, below: seg.late.below(attempt), listed: true,
			})
		}
	}
	finished = true
	for _, candidate := range failures {
		guid := candidate.attempt.GUID
		if r.decided[guid] {
			continue
		}
		if r.delivered[guid] || okHere[guid] {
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
	candidate.asked = current.asked()
	candidate.closed = current.closed()
	live := current.InFlight && r.s.now().Before(current.claimEndsAt())
	newestUnclaimed := candidate.attempt.ID > current.Delivery.ID &&
		!current.InFlight && current.LastAttemptAt.IsZero() && current.Attempts+current.Refusals == 0 && current.Seen == 0
	rescheduled := current.open() && candidate.attempt.DeliveredAt.After(current.Delivery.DeliveredAt) &&
		unprocessable(candidate.attempt) != unprocessable(current.Delivery)
	if !current.closed() && (!current.open() || candidate.first.Before(first) || newestUnclaimed || rescheduled) {
		if live {
			r.report.Complete, left = false, true
		} else {
			if rescheduled {
				if requests := current.Attempts + current.Refusals; requests > 0 {
					current.NextAttemptAt = candidate.nextAttemptAt(current.LastAttemptAt, requests, r.s.now())
				}
				current.InFlight, current.ClaimedAt = false, time.Time{}
				current.Awaiting, current.Unanswered = time.Time{}, time.Time{}
			}
			if !current.open() || newestUnclaimed || rescheduled {
				current.Delivery = candidate.attempt
			}
			current.FirstDeliveredAt = candidate.first
			if !r.dryRun {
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
			queued.listed = candidate.listed
		} else if queued.attempt.ID == candidate.attempt.ID {
			queued.listed = queued.listed || candidate.listed
		}
		queued.asked = queued.asked || candidate.asked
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
		i, queued := r.queued[open.guid]
		if !queued && !r.canKey(open.guid) {
			continue
		}
		candidate := deliveryCandidate{
			attempt: open.record.Delivery,
			first:   firstDeliveredAt(open.record, time.Time{}),
			asked:   open.record.asked(),
			ready:   !r.now.Before(r.s.attention(open.record)) && !r.now.Before(open.record.NextAttemptAt),
		}
		if queued && candidate.attempt.ID <= r.queue[i].attempt.ID {
			candidate.ready = false
		}
		r.enqueue(candidate)
	}
	now := r.s.now()
	expired := func(candidate deliveryCandidate) bool { return !now.Before(candidate.first.Add(retention)) }
	r.report.Due = &KindCounts{}
	for _, candidate := range r.queue {
		if candidate.ready && !expired(candidate) && !r.decided[candidate.attempt.GUID] {
			r.report.Due.add(candidate.attempt.Event, candidate.attempt.StatusCode)
		}
	}
	slices.SortStableFunc(r.queue, func(a, b deliveryCandidate) int {
		if ea, eb := expired(a), expired(b); ea != eb {
			if ea {
				return 1
			}
			return -1
		}
		return compareCandidates(a, b, now)
	})
	for _, candidate := range r.queue {
		guid := candidate.attempt.GUID
		if r.decided[guid] {
			continue
		}
		if (r.requests >= r.maxRequests() || r.stopAtBudgetFloor()) && !r.delivered[guid] && !expired(candidate) {
			r.report.Complete = false
			r.report.Capped = r.report.Capped || candidate.ready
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
	if r.stopAtBudgetFloor() {
		r.report.Complete, r.report.Capped = false, false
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
	answers := r.answers
	answers.manualOpen = r.manual && r.due[guid]
	decision, requested, err := r.s.decide(r.ctx, candidate, delivered, r.now, late, answers, r.dryRun)
	if decision.held {
		if r.manual {
			r.report.Complete = false
		}
		if r.dryRun {
			decision.Outcome = Waiting
			r.report.Decisions = append(r.report.Decisions, decision)
			return false, false, nil
		}
		delete(r.decided, guid)
		return false, false, nil
	}
	if below != nil && decision.unseen && decision.Outcome != "" {
		r.countLate(decision, *below)
	}
	if r.s.stoppedAtLimit(r.ctx, &r.report, err) {
		// A lost lease stops the pass before the request with no outcome: the delivery stays due,
		// and the report names no decision for it, as main's errLeaseLost named none.
		if decision.Outcome != "" {
			r.report.Decisions = append(r.report.Decisions, decision)
		}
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

func (r *sweepRun) advance(seg segment, next string, ended bool) {
	if !seg.head {
		if ended {
			r.owed = slices.Delete(r.owed, seg.owed, seg.owed+1)
		} else {
			r.owed[seg.owed].Next = next
		}
		r.syncProgress()
		return
	}
	r.progress.At = r.now
	if r.judged != nil {
		r.progress.Judged = r.judged.ID
	}
	r.headOwed = stretch{}
	if !ended {
		r.headOwed = seg.owedFrom(next)
	}
	if ended && len(r.owed) == 0 {
		r.progress.Owed = nil
		return
	}
	r.syncProgress()
}

func (r *sweepRun) syncProgress() {
	owed := slices.Clone(r.owed)
	if !r.headOwed.Bound.IsZero() {
		owed = append([]stretch{r.headOwed}, owed...)
	}
	r.progress.Owed = keepOwed(owed)
	if len(r.progress.Owed) == 0 {
		r.progress.OlderFirst = false
	}
	r.keepProgress()
}

func (r *sweepRun) readOwed() (limited bool, err error) {
	for i := len(r.owed) - 1; i >= 0; i-- {
		if limited, err := r.readOwedAt(i); limited || err != nil {
			return limited, err
		}
	}
	return false, nil
}

func (r *sweepRun) readOwedAt(i int) (bool, error) {
	owed := r.owed[i]
	return r.read(segment{from: owed.Next, bound: later(owed.Bound, r.now.Add(-retention)), stored: true, owed: i})
}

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
	if r.dryRun {
		return
	}
	name := progressKey
	if r.manual {
		name = sinceProgressKey
	}
	key := r.s.key(name)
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
