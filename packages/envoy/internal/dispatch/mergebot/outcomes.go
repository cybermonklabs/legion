package mergebot

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// The bounds of the outcome step (recordOutcomes).
const (
	// OutcomeReach is how far back a process's first step reads a repository's queue reads: a
	// head that ended before it, while no process's bot read the queue, gets no outcome.
	OutcomeReach      = 24 * time.Hour
	queueReadsPerStep = 500
	endsPerStep       = 20
)

type outcomeState struct {
	read       QueueRead
	walked     bool
	ended      []endedHead
	decided    map[headKey]time.Time
	groups     map[string]watchedGroup
	causes     map[runKey]Cause
	failures   map[runKey]RunFailures
	changes    map[headKey]cachedMemberChange
	budget     outcomeReadBudget
	afterGroup string
	watchFirst bool
}

type runKey struct {
	id      int64
	attempt int
}

type watchedGroup struct {
	members []QueueEntry
	seen    time.Time
}

type groupRunRead struct {
	runs   []GroupRun
	err    error
	listed bool
}

type endedHead struct {
	entry      QueueEntry
	group      string
	members    []QueueEntry
	gone       time.Time
	unobserved bool
	decision   *departureDecision
}

type departureDecision struct {
	event      RemovalEvent
	associated bool
	run        GroupRun
	outcome    Outcome
	ready      bool
}

func (b *Bot) recordOutcomes(ctx context.Context, repo string, now time.Time) {
	log := b.log().With("repo", repo)
	state := b.outcomes[repo]
	if state == nil {
		recorded, err := b.Store.OutcomesBetween(ctx, repo, now.Add(-2*OutcomeReach), now.Add(OutcomeReach))
		if err != nil {
			log.Error("dispatch: merge bot: read the outcomes already recorded", "error", err)
			return
		}
		state = &outcomeState{read: QueueRead{ReadAt: now.Add(-OutcomeReach)}, decided: map[headKey]time.Time{}}
		for _, o := range recorded {
			state.decided[headKey{o.Number, o.Head}] = now
		}
		b.outcomes[repo] = state
	}
	for key, at := range state.decided {
		if now.Sub(at) > 2*OutcomeReach {
			delete(state.decided, key)
		}
	}
	reads, err := b.Store.QueueReadsAfter(ctx, repo, state.read.ReadAt, queueReadsPerStep)
	if err != nil {
		log.Error("dispatch: merge bot: read the queue reads", "error", err)
		return
	}
	if state.groups == nil {
		state.groups = map[string]watchedGroup{}
		state.causes = map[runKey]Cause{}
		state.failures = map[runKey]RunFailures{}
		state.changes = map[headKey]cachedMemberChange{}
	}
	state.budget = outcomeReadBudget{left: OutcomeReadsPerStep, timeouts: b.TimeoutClock}
	for key, cached := range state.changes {
		if now.Sub(cached.usedAt) > OutcomeReach {
			delete(state.changes, key)
		}
	}
	for _, next := range reads {
		if state.walked {
			state.walk(next)
		}
		cumulative := CumulativeMembers(next.Groups)
		for i, group := range next.Groups {
			members := cumulative[i]
			if group.GroupSHA != "" {
				watched := state.groups[group.GroupSHA]
				if len(members) > len(watched.members) {
					watched.members = slices.Clone(members)
				}
				watched.seen = next.ReadAt
				state.groups[group.GroupSHA] = watched
			}
		}
		state.read, state.walked = next, true
	}
	var decided []Outcome
	var heads []endedHead
	runs := map[string]groupRunRead{}
	watchFirst := state.watchFirst
	state.watchFirst = !state.watchFirst
	if watchFirst {
		b.watchGroups(ctx, repo, now, state, runs)
	}
	kept := state.ended[:0]
	var retry []endedHead
	for k, h := range state.ended {
		if k >= endsPerStep || state.budget.left == 0 {
			kept = append(kept, state.ended[k:]...)
			break
		}
		outcome, verdict, err := b.decideEnd(ctx, repo, &h, state, runs)
		switch {
		case errors.Is(err, errOutcomeReadBudget):
			retry = append(retry, h)
		case err != nil:
			log.Warn("dispatch: merge bot: decide how a head ended", "number", h.entry.Number, "head", h.entry.Head, "group", h.group, "error", err)
			retry = append(retry, h)
		case verdict == endWaits:
			retry = append(retry, h)
		case verdict == endRecords:
			if h.decision == nil {
				h.decision = &departureDecision{}
			}
			h.decision.outcome, h.decision.ready = outcome, true
			decided, heads = append(decided, outcome), append(heads, h)
		}
	}
	if waiting := len(state.ended) - endsPerStep; waiting > 0 {
		log.Info("dispatch: merge bot: ended heads wait for the next step", "waiting", waiting)
	}
	state.ended = append(kept, retry...)
	if !watchFirst {
		b.watchGroups(ctx, repo, now, state, runs)
	}
	if len(decided) == 0 {
		return
	}
	if err := b.Store.RecordOutcomes(ctx, decided); err != nil {
		log.Error("dispatch: merge bot: record the outcomes", "error", err)
		state.ended = append(state.ended, heads...)
		return
	}
	for _, o := range decided {
		state.decided[headKey{o.Number, o.Head}] = now
		log.Info("dispatch: merge bot: recorded how a head ended", "number", o.Number, "head", o.Head, "kind", o.Kind, "group", o.GroupSHA, "run", o.Run, "test", o.Test)
	}
}

