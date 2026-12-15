package mergebot

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// The bounds of the outcome step (recordOutcomes).
const (
	// OutcomeReach is how far back a process's first step reads a repository's queue reads: a
	// head that ended before it, while no process's bot read the queue, gets no outcome.
	OutcomeReach = 24 * time.Hour
	// queueReadsPerStep is the most queue reads one step walks; the next step walks on from the
	// last of them.
	queueReadsPerStep = 500
	// endsPerStep bounds decisions as well as GitHub reads. Waiting heads rotate
	// behind unvisited heads so one slow cause cannot starve another.
	endsPerStep = 20
)

// outcomeState is what one repository's outcome step has walked: the last queue read (read, its
// ReadAt the moment the next walk goes on from), whether it has walked one yet (walked), the heads
// that left or could have left the queue whose outcome is not decided yet (ended),
// and each recorded head with when it was recorded (decided). An incomplete read
// never proves absence. An unobserved end past the recovery reach records no
// outcome and cannot suppress a later observed end at that head.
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

// endedHead is a named head missing from a later queue read, with its last known
// tested membership. An incomplete read sets unobserved: gone is then only when
// uncertainty began. A complete read proves absence and replaces gone with its
// read time; independent merge evidence can also decide the pending head.
type endedHead struct {
	entry      QueueEntry
	group      string
	members    []QueueEntry
	gone       time.Time
	unobserved bool
	decision   *departureDecision
}

// The decision retains removal evidence; associated freezes the run choice
// (including no association). Once ready, its exact outcome is retried as-is.
type departureDecision struct {
	event      RemovalEvent
	associated bool
	run        GroupRun
	outcome    Outcome
	ready      bool
}

// recordOutcomes walks repo's queue reads since the last one its state walked, at most
// queueReadsPerStep, keeping each head that left the queue, and then decides the oldest
// endsPerStep of those not decided (decideEnd) and records each outcome decided. A process's first
// step walks from OutcomeReach before now, and takes each head already recorded in that reach as
// decided. A head back in the queue at the same head before its outcome was decided has not ended.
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
	// decided and their heads, one for one; a failed record puts the heads back to wait.
	var decided []Outcome
	var heads []endedHead
	runs := map[string]groupRunRead{}
	// Alternate first access to the budget so neither a long ended-head queue
	// nor many watched groups can starve the other class of work.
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

// walk keeps named heads no longer identified by the next read. Only a read that
// names every entry proves absence; exact presence still proves a return even
// in an otherwise incomplete read.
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
		// Unknown entries cannot get their own outcome, but their unread changes
		// remain part of every named head's tested group and prevent false blame.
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

