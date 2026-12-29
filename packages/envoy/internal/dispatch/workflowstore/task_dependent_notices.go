package workflowstore

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type TaskDependentNotice struct {
	Session          string
	DependentTask    string
	DependentAttempt string
	InputTask        string
	InputAttempt     string
	Revision         string
	Pulls            []report.ResultPullRequest
	Receipt          string
	Change           string
	Check            string
}

type taskNoticeAttempt struct {
	current   bool
	standing  bool
	delivered bool
	failed    bool
}

type taskNoticeRevision struct {
	key    string
	commit string
}

type taskNoticeCIFailure struct {
	source     string
	repository string
	head       string
	check      string
}

func ciFailureNoticeKey(f TaskCIFailure) taskNoticeCIFailure {
	return taskNoticeCIFailure{f.Source, f.Repository, f.Head, f.Check}
}

type taskNoticeChange struct {
	input   *TaskAttempt
	commit  string
	receipt string
	change  string
	check   string
}

type TaskNoticeBasis struct {
	attempts map[string]taskNoticeAttempt
	attested map[taskNoticeRevision]bool
	failing  map[string]bool
	ci       map[taskNoticeCIFailure]bool
}

func (w *TaskWorkflow) TaskNoticeBasis() TaskNoticeBasis {
	basis := TaskNoticeBasis{
		attempts: make(map[string]taskNoticeAttempt, len(w.Attempts)),
		attested: make(map[taskNoticeRevision]bool),
		failing:  make(map[string]bool),
		ci:       make(map[taskNoticeCIFailure]bool, len(w.CIFailures)),
	}
	for _, a := range w.Attempts {
		basis.attempts[a.ID] = taskNoticeAttempt{
			current: a.Current, standing: a.PassStands, delivered: a.Delivered, failed: w.byAttempt[a.ID].decision == report.TaskFail,
		}
	}
	for _, round := range w.FailureRounds {
		for _, failed := range round.Failed {
			basis.failing[failed] = true
		}
	}
	for _, failure := range w.CIFailures {
		basis.ci[ciFailureNoticeKey(failure)] = true
	}
	for _, change := range w.taskAttestations(basis.failing) {
		basis.attested[taskNoticeRevision{change.input.TaskKey, change.commit}] = true
	}
	return basis
}

// RevisionPulls returns each pull request that a text with the attempt's revision tells of. One commit can stand in
// several pull requests, also of different repositories, and names all of them.
func (w *TaskWorkflow) RevisionPulls(attempt *TaskAttempt, revision string) []report.ResultPullRequest {
	var pulls []report.ResultPullRequest
	add := func(repository string, number int) {
		pull := report.ResultPullRequest{Repository: strings.ToLower(repository), Number: number}
		if !slices.Contains(pulls, pull) {
			pulls = append(pulls, pull)
		}
	}
	if own := ResultPullRequest(attempt); own != nil {
		add(own.Repository, own.Number)
	}
	for pull := range w.pullObservations() {
		if pull.Head == revision {
			add(pull.Repository, pull.Number)
		}
	}
	for i := range w.Checks {
		set := &w.Checks[i]
		if set.Head != revision {
			continue
		}
		facts := w.checkFacts(set)
		if facts.pullChecks != nil {
			for _, scope := range facts.pullChecks.Pulls {
				add(scope.Repository, scope.Number)
			}
			continue
		}
		for _, number := range facts.pullRequests {
			add(set.Repository, number)
		}
	}
	return pulls
}

func (w *TaskWorkflow) DependentNotices(before TaskNoticeBasis) []TaskDependentNotice {
	changes := w.taskNoticeChanges(before)
	if len(changes) == 0 {
		return nil
	}
	children := make(map[string][]*TaskAttempt)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		for _, input := range a.Inputs {
			children[input.Attempt] = append(children[input.Attempt], a)
		}
	}
	var notices []TaskDependentNotice
	for _, change := range changes {
		pulls := w.RevisionPulls(change.input, change.commit)
		pending := []string{change.input.ID}
		if change.change == "was attested" {
			// Running tasks keep their old attempt edges when the same input is attested again.
			for _, a := range w.Attempts {
				if a.TaskKey == change.input.TaskKey && a.ID != change.input.ID {
					pending = append(pending, a.ID)
				}
			}
		}
		seen := make(map[string]bool, len(pending))
		for _, id := range pending {
			seen[id] = true
		}
		for len(pending) != 0 {
			id := pending[0]
			pending = pending[1:]
			for _, a := range children[id] {
				if seen[a.ID] {
					continue
				}
				seen[a.ID] = true
				pending = append(pending, a.ID)
				launch := a.LatestLaunch()
				if !a.Current || a.Report != nil || launch == nil || launch.Retired || launch.Session == "" {
					continue
				}
				notices = append(notices, TaskDependentNotice{
					Session: launch.Session, DependentTask: a.Task, DependentAttempt: a.ID,
					InputTask: change.input.Task, InputAttempt: change.input.ID, Revision: change.commit, Pulls: pulls,
					Receipt: change.receipt, Change: change.change, Check: change.check,
				})
			}
		}
	}
	return notices
}

