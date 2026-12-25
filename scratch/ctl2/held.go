package workflow

import "github.com/sjawhar/legion/daemon/internal/core"

// pullRequestEvent resumes an implementation its completion left held: the completion was taken
// while the record held no pull request it moves on (none, or one open at another head than its
// commit; a completion on a pull request closed without merging, or merged at another head, is
// refused, attestationOf), so only a pull request that reaches the completion's commit and applies
// it (appliesImplementation: open, or merged into any branch) moves the task on, and each one that
// comes to stand open at another head is told to the owner. A completion is held only while its
// pull request can still change: one that merges, into any branch, at another head ends the hold as
// the refusal the completion would have had then (endHold, LEGION 2026-12-18 16:29Z).
func pullRequestEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if !p.Own {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	st.s.PullRequest = p.PullRequest
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found || standing(s.Tasks[ti]) != Implementing {
		return st.s, nil
	}
	t := s.Tasks[ti]
	// A passed task whose own pull request merged to main stands as on main: its own pull request's
	// event moves nothing (LEGION 2026-12-17 22:52Z, INFRA-3570: no step changes such a task except to
	// close it).
	if onMainByOwnPullRequest(t) && stepsPassed(t) {
		return st.s, nil
	}
	row := rowAt(s.Rows, t.ID, rolePlace(t, Implementer), Implementer)
	if row.Commit == "" && row.Record == "" {
		return st.s, nil
	}
	pr := p.PullRequest
	switch {
	case row.Commit == pr.Head:
		if !s.Lingers && appliesImplementation(pr) {
			word, _ := handoffOf(Implementing)
			st.s.MovedAt = at
			entry, _ := entryRun(s.Runs, t.ID, row.Place, Implementer)
			ended, worked := endingOf(s, t, Implementing, row, entry)
			st.moveOn(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
		}
	case pr.State == PullRequestMerged:
		if !s.Lingers {
			word, _ := handoffOf(Implementing)
			entry, _ := entryRun(s.Runs, t.ID, row.Place, Implementer)
			_, worked := endingOf(s, t, Implementing, row, entry)
			st.endHold(ti, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session, Head: row.Commit,
				Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, mergedAtAnotherHeadWords(t.ID, row.Commit, pr), worked)
		}
	case p.Tells && pr.State == PullRequestOpen:
		st.tellPullRequestAtAnotherHead(t, row.Commit, pr)
	}
	return st.s, st.effects
}

// endHold is LEGION's ruling of 2026-12-18 16:29Z (INFRA-3570): the merge of the task at ti's pull
// request at another head than its held completion's commit ends the hold as the refusal that
// completion would have had then (reason, the words naming the merged head). The task, its wait
// cleared and its pass count raised, enters its place again moved back, carrying the held
// completion's report (carried), so the implementer's start is owed again with reason, and the
// held run worked ends failed, returned to that place.
func (st *stepping) endHold(ti int, carried Handoff, reason string, worked StepRecord) {
	t := st.s.Tasks[ti]
	t.Wait = ""
	t.Pass++
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.enter(t, true, carried, reason, Notice{})
	worked.Result, worked.ReturnedTo = ResultFailed, t.At
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
}

func (st *stepping) tellPullRequestAtAnotherHead(t Task, commit string, pr PullRequest) {
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticePullRequestMissing, Task: t.ID, Place: t.At,
		Why: pullRequestAtAnotherHeadWords(st.s.Issue, commit, pr, st.s.Implementer)}})
}

// letsImplementationMove is record.LetsImplementationMove: a pull request merged into another
// issue's branch is no merge of the issue.
func letsImplementationMove(pr PullRequest) bool {
	return (pr.State == PullRequestOpen || pr.State == PullRequestMerged) && !pr.MergedIntoIssueBase
}

// appliesImplementation says whether a completion at the head pr stands at applies: pr lets an
// implementation move, or it is merged, into any branch (LEGION's ruling of 2026-12-18 15:40Z: a
// pull request that can change no more holds no completion; one at its merged head applies, one at
// another head is refused, implementsOnSettledPullRequest).
func appliesImplementation(pr PullRequest) bool {
	return letsImplementationMove(pr) || pr.State == PullRequestMerged
}