func (s *outcomeState) walk(next QueueRead) {
	held := map[headKey]bool{}
	complete := true
	for _, g := range next.Groups {
		for _, e := range g.Entries {
			if e.Number == 0 || e.Head == "" {
				complete = false
				continue
			}
			held[headKey{e.Number, e.Head}] = true
		}
	}
	s.ended = slices.DeleteFunc(s.ended, func(h endedHead) bool {
		return h.decision == nil && held[headKey{h.entry.Number, h.entry.Head}]
	})
	if complete {
		for i := range s.ended {
			if s.ended[i].unobserved {
				s.ended[i].unobserved = false
				s.ended[i].gone = next.ReadAt
			}
		}
	}
	var cumulative [][]QueueEntry
	for i, g := range s.read.Groups {
		var ahead []QueueEntry
		for _, e := range g.Entries {
			key := headKey{e.Number, e.Head}
			if e.Number == 0 || e.Head == "" || held[key] {
				continue
			}
			if _, done := s.decided[key]; done || slices.ContainsFunc(s.ended, func(h endedHead) bool { return h.entry.Number == e.Number && h.entry.Head == e.Head }) {
				continue
			}
			if ahead == nil {
				if cumulative == nil {
					cumulative = CumulativeMembers(s.read.Groups)
				}
				ahead = slices.Clone(cumulative[i])
			}
			s.ended = append(s.ended, endedHead{entry: e, group: g.GroupSHA, members: ahead, gone: next.ReadAt, unobserved: !complete})
		}
	}
}

type endVerdict int

const (
	endRecords endVerdict = iota
	endWaits
	endRecordsNone
)

func (b *Bot) decideEnd(ctx context.Context, repo string, h *endedHead, state *outcomeState, reads map[string]groupRunRead) (Outcome, endVerdict, error) {
	if h.decision != nil && h.decision.ready {
		return h.decision.outcome, endRecords, nil
	}
	outcome := Outcome{Repo: repo, Number: h.entry.Number, Head: h.entry.Head, GroupSHA: h.group, At: h.gone}
	if h.decision == nil || !h.decision.associated {
		pr, err := readOutcome(ctx, state, func(readCtx context.Context) (PullRequestState, error) {
			return b.GitHub.PullRequest(readCtx, repo, h.entry.Number)
		})
		if h.unobserved {
			if err == nil && pr.Merged && pr.Head == h.entry.Head {
				outcome.Kind, outcome.GroupSHA = OutcomeLanded, ""
				outcome.At = pr.MergedAt.UTC()
				if pr.MergedAt.IsZero() {
					outcome.At = b.now()
				}
				return outcome, endRecords, nil
			}
			if waited := b.now().Sub(h.gone); waited >= OutcomeReach {
				b.log().Warn("dispatch: merge bot: unobserved queue end expired",
					"repo", repo, "number", h.entry.Number, "head", h.entry.Head, "waited", waited)
				return Outcome{}, endRecordsNone, nil
			}
			return Outcome{}, endWaits, err
		}
		if err != nil {
			return Outcome{}, endWaits, err
		}
		if pr.Merged && pr.Head == h.entry.Head {
			outcome.Kind = OutcomeLanded
			if !pr.MergedAt.IsZero() {
				outcome.At = pr.MergedAt.UTC()
			}
			return outcome, endRecords, nil
		}
	}
	if err := b.associateDeparture(ctx, repo, h, state, reads); err != nil {
		return Outcome{}, endWaits, err
	}
	run := h.decision.run
	if run.ID == 0 {
		outcome.Kind = OutcomeLeftOther
		return outcome, endRecords, nil
	}
	if err := b.recordCause(ctx, repo, h.group, run, h.members, state); err != nil {
		return Outcome{}, endWaits, err
	}
	outcome.Kind, outcome.Run = OutcomeLeftOther, run.ID
	outcome.At = run.CompletedAt.UTC()
	cause := state.causes[runKey{run.ID, max(run.Attempt, 1)}]
	if _, leaving := cause.Verdict(); slices.Contains(leaving, h.entry.Number) {
		outcome.Kind, outcome.Test = OutcomeLeftOwnFailure, namingTest(cause, h.entry.Number)
	}
	return outcome, endRecords, nil
}

