package searchkit

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (q *meaningQueue) recordColdDrops(trace *SearchTrace) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	if q.coldDrops.Count == 0 {
		q.mu.Unlock()
		return
	}
	dropped := searchColdDrops{Count: q.coldDrops.Count, Sample: slices.Clone(q.coldDrops.Sample)}
	q.mu.Unlock()
	trace.steps = append(trace.steps, SearchStep{Name: searchStepColdDropped, Outcome: core.SearchOutcomeTimedOut, Dropped: &dropped})
}

func (q *meaningQueue) recordFilteredPasses(trace *SearchTrace) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, pass := range q.filteredPasses {
		if pass.outcome != 0 {
			trace.steps = append(trace.steps, SearchStep{Name: searchStepFilteredPass, US: pass.preparation.Microseconds(),
				Outcome: pass.outcome.String(), Path: pass.graph})
		}
	}
	if q.worstKept.outcome != 0 {
		trace.steps = append(trace.steps, SearchStep{Name: searchStepFilteredPass, US: q.worstKept.elapsed.Microseconds(),
			Outcome: q.worstKept.outcome.String(), Path: q.worstKept.graph})
	}
}

func (q *meaningQueue) recordRounds(trace *SearchTrace, joined time.Time, outcome string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	left := q.clock.Now()
	merged, first := left, outcome
	if !q.mergedAt.IsZero() {
		merged, first = q.mergedAt, core.SearchOutcomeOK
		if merged.Before(joined) {
			merged = joined
		}
	}
	trace.recordPart(searchStepRound1, merged.Sub(joined), first)
	if trace != nil && q.shortWalks.Count > 0 {
		trace.steps[len(trace.steps)-1].Short = &searchShortWalks{Count: q.shortWalks.Count, Sample: slices.Clone(q.shortWalks.Sample)}
	}
	trace.recordPart(searchStepSlowestWalk, q.slowestWalk, first)
	trace.recordPart(searchStepSlowestExact, q.slowestExact, first)
	if !q.mergedAt.IsZero() {
		trace.recordPart(searchStepRound2, left.Sub(merged), outcome)
	}
}

func (q *meaningQueue) recordHelpers(trace *SearchTrace, outcome string) {
	if trace == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	trace.steps = append(trace.steps, SearchStep{Name: searchStepHelpers, US: time.Duration(q.helpersHeld.Load()).Microseconds(),
		Outcome: outcome, Helpers: &searchHelpers{Asked: q.asked, Opened: q.opened}})
}