// decideEnd binds a departure only to an exact-group failed_checks removal and
// its unique prior failed required-CI attempt. Association and final outcome
// stay fixed across cause-read and persistence retries. Other proved removals
// are left_other at gone-at without an invented cause. A merge Dispatch already
// stores at the exact head lands it without a read of GitHub.
func (b *Bot) decideEnd(ctx context.Context, repo string, h *endedHead, state *outcomeState, reads map[string]groupRunRead) (Outcome, endVerdict, error) {
	if h.decision != nil && h.decision.ready {
		return h.decision.outcome, endRecords, nil
	}
	outcome := Outcome{Repo: repo, Number: h.entry.Number, Head: h.entry.Head, GroupSHA: h.group, At: h.gone}
	if h.decision == nil || !h.decision.associated {
		log := b.log().With("repo", repo, "number", h.entry.Number, "head", h.entry.Head)
		mergedAt, rows, storeErr := b.Store.StoredMerge(ctx, repo, h.entry.Number, h.entry.Head)
		if storeErr == nil && !mergedAt.IsZero() {
			log.Info(mergeEvidenceLog, "evidence", "stored")
			outcome.Kind, outcome.At = OutcomeLanded, mergedAt
			if h.unobserved {
				// As for GitHub's answer below: no queue read names the group it ended in.
				outcome.GroupSHA = ""
			}
			return outcome, endRecords, nil
		}
		pr, err := readOutcome(ctx, state, func(readCtx context.Context) (PullRequestState, error) {
			return b.GitHub.PullRequest(readCtx, repo, h.entry.Number)
		})
		if ctx.Err() == nil && !errors.Is(err, errOutcomeReadBudget) {
			logReadEvidence(log, storeErr, rows, pr, err, h.entry.Head)
		}
		if h.unobserved {
			if err == nil && pr.Merged && pr.Head == h.entry.Head {
				// The merge is proved, but no queue read identifies the group or run
				// it ended in. Do not attach the last observed group's evidence.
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

// mergeEvidenceLog is the one line decideEnd logs for each merge decision of an ended head, so an
// observed window counts store hits (evidence=stored), GitHub reads that found a merge the store
// lacked (evidence=recovered) and every other GitHub read (evidence=fallback, with its reason)
// apart. The recovered count is what decides when the GitHub read can go.
const mergeEvidenceLog = "dispatch: merge bot: merge evidence"

// logReadEvidence logs a GitHub read of an ended head's pull request by what the store answered
// before it: a read the store's failure or ambiguous rows forced is no recovery, even where GitHub
// shows the merge.
func logReadEvidence(log *slog.Logger, storeErr error, rows int, pr PullRequestState, readErr error, head string) {
	switch {
	case storeErr != nil:
		log.Warn(mergeEvidenceLog, "evidence", "fallback", "reason", "store_error", "error", storeErr)
	case rows > 1:
		log.Info(mergeEvidenceLog, "evidence", "fallback", "reason", "ambiguous", "rows", rows)
	case readErr != nil:
		log.Info(mergeEvidenceLog, "evidence", "fallback", "reason", "read_failed")
	case pr.Merged && pr.Head == head:
		log.Info(mergeEvidenceLog, "evidence", "recovered")
	default:
		log.Info(mergeEvidenceLog, "evidence", "fallback", "reason", "no_merge_at_head")
	}
}

// groupRuns reads a group once per step, records every failed attempt before any
// outcome that uses it, and reuses exactly those causes to decide ended heads.
func (b *Bot) groupRuns(ctx context.Context, repo, group string, members []QueueEntry, state *outcomeState, reads map[string]groupRunRead) ([]GroupRun, error) {
	if group == "" {
		return nil, nil
	}
	read := b.readGroupRuns(ctx, repo, group, state, reads)
	if !read.listed {
		return read.runs, read.err
	}
	// A prior phase may have completed the metadata but exhausted its budget.
	// Retry cause work with the successful per-run/member reads still cached.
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

// cause is the cause of run's failure among members: FindCause over the run's failed-target files
// and each member's change, with whether a job of the run was cancelled beside the failures
// (Cause.Cancelled). Where the run has no file, or a failed job wrote none, the cause is unknown
// whatever the members changed, so their changes are not read.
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
	artifacts := failures.Files
	if err != nil || len(artifacts) == 0 || slices.ContainsFunc(artifacts, func(file []byte) bool { return file == nil }) {
		cause := FindCause(artifacts, nil)
		cause.Cancelled = failures.Cancelled
		return cause, err
	}
	changes := make([]MemberChange, 0, len(members))
	if len(members) == 0 {
		changes = append(changes, MemberChange{Truncated: true})
	}
	for _, m := range members {
		if m.Number == 0 || m.Head == "" {
			changes = append(changes, MemberChange{Number: m.Number, Truncated: true})
			break
		}
		head := headKey{m.Number, m.Head}
		cached, held := state.changes[head]
		if !held {
			cached.change, err = readOutcome(ctx, state, func(readCtx context.Context) (MemberChange, error) {
				return b.GitHub.Changes(readCtx, repo, m.Number, m.Head)
			})
		}
		if err != nil {
			cause := FindCause(artifacts, changes)
			cause.Cancelled = failures.Cancelled
			return cause, err
		}
		cached.usedAt = b.now()
		state.changes[head] = cached
		changes = append(changes, cached.change)
	}
	cause := FindCause(artifacts, changes)
	if !cause.Complete && cause.Unknown == "" {
		cause.Unknown = "the failed jobs do not explain their complete work"
	}
	cause.Cancelled = failures.Cancelled
	return cause, nil
}

// FailedConclusion is whether a run's conclusion is a failure that removes its merge group's pull
// requests from the queue: a conclusion of the fail class of the one table of conclusion classes
// (cievidence.Conclusion.Class). A run still going, cancelled, skipped, neutral or passed did not
// fail. The bot's outcomes and the shadow route's comparison read a run's failure by it alone.
func FailedConclusion(conclusion string) bool {
	return cievidence.Conclusion(conclusion).Class() == cievidence.ClassFail
}

// namingTest is the label of the first failed target of cause that number's change alone reaches.
func namingTest(cause Cause, number int) string {
	for _, t := range cause.Targets {
		if len(t.Members) == 1 && t.Members[0] == number {
			return t.Label
		}
	}
	return ""
}
