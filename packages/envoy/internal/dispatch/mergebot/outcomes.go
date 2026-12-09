package mergebot

import (
	"context"
	"errors"
	"slices"
	"time"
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

// The conclusions of a merge group's run the bot reads.
const (
	runSuccess        = "success"
	runFailure        = "failure"
	runTimedOut       = "timed_out"
	runStartupFailure = "startup_failure"
	runCancelled      = "cancelled"
)

// outcomeState is what one repository's outcome step has walked: the last queue read (read, its
// ReadAt the moment the next walk goes on from), whether it has walked one yet (walked), the heads
// that left or could have left the queue whose outcome is not decided yet (ended),
// and each recorded head with when it was recorded (decided). An incomplete read
// never proves absence. Cancellation and an unobserved end past the recovery
// reach record no outcome and cannot suppress a later observed end at that head.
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
	state.budget = outcomeReadBudget{left: OutcomeReadsPerStep}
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
		outcome, verdict, err := b.decideEnd(ctx, repo, h, state, runs)
		switch {
		case errors.Is(err, errOutcomeReadBudget):
			retry = append(retry, h)
		case err != nil:
			log.Warn("dispatch: merge bot: decide how a head ended", "number", h.entry.Number, "head", h.entry.Head, "group", h.group, "error", err)
			retry = append(retry, h)
		case verdict == endWaits:
			retry = append(retry, h)
		case verdict == endRecords:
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
	s.ended = slices.DeleteFunc(s.ended, func(h endedHead) bool { return held[headKey{h.entry.Number, h.entry.Head}] })
	if complete {
		for i := range s.ended {
			if s.ended[i].unobserved {
				s.ended[i].unobserved = false
				s.ended[i].gone = next.ReadAt
			}
		}
	}
	cumulative := CumulativeMembers(s.read.Groups)
	for i, g := range s.read.Groups {
		// Unknown entries cannot get their own outcome, but their unread changes
		// remain part of every named head's tested group and prevent false blame.
		ahead := slices.Clone(cumulative[i])
		for _, e := range g.Entries {
			key := headKey{e.Number, e.Head}
			if e.Number == 0 || e.Head == "" || held[key] {
				continue
			}
			if _, done := s.decided[key]; done || slices.ContainsFunc(s.ended, func(h endedHead) bool { return h.entry.Number == e.Number && h.entry.Head == e.Head }) {
				continue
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

// decideEnd binds an observed departure to the one required-CI run that has a
// concluded attempt at its group commit, using that run's earliest concluded
// attempt. Later attempts cannot erase or replace it. A proved removal with
// no unique ending run is left_other at gone-at, without an invented cause.
func (b *Bot) decideEnd(ctx context.Context, repo string, h endedHead, state *outcomeState, reads map[string]groupRunRead) (Outcome, endVerdict, error) {
	outcome := Outcome{Repo: repo, Number: h.entry.Number, Head: h.entry.Head, GroupSHA: h.group, At: h.gone}
	pr, err := readOutcome(ctx, state, func(readCtx context.Context) (PullRequestState, error) {
		return b.GitHub.PullRequest(readCtx, repo, h.entry.Number)
	})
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
	runs, err := b.groupRuns(ctx, repo, h.group, h.members, state, reads)
	if err != nil && !reads[h.group].listed {
		return Outcome{}, endWaits, err
	}
	run, found := departureRun(runs)
	if pr.Merged && pr.Head == h.entry.Head {
		outcome.Kind = OutcomeLanded
		if !pr.MergedAt.IsZero() {
			outcome.At = pr.MergedAt.UTC()
		}
		if found && run.Completed && run.Conclusion == runSuccess {
			outcome.Run = run.ID
		}
		return outcome, endRecords, nil
	}
	if !found {
		outcome.Kind = OutcomeLeftOther
		return outcome, endRecords, nil
	}
	if run.Conclusion == runCancelled {
		return Outcome{}, endRecordsNone, nil
	}
	if failedConclusion(run.Conclusion) {
		outcome.Kind, outcome.Run = OutcomeLeftOther, run.ID
		if !run.CompletedAt.IsZero() {
			outcome.At = run.CompletedAt.UTC()
		}
		cause, held := state.causes[runKey{run.ID, max(run.Attempt, 1)}]
		if !held {
			return Outcome{}, endWaits, err
		}
		if _, leaving := cause.Verdict(); slices.Contains(leaving, h.entry.Number) {
			outcome.Kind, outcome.Test = OutcomeLeftOwnFailure, namingTest(cause, h.entry.Number)
		}
		return outcome, endRecords, nil
	}
	outcome.Kind, outcome.Run = OutcomeLeftOther, run.ID
	return outcome, endRecords, nil
}

// groupRuns reads a group once per step, records every failed attempt before any
// outcome that uses it, and reuses exactly those causes to decide ended heads.
func (b *Bot) groupRuns(ctx context.Context, repo, group string, members []QueueEntry, state *outcomeState, reads map[string]groupRunRead) ([]GroupRun, error) {
	if group == "" {
		return nil, nil
	}
	read, held := reads[group]
	if held && !errors.Is(read.err, errOutcomeReadBudget) {
		return read.runs, read.err
	}
	if !read.listed {
		read.runs, read.err = readOutcome(ctx, state, func(readCtx context.Context) ([]GroupRun, error) {
			return b.GitHub.MergeGroupRuns(readCtx, repo, group)
		})
		read.listed = read.err == nil
		// Read original attempts before their reruns, so a later attempt cannot
		// consume the whole budget before the departure's cause can progress.
		slices.SortFunc(read.runs, func(a, b GroupRun) int {
			if a.ID < b.ID {
				return -1
			}
			if a.ID > b.ID {
				return 1
			}
			if a.Attempt < b.Attempt {
				return -1
			}
			if a.Attempt > b.Attempt {
				return 1
			}
			return 0
		})
	}
	if !read.listed {
		reads[group] = read
		return read.runs, read.err
	}
	read.err = nil
	for _, run := range read.runs {
		if !run.Completed || !failedConclusion(run.Conclusion) {
			continue
		}
		key := runKey{run.ID, max(run.Attempt, 1)}
		if _, held := state.causes[key]; held {
			continue
		}
		cause, err := b.cause(ctx, repo, run, members, state)
		if err != nil {
			if errors.Is(err, errOutcomeReadBudget) {
				if read.err == nil {
					read.err = err
				}
				break
			}
			if ctx.Err() != nil || b.now().Before(run.CompletedAt.Add(OutcomeReach)) {
				if read.err == nil {
					read.err = err
				}
				continue
			}
			cause.Unknown = "a cause read still failed when the recovery reach ended"
			cause.Complete = false
		}
		verdict, named := cause.Verdict()
		record := RunCause{Repo: repo, Run: run.ID, Attempt: key.attempt, GroupSHA: group,
			At: run.CompletedAt, Verdict: string(verdict), Named: named, Cancelled: cause.Cancelled}
		if cause.Unknown != "" {
			record.Verdict, record.Named = "unknown", nil
		}
		for _, target := range cause.Targets {
			record.Tests = append(record.Tests, target.Label)
			if record.Verdict == string(CauseSplits) {
				record.Named = append(record.Named, target.Members...)
			}
		}
		slices.Sort(record.Named)
		record.Named = slices.Compact(record.Named)
		slices.Sort(record.Tests)
		record.Tests = slices.Compact(record.Tests)
		if _, err := b.Store.RecordRunCause(ctx, record); err != nil {
			if read.err == nil {
				read.err = err
			}
			continue
		}
		if cause.Unknown != "" {
			b.log().Warn("dispatch: merge bot: a failed run's cause is unknown", "repo", repo,
				"run", run.ID, "attempt", key.attempt, "reason", cause.Unknown)
		}
		state.causes[key] = cause
		// The final, small cause replaces the possibly large artifact payload.
		delete(state.failures, key)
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

// failedConclusion is whether a run's conclusion is a failure that removes its merge group's pull
// requests from the queue.
func failedConclusion(conclusion string) bool {
	return conclusion == runFailure || conclusion == runTimedOut || conclusion == runStartupFailure
}

// departureRun uses GitHub's own run/attempt order, never comparing its clock
// with the database's queue-read clock. A conclusion does not require a known
// completion time. Multiple concluded run ids cannot identify which run ended
// the entry, so only a single run id supplies an ending attempt.
func departureRun(runs []GroupRun) (GroupRun, bool) {
	var first GroupRun
	found := false
	for _, run := range runs {
		if !run.Completed || run.Conclusion == "" {
			continue
		}
		if found && run.ID != first.ID {
			return GroupRun{}, false
		}
		if !found || max(1, run.Attempt) < max(1, first.Attempt) {
			first, found = run, true
		}
	}
	return first, found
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
