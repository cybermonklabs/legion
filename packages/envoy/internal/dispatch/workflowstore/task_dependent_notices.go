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
	Receipt          string
	Change           string
	Check            string
	// Fix is the CI fix attempt that a failed CI job of the input started, when the change is one.
	Fix string
}

// MissingRepositoryRoleAttestations returns work left without a checker by a resolved repository role.
// The daemon records the kind on repository launches rather than built-in or inline roles.
func (w *TaskWorkflow) MissingRepositoryRoleAttestations(attempt *TaskAttempt, kind string) []string {
	if kind == "" || !w.Open || !w.Plan.TaskForm() || w.Plan.Group == "owner-alone" {
		return nil
	}
	selected := w.Plan.TaskByKey(attempt.TaskKey)
	_, generated := generatedTaskOf(attempt.TaskKey)
	if selected == nil || selected.Role != attempt.Definition.Role || selected.RolePrompt != nil || generated {
		return nil
	}
	resolved := selected.WithLaunchRoleType(kind)
	if !w.NeedsIndependentPass(resolved) && (resolved.Checking() || len(resolved.Attests) == 0) {
		return nil
	}

	plan := w.MergePlan()
	attested := make(map[string]bool)
	for i, checker := range plan.Tasks {
		key := checker.TaskKey()
		slot := w.Slot(key)
		if slot == nil || slot.Cancelled || checker.ChildIssue != "" {
			continue
		}
		if key == resolved.TaskKey() {
			checker = resolved
		} else if prior := w.TaskResultAttempt(slot); prior != nil && prior.Report == nil {
			if launch := prior.LatestLaunch(); launch != nil && launch.Retired {
				checker = w.Plan.Tasks[i]
			}
		}
		if checker.Role == RoleAcceptance || !checker.Checking() {
			continue
		}
		for _, id := range checker.Attests {
			attested[id] = true
		}
	}

	var missing []string
	for _, work := range plan.Tasks {
		if work.TaskKey() == resolved.TaskKey() {
			work = resolved
		} else if resolved.Checking() || !slices.Contains(resolved.Attests, work.ID) {
			continue
		}
		slot := w.Slot(work.TaskKey())
		if slot != nil && !slot.Cancelled && work.ChildIssue == "" && w.NeedsIndependentPass(work) && !attested[work.ID] {
			missing = append(missing, work.ID)
		}
	}
	return missing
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
	fix     string
}

type TaskNoticeBasis struct {
	attempts map[string]taskNoticeAttempt
	attested map[taskNoticeRevision]bool
	failing  map[string]bool
	ci       map[taskNoticeCIFailure]bool
	defects  map[TaskDefect]bool
}

func (w *TaskWorkflow) TaskNoticeBasis() TaskNoticeBasis {
	basis := TaskNoticeBasis{
		attempts: make(map[string]taskNoticeAttempt, len(w.Attempts)),
		attested: make(map[taskNoticeRevision]bool),
		failing:  make(map[string]bool),
		ci:       make(map[taskNoticeCIFailure]bool, len(w.CIFailures)),
		defects:  make(map[TaskDefect]bool, len(w.Defects)),
	}
	for _, defect := range w.Defects {
		basis.defects[defect] = true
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

// NewDefects returns the defects recorded after before was read, in the workflow's order.
func (w *TaskWorkflow) NewDefects(before TaskNoticeBasis) []TaskDefect {
	var added []TaskDefect
	for _, defect := range w.Defects {
		if !before.defects[defect] {
			added = append(added, defect)
		}
	}
	return added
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
					InputTask: change.input.Task, InputAttempt: change.input.ID, Revision: change.commit,
					Receipt: change.receipt, Change: change.change, Check: change.check, Fix: change.fix,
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
		targets, valid := w.reportFailureTargets(a)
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
		changes = append(changes, taskNoticeChange{input: input, commit: failure.Head, receipt: input.Report.ID, change: "failed", check: failure.Check, fix: failure.Fix})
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

// ActiveCIFixTargets returns the running repairs already holding the exact accepted finding. The
// checks decide a tester's report, but a tester that states a failure still sends its finding to
// the fix, whatever the checks decide and before they decide.
func (w *TaskWorkflow) ActiveCIFixTargets(attempt, receipt string) []*TaskAttempt {
	a := w.Attempt(attempt)
	if a == nil || a.Report == nil || a.Report.ID != receipt {
		return nil
	}
	stated := w.AttemptTask(a).Testing() && a.Report.Verdict == "fail"
	if w.byAttempt[a.ID].decision != report.TaskFail && !stated {
		return nil
	}
	targets, valid := w.reportFailureTargets(a)
	if !valid {
		return nil
	}
	var fixes []*TaskAttempt
	for _, round := range w.FailureRounds {
		if !slices.Contains(round.Members, attempt) || !slices.Contains(round.Reports, receipt) && !stated {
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