func (b *Bot) groupRuns(ctx context.Context, repo, group string, members []QueueEntry, state *outcomeState, reads map[string]groupRunRead) ([]GroupRun, error) {
	if group == "" {
		return nil, nil
	}
	read := b.readGroupRuns(ctx, repo, group, state, reads)
	if !read.listed {
		return read.runs, read.err
	}
	read.err = nil
	for _, run := range read.runs {
		if !run.Completed || !FailedConclusion(run.Conclusion) {
			continue
		}
		if err := b.recordCause(ctx, repo, group, run, members, state); err != nil {
			if read.err == nil {
				read.err = err
			}
			if errors.Is(err, errOutcomeReadBudget) {
				break
			}
		}
	}
	reads[group] = read
	return read.runs, read.err
}

func (b *Bot) cause(ctx context.Context, repo string, run GroupRun, members []QueueEntry, state *outcomeState) (Cause, error) {
	key := runKey{run.ID, max(run.Attempt, 1)}
	failures, held := state.failures[key]
	var err error
	if !held {
		failures, err = readOutcome(ctx, state, func(readCtx context.Context) (RunFailures, error) {
			return b.GitHub.FailedTargets(readCtx, repo, run)
		})
		if err == nil {
			state.failures[key] = failures
		}
	}
	artifacts := failures.Jobs
	if err != nil || len(artifacts) == 0 || slices.ContainsFunc(artifacts, func(job FailedJob) bool { return job.TargetsFile == nil }) {
		cause := FindCause(artifacts, nil)
		cause.Cancelled = failures.Cancelled
		return cause, err
	}
	cache := causeCache{
		failures: map[runKey]RunFailures{key: failures},
		change: func(ctx context.Context, m QueueEntry) (MemberChange, error) {
			head := headKey{m.Number, m.Head}
			cached, held := state.changes[head]
			if !held {
				var err error
				cached.change, err = readOutcome(ctx, state, func(readCtx context.Context) (MemberChange, error) {
					return b.GitHub.Changes(readCtx, repo, m.Number, m.Head)
				})
				if err != nil {
					return cached.change, err
				}
			}
			cached.usedAt = b.now()
			state.changes[head] = cached
			return cached.change, nil
		},
	}
	cause, err := causeOf(ctx, b.GitHub, repo, run, members, &cache)
	if !cause.Complete && cause.Unknown == "" {
		cause.Unknown = "the failed jobs do not explain their complete work"
	}
	return cause, err
}

// FailedConclusion is whether a run's conclusion is a failure that removes its merge group's pull
// requests from the queue: a conclusion of the fail class of the one table of conclusion classes
// (cievidence.Conclusion.Class). A run still going, cancelled, skipped, neutral or passed did not
// fail. The bot's outcomes and the shadow route's comparison read a run's failure by it alone.
func FailedConclusion(conclusion string) bool {
	return cievidence.Conclusion(conclusion).Class() == cievidence.ClassFail
}

func namingTest(cause Cause, number int) string {
	return namingTarget(cause, number).Label
}

func namingTarget(cause Cause, number int) CauseTarget {
	for _, t := range cause.Targets {
		if len(t.Members) == 1 && t.Members[0] == number {
			return t
		}
	}
	return CauseTarget{}
}
