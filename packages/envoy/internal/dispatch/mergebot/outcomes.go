package mergebot

import (
	"context"
	"maps"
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
	// endsPerStep is the most ended heads one step decides, each a few reads of GitHub; the others
	// wait for the next step, oldest first.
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
// that left the queue whose outcome is not decided yet, oldest first (ended), and each
// recorded head with when it was recorded (decided). A cancelled run records no outcome
// and cannot suppress a later outcome after that head enters the queue again.
type outcomeState struct {
	read    QueueRead
	walked  bool
	ended   []endedHead
	decided map[headKey]time.Time
	groups  map[string]watchedGroup
	causes  map[runKey]Cause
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
	runs []GroupRun
	err  error
}

// endedHead is a pull-request head that a queue read held and the next read did not: its entry,
// the head commit of the merge group the read held it in ("" for none), the entries whose changes
// that group's commit holds (members: every entry of the read up to and including that group,
// since GitHub builds each merge group on those ahead of it), and the start of the first read that
// did not hold it (gone).
type endedHead struct {
	entry   QueueEntry
	group   string
	members []QueueEntry
	gone    time.Time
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
	}
	for _, next := range reads {
		if state.walked {
			state.walk(next)
		}
		var members []QueueEntry
		for _, group := range next.Groups {
			members = append(members, group.Entries...)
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
	kept := state.ended[:0]
	for k, h := range state.ended {
		if k >= endsPerStep {
			kept = append(kept, h)
			continue
		}
		outcome, verdict, err := b.decideEnd(ctx, repo, h, state, runs)
		switch {
		case err != nil:
			log.Warn("dispatch: merge bot: decide how a head ended", "number", h.entry.Number, "head", h.entry.Head, "group", h.group, "error", err)
			kept = append(kept, h)
		case verdict == endWaits:
			kept = append(kept, h)
		case verdict == endRecords:
			decided, heads = append(decided, outcome), append(heads, h)
		}
	}
	if waiting := len(state.ended) - endsPerStep; waiting > 0 {
		log.Info("dispatch: merge bot: ended heads wait for the next step", "waiting", waiting)
	}
	state.ended = kept
	// Runs can fail while their members remain queued, or in a group replaced by
	// another group before any head ends. Those runs still need a cause record.
	for _, group := range slices.Sorted(maps.Keys(state.groups)) {
		watched := state.groups[group]
		if _, err := b.groupRuns(ctx, repo, group, watched.members, state, runs); err != nil {
			log.Warn("dispatch: merge bot: record the group's failed runs", "group", group, "error", err)
			continue
		}
		active := slices.ContainsFunc(state.read.Groups, func(g QueueGroup) bool { return g.GroupSHA == group })
		read := runs[group]
		if !active && (now.Sub(watched.seen) > OutcomeReach ||
			len(read.runs) > 0 && !slices.ContainsFunc(read.runs, func(r GroupRun) bool { return !r.Completed })) {
			delete(state.groups, group)
			for _, run := range read.runs {
				delete(state.causes, runKey{run.ID, max(run.Attempt, 1)})
			}
		}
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

// walk keeps each named head the state's last read held and next does not, with the merge group
// it was held in and that group's members, and drops each kept head next holds again.
func (s *outcomeState) walk(next QueueRead) {
	held := map[headKey]bool{}
	for _, g := range next.Groups {
		for _, e := range g.Entries {
			held[headKey{e.Number, e.Head}] = true
		}
	}
	s.ended = slices.DeleteFunc(s.ended, func(h endedHead) bool { return held[headKey{h.entry.Number, h.entry.Head}] })
	var members []QueueEntry
	for _, g := range s.read.Groups {
		for _, e := range g.Entries {
			if e.Number != 0 && e.Head != "" {
				members = append(members, e)
			}
		}
		ahead := slices.Clone(members)
		for _, e := range g.Entries {
			key := headKey{e.Number, e.Head}
			if e.Number == 0 || e.Head == "" || held[key] {
				continue
			}
			if _, done := s.decided[key]; done || slices.ContainsFunc(s.ended, func(h endedHead) bool { return h.entry.Number == e.Number && h.entry.Head == e.Head }) {
				continue
			}
			s.ended = append(s.ended, endedHead{entry: e, group: g.GroupSHA, members: ahead, gone: next.ReadAt})
		}
	}
}

// endVerdict is what decideEnd decided of an ended head: record its outcome, wait for its merge
// group's run, or record none.
type endVerdict int

const (
	endRecords endVerdict = iota
	endWaits
	endRecordsNone
)

// decideEnd uses only the newest required-CI run and its newest attempt. An active
// run waits; cancellation records none. A removal without a run is left_other at
// the queue read that observed it gone. A merge at the tested head is conclusive.
func (b *Bot) decideEnd(ctx context.Context, repo string, h endedHead, state *outcomeState, reads map[string]groupRunRead) (Outcome, endVerdict, error) {
	outcome := Outcome{Repo: repo, Number: h.entry.Number, Head: h.entry.Head, GroupSHA: h.group, At: h.gone}
	pr, err := b.GitHub.PullRequest(ctx, repo, h.entry.Number)
	if err != nil {
		return Outcome{}, endWaits, err
	}
	runs, err := b.groupRuns(ctx, repo, h.group, h.members, state, reads)
	if err != nil {
		return Outcome{}, endWaits, err
	}
	run, found := newestRun(runs)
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
	if !run.Completed {
		return Outcome{}, endWaits, nil
	}
	if failedConclusion(run.Conclusion) {
		outcome.Kind, outcome.Run = OutcomeLeftOther, run.ID
		if !run.CompletedAt.IsZero() {
			outcome.At = run.CompletedAt.UTC()
		}
		cause := state.causes[runKey{run.ID, max(run.Attempt, 1)}]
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
	if read, held := reads[group]; held {
		return read.runs, read.err
	}
	runs, err := b.GitHub.MergeGroupRuns(ctx, repo, group)
	if err == nil {
		for _, run := range runs {
			if !run.Completed || !failedConclusion(run.Conclusion) {
				continue
			}
			key := runKey{run.ID, max(run.Attempt, 1)}
			cause, held := state.causes[key]
			if held {
				continue
			}
			cause, err = b.cause(ctx, repo, run, members)
			if err != nil {
				if ctx.Err() != nil || b.now().Before(run.CompletedAt.Add(OutcomeReach)) {
					break
				}
				cause.Unknown = "a cause read still failed when the recovery reach ended"
				cause.Complete = false
				err = nil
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
			if _, err = b.Store.RecordRunCause(ctx, record); err != nil {
				break
			}
			if cause.Unknown != "" {
				b.log().Warn("dispatch: merge bot: a failed run's cause is unknown", "repo", repo,
					"run", run.ID, "attempt", key.attempt, "reason", cause.Unknown)
			}
			state.causes[key] = cause
		}
	}
	reads[group] = groupRunRead{runs: runs, err: err}
	return runs, err
}

// cause is the cause of run's failure among members: FindCause over the run's failed-target files
// and each member's change, with whether a job of the run was cancelled beside the failures
// (Cause.Cancelled). Where the run has no file, or a failed job wrote none, the cause is unknown
// whatever the members changed, so their changes are not read.
func (b *Bot) cause(ctx context.Context, repo string, run GroupRun, members []QueueEntry) (Cause, error) {
	failures, err := b.GitHub.FailedTargets(ctx, repo, run)
	if err != nil {
		cause := FindCause(failures.Files, nil)
		cause.Cancelled = failures.Cancelled
		return cause, err
	}
	artifacts := failures.Files
	if len(artifacts) == 0 || slices.ContainsFunc(artifacts, func(file []byte) bool { return file == nil }) {
		cause := FindCause(artifacts, nil)
		cause.Cancelled = failures.Cancelled
		return cause, nil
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
		change, err := b.GitHub.Changes(ctx, repo, m.Number, m.Head)
		if err != nil {
			cause := FindCause(artifacts, changes)
			cause.Cancelled = failures.Cancelled
			return cause, err
		}
		changes = append(changes, change)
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

// newestRun is the highest run id, then its newest attempt, regardless of status.
func newestRun(runs []GroupRun) (GroupRun, bool) {
	var newest GroupRun
	found := false
	for _, r := range runs {
		if !found || r.ID > newest.ID || r.ID == newest.ID && r.Attempt > newest.Attempt {
			newest, found = r, true
		}
	}
	return newest, found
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