func (w *TaskWorkflow) taskNoticeChanges(before TaskNoticeBasis) []taskNoticeChange {
	var changes []taskNoticeChange
	failed := maps.Clone(before.failing)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		previous := before.attempts[a.ID]
		if !previous.current || previous.failed || w.byAttempt[a.ID].decision != report.TaskFail || a.Report == nil {
			continue
		}
		targets, valid := TaskFailureTargets(w, a, a.Report.FailedTasks)
		if !valid {
			continue
		}
		for _, id := range targets {
			input := w.Attempt(id)
			if failed[id] || input == nil || input.Report == nil || input.Delivered || !before.attempts[id].current {
				continue
			}
			failed[id] = true
			changes = append(changes, taskNoticeChange{input: input, commit: input.Report.Commit, receipt: a.Report.ID, change: "failed"})
		}
	}
	for _, failure := range w.CIFailures {
		input := w.Attempt(failure.Source)
		if before.ci[ciFailureNoticeKey(failure)] || failed[failure.Source] || input == nil || input.Report == nil || input.Delivered {
			continue
		}
		failed[input.ID] = true
		changes = append(changes, taskNoticeChange{input: input, commit: failure.Head, receipt: input.Report.ID, change: "failed", check: failure.Check})
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		previous := before.attempts[a.ID]
		if failed[a.ID] || !previous.standing || previous.delivered || a.Delivered || a.PassStands || a.Report == nil || !w.InputsCurrent(a) {
			continue
		}
		changes = append(changes, taskNoticeChange{input: a, commit: a.Report.Commit, receipt: a.Report.ID, change: "lost standing"})
	}
	attested := maps.Clone(before.attested)
	for _, change := range w.taskAttestations(failed) {
		key := taskNoticeRevision{change.input.TaskKey, change.commit}
		if !attested[key] {
			attested[key] = true
			changes = append(changes, change)
		}
	}
	return changes
}

func (w *TaskWorkflow) taskAttestations(failed map[string]bool) []taskNoticeChange {
	var attestations []taskNoticeChange
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.Definition.Role == "acceptance" || !a.PassStands || a.Report == nil {
			continue
		}
		for _, edge := range a.Inputs {
			input := w.Attempt(edge.Attempt)
			if !edge.Attests || failed[edge.Attempt] || input == nil || input.Report == nil || input.Report.Commit == "" ||
				!slices.Contains(a.Independent, input.TaskKey) {
				continue
			}
			attestations = append(attestations, taskNoticeChange{input: input, commit: input.Report.Commit, receipt: a.Report.ID, change: "was attested"})
		}
	}
	return attestations
}

// UnresolvedCIFixFailures returns the current failed jobs an unchanged fix did
// not resolve. A different candidate or a superseded check does not qualify.
func (w *TaskWorkflow) UnresolvedCIFixFailures(run, receipt string) []TaskCIFailure {
	fix := w.Attempt(run)
	if !w.Open || fix == nil || !fix.Current || fix.FixCheck == "" || fix.Report == nil ||
		fix.Report.ID != receipt || fix.Report.Commit == "" || fix.Decision != "pass" {
		return nil
	}
	var unresolved []TaskCIFailure
	for _, failure := range w.CIFailures {
		if failure.Fix != run || failure.Head != fix.Report.Commit {
			continue
		}
		source := w.Attempt(failure.Source)
		if source == nil || source.ID != fix.Previous || source.TaskKey != fix.TaskKey {
			continue
		}
		pull := w.ReportedPull(source)
		if pull == nil || pull.State != "open" || pull.Head != failure.Head ||
			!strings.EqualFold(pull.Repository, failure.Repository) {
			continue
		}
		set, ids, known := w.producerCIChecks(pull)
		if !known || ids != nil && !slices.Contains(ids, failure.Check) {
			continue
		}
		if slices.ContainsFunc(set.Checks, func(check TaskCheck) bool {
			return check.ID == failure.Check && failedTaskCI(check)
		}) {
			unresolved = append(unresolved, failure)
		}
	}
	return unresolved
}

// ActiveCIFixTargets returns the running repairs already holding the exact accepted finding.
func (w *TaskWorkflow) ActiveCIFixTargets(attempt, receipt string) []*TaskAttempt {
	a := w.Attempt(attempt)
	if a == nil || a.Report == nil || a.Report.ID != receipt || w.byAttempt[a.ID].decision != report.TaskFail {
		return nil
	}
	targets, valid := TaskFailureTargets(w, a, a.Report.FailedTasks)
	if !valid {
		return nil
	}
	var fixes []*TaskAttempt
	for _, round := range w.FailureRounds {
		if !slices.Contains(round.Members, attempt) || !slices.Contains(round.Reports, receipt) {
			continue
		}
		for _, failure := range w.CIFailures {
			if failure.Round != round.ID || !slices.Contains(targets, failure.Source) ||
				!slices.Contains(round.Failed, failure.Source) || !slices.Contains(round.Members, failure.Fix) ||
				slices.Contains(round.Released, failure.Fix) {
				continue
			}
			fix := w.Attempt(failure.Fix)
			if fix == nil || !fix.Current || fix.FixCheck == "" || fix.Report != nil || slices.Contains(fixes, fix) {
				continue
			}
			launch := fix.LatestLaunch()
			if launch != nil && launch.Session != "" && !launch.Retired && launch.EndedAt == nil && launch.Placement != nil {
				fixes = append(fixes, fix)
			}
		}
	}
	return fixes
}
