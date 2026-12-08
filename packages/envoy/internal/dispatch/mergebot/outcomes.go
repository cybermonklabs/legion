package mergebot

import (
	"context"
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
	// EndedBound is how long after a head left the queue the bot waits for its merge group's run
	// to complete: a head whose run still runs then is recorded left_other with that run.
	EndedBound = 6 * time.Hour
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
// that left the queue whose outcome is not decided yet, oldest first (ended), and each head decided,
// with when it was (decided): recorded, or decided to record none, as a cancelled run's is.
type outcomeState struct {
	read    QueueRead
	walked  bool
	ended   []endedHead
	decided map[headKey]time.Time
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
	for _, next := range reads {
		if state.walked {
			state.walk(next)
		}
		state.read, state.walked = next, true
	}
	// decided and their heads, one for one; a failed record puts the heads back to wait.
	var decided []Outcome
	var heads []endedHead
	causes := map[int64]Cause{}
	kept := state.ended[:0]
	for k, h := range state.ended {
		if k >= endsPerStep {
			kept = append(kept, h)
			continue
		}
		outcome, verdict, err := b.decideEnd(ctx, repo, h, now, causes)
		switch {
		case err != nil:
			log.Warn("dispatch: merge bot: decide how a head ended", "number", h.entry.Number, "head", h.entry.Head, "group", h.group, "error", err)
			kept = append(kept, h)
		case verdict == endWaits:
			kept = append(kept, h)
		case verdict == endRecordsNone:
			state.decided[headKey{h.entry.Number, h.entry.Head}] = now
		default:
			decided, heads = append(decided, outcome), append(heads, h)
		}
	}
	if waiting := len(state.ended) - endsPerStep; waiting > 0 {
		log.Info("dispatch: merge bot: ended heads wait for the next step", "waiting", waiting)
	}
	state.ended = kept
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

// decideEnd decides how head h of repo ended, from GitHub's pull request and the runs of the merge
// group it was last held in:
//
//   - It merged at that head: OutcomeLanded, when it merged, with the group's run that passed.
//   - Its group's runs include a failed one (failure, timed_out or startup_failure): it left on
//     that run, at the moment the run completed. The run's failed-target files and each member's
//     change name the cause (FindCause), and it is OutcomeLeftOwnFailure, with the failed test
//     that names it, only where the cause names it alone among the members of a failed target
//     (Cause.Verdict's leaving members); otherwise OutcomeLeftOther, with the run.
//   - A run still runs: it waits, until EndedBound after it left, when it is OutcomeLeftOther with
//     that run.
//   - Its group's runs were cancelled and none failed: it records none, since a cancelled run ends
//     no head of its own.
//   - Its group had no run, or only runs that passed: OutcomeLeftOther, when the queue read found
//     it gone; a head removed from the queue, or pushed, before its group ran or after it passed.
//
// causes holds the cause of each failed run the step has read, by run, so the members of one run
// are read once.
func (b *Bot) decideEnd(ctx context.Context, repo string, h endedHead, now time.Time, causes map[int64]Cause) (Outcome, endVerdict, error) {
	outcome := Outcome{Repo: repo, Number: h.entry.Number, Head: h.entry.Head, GroupSHA: h.group, At: h.gone}
	pr, err := b.GitHub.PullRequest(ctx, repo, h.entry.Number)
	if err != nil {
		return Outcome{}, endWaits, err
	}
	var runs []GroupRun
	if h.group != "" {
		if runs, err = b.GitHub.MergeGroupRuns(ctx, repo, h.group); err != nil {
			return Outcome{}, endWaits, err
		}
	}
	if pr.Merged && pr.Head == h.entry.Head {
		outcome.Kind = OutcomeLanded
		if !pr.MergedAt.IsZero() {
			outcome.At = pr.MergedAt.UTC()
		}
		if run, passed := newestRun(runs, func(r GroupRun) bool { return r.Completed && r.Conclusion == runSuccess }); passed {
			outcome.Run = run.ID
		}
		return outcome, endRecords, nil
	}
	if run, failed := newestRun(runs, func(r GroupRun) bool { return r.Completed && failedConclusion(r.Conclusion) }); failed {
		outcome.Kind, outcome.Run = OutcomeLeftOther, run.ID
		if !run.CompletedAt.IsZero() {
			outcome.At = run.CompletedAt.UTC()
		}
		cause, read := causes[run.ID]
		if !read {
			if cause, err = b.cause(ctx, repo, run, h.members); err != nil {
				return Outcome{}, endWaits, err
			}
			causes[run.ID] = cause
		}
		if _, leaving := cause.Verdict(); slices.Contains(leaving, h.entry.Number) {
			outcome.Kind, outcome.Test = OutcomeLeftOwnFailure, namingTest(cause, h.entry.Number)
		}
		return outcome, endRecords, nil
	}
	if run, running := newestRun(runs, func(r GroupRun) bool { return !r.Completed }); running {
		if now.Sub(h.gone) < EndedBound {
			return Outcome{}, endWaits, nil
		}
		outcome.Kind, outcome.Run = OutcomeLeftOther, run.ID
		b.log().Warn("dispatch: merge bot: a head's merge group run still runs past the bound; recorded as left for another reason", "repo", repo,
			"number", h.entry.Number, "head", h.entry.Head, "run", run.ID, "bound", EndedBound)
		return outcome, endRecords, nil
	}
	if _, cancelled := newestRun(runs, func(r GroupRun) bool { return r.Conclusion == runCancelled }); cancelled {
		return Outcome{}, endRecordsNone, nil
	}
	outcome.Kind = OutcomeLeftOther
	if run, passed := newestRun(runs, func(r GroupRun) bool { return r.Conclusion == runSuccess }); passed {
		outcome.Run = run.ID
	}
	return outcome, endRecords, nil
}

// cause is the cause of run's failure among members: FindCause over the run's failed-target files
// and each member's change, with whether a job of the run was cancelled beside the failures
// (Cause.Cancelled). Where the run has no file, or a failed job wrote none, the cause is unknown
// whatever the members changed, so their changes are not read.
func (b *Bot) cause(ctx context.Context, repo string, run GroupRun, members []QueueEntry) (Cause, error) {
	failures, err := b.GitHub.FailedTargets(ctx, repo, run)
	if err != nil {
		return Cause{}, err
	}
	artifacts := failures.Files
	if len(artifacts) == 0 || slices.ContainsFunc(artifacts, func(file []byte) bool { return file == nil }) {
		cause := FindCause(artifacts, nil)
		cause.Cancelled = failures.Cancelled
		return cause, nil
	}
	changes := make([]MemberChange, 0, len(members))
	for _, m := range members {
		change, err := b.GitHub.Changes(ctx, repo, m.Number, m.Head)
		if err != nil {
			return Cause{}, err
		}
		changes = append(changes, change)
	}
	cause := FindCause(artifacts, changes)
	cause.Cancelled = failures.Cancelled
	return cause, nil
}

// failedConclusion is whether a run's conclusion is a failure that removes its merge group's pull
// requests from the queue.
func failedConclusion(conclusion string) bool {
	return conclusion == runFailure || conclusion == runTimedOut || conclusion == runStartupFailure
}

// newestRun is the run of runs with the highest id that keep holds, and whether one does.
func newestRun(runs []GroupRun, keep func(GroupRun) bool) (GroupRun, bool) {
	var newest GroupRun
	found := false
	for _, r := range runs {
		if keep(r) && (!found || r.ID > newest.ID) {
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
