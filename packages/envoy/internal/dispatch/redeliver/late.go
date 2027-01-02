package redeliver

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"time"
)

const (
	firstPace       = 1600 * time.Millisecond
	shortestHold    = time.Minute
	unfinishedAfter = 2 * time.Hour
	finishedKey     = "finished"
	outageSection   = `"An outage nobody planned" in docs/site/src/content/docs/dispatch/server/ci-lane.md`
)

// Backlog is what a pass that left due deliveries unsent did not ask for, of all that GitHub still
// keeps: Open deliveries, which take Needs at the pace of the newest full pass. At least Lost of
// them reach the end of their 72 hours before their turn, the first at FirstLossAt.
type Backlog struct {
	Open        int
	Needs       time.Duration
	Lost        int
	FirstLossAt time.Time
}

type finishedRecord struct {
	At time.Time `json:"at"`
}

func (r *sweepRun) finish() {
	now := r.s.now()
	if r.requests > 0 && r.requests >= r.maxRequests() {
		r.s.perRepeat = max(now.Sub(r.now)/time.Duration(r.requests), 1)
	}
	r.report.Backlog = r.backlog(now)
	if r.continuous && !r.dryRun {
		r.s.passFinished(now)
	}
}

func (r *sweepRun) backlog(now time.Time) *Backlog {
	settled := map[string]bool{}
	for _, decision := range r.report.Decisions {
		switch decision.Outcome {
		case Waiting, ClaimedElsewhere, RateLimited:
		default:
			settled[decision.GUID] = true
		}
	}
	var ends []time.Time
	dueLeft := false
	for _, delivery := range r.queue {
		end := delivery.first.Add(retention)
		if delivery.closed || settled[delivery.attempt.GUID] || !now.Before(end) {
			continue
		}
		ends = append(ends, end)
		dueLeft = dueLeft || delivery.due
	}
	if !dueLeft {
		return nil
	}
	slices.SortFunc(ends, time.Time.Compare)
	from := now
	if until := later(r.report.RateLimitedUntil, r.budgetHeldUntil); !until.IsZero() {
		from = later(until, now.Add(shortestHold))
	}
	each := cmp.Or(r.s.perRepeat, firstPace)
	left := &Backlog{Open: len(ends), Needs: time.Duration(len(ends)) * each}
	for i, end := range ends {
		lost := i + 1 - int(max(end.Sub(from), 0)/each)
		if lost > 0 && left.Lost == 0 {
			left.FirstLossAt = end
		}
		left.Lost = max(left.Lost, lost)
	}
	return left
}

func (s *Sweeper) sayLate(left *Backlog) {
	if left == nil || left.Lost == 0 {
		return
	}
	s.Logger.Error("webhook redelivery cannot bring every delivery back in time", append(s.hookAttrs(),
		"open", left.Open, "time_needed", left.Needs.Round(time.Second).String(), "lost_at_least", left.Lost,
		"first_loss_at", left.FirstLossAt.UTC().Format(time.RFC3339), "follow", outageSection)...)
}

func (s *Sweeper) sayUnfinished(ctx context.Context) {
	now := s.now()
	if s.firstPassAt.IsZero() {
		s.firstPassAt = now
	}
	s.readFinished(ctx)
	name, since := "last_finished_at", s.finishedAt
	if since.IsZero() {
		name, since = "first_pass_at", s.firstPassAt
	}
	if now.Sub(since) < unfinishedAfter {
		return
	}
	s.Logger.Error("webhook redelivery has not finished a pass", append(s.hookAttrs(),
		name, since.UTC().Format(time.RFC3339), "follow", outageSection)...)
}

func (s *Sweeper) readFinished(ctx context.Context) {
	if s.openState(ctx) != nil {
		return
	}
	stored, _, err := readState[finishedRecord](bucket{KeyValue: s.state.KeyValue}, s.key(finishedKey), "time of the last finished pass")
	if err != nil {
		s.Logger.Warn("webhook redelivery cannot read when a pass last finished; it counts from what this process saw", append(s.hookAttrs(), "error", err)...)
		return
	}
	s.finishedAt = later(s.finishedAt, stored.At)
}

func (s *Sweeper) passFinished(at time.Time) {
	s.finishedAt = at
	value, err := json.Marshal(finishedRecord{At: at})
	if err == nil {
		_, err = s.state.Put(s.key(finishedKey), value)
	}
	if err != nil {
		s.Logger.Warn("webhook redelivery cannot store when this pass finished; another process counts from an earlier one", append(s.hookAttrs(), "error", bucketErr(err))...)
	}
}
