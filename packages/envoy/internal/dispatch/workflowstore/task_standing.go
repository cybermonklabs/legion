package workflowstore

import (
	"cmp"
	"context"
	"iter"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func (w *TaskWorkflow) InputsCurrent(a *TaskAttempt) bool {
	return w.inputsCurrent(a, false)
}

// ReportInputsCurrent checks the recorded inputs of a report against the last published scope
// during pull scope settlement. Task readiness still requires the current scope.
func (w *TaskWorkflow) ReportInputsCurrent(a *TaskAttempt) bool {
	return w.inputsCurrent(a, true)
}

func (w *TaskWorkflow) inputsCurrent(a *TaskAttempt, usePublishedScope bool) bool {
	if w.dependencies != nil && w.Plan.TaskByKey(a.TaskKey) != nil && !w.DependencyBasisCurrent(a) {
		return false
	}
	for _, edge := range a.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || !w.inputStillStands(input, usePublishedScope) || !w.inputsCurrent(input, usePublishedScope) {
			return false
		}
	}
	return true
}

func selectedAttempt(slot *TaskSlot, attempt *TaskAttempt) bool {
	return slot != nil && slot.Attempt == attempt.ID && !slot.Cancelled
}

func (w *TaskWorkflow) inputStillStands(input *TaskAttempt, usePublishedScope bool) bool {
	slot := w.Slot(input.TaskKey)
	fix := w.TaskResultAttempt(slot)
	if fix == nil || input.Report == nil {
		return false
	}
	if fix == input {
		if input.Delivered {
			return true
		}
		if w.byTaskKey[slot.Key].failedWhenClosed {
			return false
		}
		return input.Decision == report.TaskPass || usePublishedScope && w.testPassBeforeScopeSettlement(input)
	}
	if slot.ClosedAt != nil {
		return false
	}
	return w.reportedBefore(fix) == input && fix.FixCheck != "" && fix.Report != nil &&
		fix.Decision == report.TaskPass && input.Report.Commit != "" && input.Report.Commit == fix.Report.Commit
}

func (w *TaskWorkflow) testPassBeforeScopeSettlement(a *TaskAttempt) bool {
	if a.Decision != report.TaskWaiting || w.byAttempt[a.ID].decision != report.TaskPass ||
		a.CheckSerial == 0 || !w.testingInputsMatchPlan(a) {
		return false
	}
	launch := a.LatestLaunch()
	if launch == nil || launch.Placement == nil || uint64(launch.Number) != a.Report.Launch {
		return false
	}
	decision, serial, _ := w.testingDecision(a, launch.Placement, testedHead(a, launch.Placement), true)
	return decision == report.TaskPass && serial >= a.CheckSerial
}

// reportedBefore returns the nearest attempt before a, of a's task, that has a report, or the first
// attempt of another task on the way. It returns nil when no such attempt precedes a.
func (w *TaskWorkflow) reportedBefore(a *TaskAttempt) *TaskAttempt {
	for previous := range w.earlierAttempts(a) {
		if previous.Report != nil || previous.TaskKey != a.TaskKey {
			return previous
		}
	}
	return nil
}

// earlierAttempts yields the attempts that a follows through Previous, nearest first. An import
// can store attempts that name each other as their previous attempt, as it checks only that both
// are attempts of one task, so the walk ends at an attempt it has already passed.
func (w *TaskWorkflow) earlierAttempts(a *TaskAttempt) iter.Seq[*TaskAttempt] {
	return func(yield func(*TaskAttempt) bool) {
		passed := map[string]bool{a.ID: true}
		for previous := w.Attempt(a.Previous); previous != nil && !passed[previous.ID]; previous = w.Attempt(previous.Previous) {
			passed[previous.ID] = true
			if !yield(previous) {
				return
			}
		}
	}
}

func (w *TaskWorkflow) deriveAttempts() {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		slot := w.Slot(a.TaskKey)
		a.Current = selectedAttempt(slot, a) && slot.ClosedAt == nil
		pull := w.mergeDeliveryCandidate(a)
		_, generated := generatedTaskOf(a.TaskKey)
		a.Delivered = !generated && pull != nil && w.DeliveryMerge(pull) != "" &&
			(w.pullHoldsReport(pull, a.Report) || w.mergeInclusions[w.mergeInclusionOf(a, pull)]) && !w.JoinedDeliveryOwed(pull, a.Report)
	}
	w.holdJoinedDeliveries()
	for i := range w.Attempts {
		a := &w.Attempts[i]
		latest := a.LatestLaunch()
		state := w.byAttempt[a.ID]
		if state.protectedTestEvidence != nil &&
			(a.Report == nil || latest == nil || latest.Placement == nil || uint64(latest.Number) != a.Report.Launch) {
			a.Decision = report.TaskWaiting
			continue
		}
		if w.reviewCheckRunOwed(a) {
			a.Decision = report.TaskWaiting
			continue
		}
		if a.Report == nil || !w.TaskForAttempt(a).Testing() || state.decision != report.TaskPass {
			continue
		}
		if a.CheckSerial > 0 && !w.testingInputsMatchPlan(a) {
			a.Decision = report.TaskWaiting
			continue
		}
		if w.testingDecisionFinal(a) {
			continue
		}
		if latest != nil && latest.Placement != nil && uint64(latest.Number) == a.Report.Launch {
			decision, serial, _ := w.TestingDecision(a, latest.Placement, testedHead(a, latest.Placement))
			if decision == report.TaskPass && serial >= a.CheckSerial {
				continue
			}
			if w.protectedTestPassStands(a) {
				a.Decision = report.TaskPass
			} else {
				a.Decision = report.TaskWaiting
			}
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		a.Independent = a.Independent[:0]
		a.PassStands = w.attemptPassStands(a)
		if !a.PassStands {
			continue
		}
		for _, edge := range a.Inputs {
			if source := w.Attempt(edge.Attempt); edge.Attests && w.IndependentOf(a, source) {
				a.Independent = append(a.Independent, source.TaskKey)
			}
		}
	}
}

func (w *TaskWorkflow) mergeDeliveryCandidate(attempt *TaskAttempt) *TaskPull {
	pull := w.DeliveryPull(attempt)
	if pull != nil && (w.TaskForAttempt(attempt).ProducesWork() || legacyProtectedProducer(attempt, pull) ||
		pull.Protected && w.attesterOwnsOutput(attempt, pull) && w.attemptPassStands(attempt)) {
		return pull
	}
	return nil
}

func legacyProtectedProducer(attempt *TaskAttempt, pull *TaskPull) bool {
	if attempt.Report == nil || attempt.Report.PullRequest == nil ||
		pull == nil || !pull.Protected || pull.State != "merged" || pull.Merge == "" {
		return false
	}
	launch := reportingTaskLaunch(attempt)
	return launch != nil && launch.RoleType == "" && PlanTask(attempt.Definition).HasProducerRole()
}

func (w *TaskWorkflow) attemptPassStands(a *TaskAttempt) bool {
	slot := w.Slot(a.TaskKey)
	if w.TaskResultAttempt(slot) != a || w.byTaskKey[slot.Key].failedWhenClosed || a.Report == nil || a.Decision != report.TaskPass {
		return false
	}
	if _, merge, production := w.ProductionMerge(a); production {
		return merge != "" && merge == a.Report.Commit
	}
	return w.InputsCurrent(a) && !w.missingMergeCheckHead(a)
}

// TaskSourceRepository resolves the repository Dispatch requires for Take and launch.
func (w *TaskWorkflow) TaskSourceRepository(task PlanTask) string {
	if task.MergeOf != "" {
		if w.Plan == nil {
			return ""
		}
		source := w.Plan.taskByID(task.MergeOf)
		if source == nil {
			return ""
		}
		if attempt := w.TaskResultAttempt(w.Slot(source.TaskKey())); attempt != nil && attempt.Report != nil {
			if pull := ResultPullRequest(attempt); pull != nil {
				return pull.Repository
			}
			if launch := reportingTaskLaunch(attempt); launch != nil && launch.Placement != nil && launch.Placement.Repository != "" {
				return launch.Placement.Repository
			}
		}
		task = *source
	}
	if task.Check != nil {
		if delivery := report.CheckDelivery(w.dependencies[task.TaskKey()].inputs); delivery != nil {
			return delivery.Repository
		}
	}
	if task.Repository != "" {
		return task.Repository
	}
	if opening, _ := w.TaskOpeningPull(task); opening != nil {
		return opening.Repository
	}
	if w.Repository != nil {
		return *w.Repository
	}
	return ""
}

func (w *TaskWorkflow) taskBindsRepository(task PlanTask, repo string) bool {
	return strings.EqualFold(w.TaskSourceRepository(task), repo)
}

func (w *TaskWorkflow) deriveSelectedAttempts() {
	w.deriveAttempts()
	if w.dependencies != nil {
		for i := range w.Attempts {
			a := &w.Attempts[i]
			a.Delivered = a.Delivered || len(w.checkedPullDeliveryBasis(a)) > 0
		}
		for i := range w.Attempts {
			a := &w.Attempts[i]
			if task, generated := generatedTaskOf(a.TaskKey); generated && task.role == generatedProduction {
				a.PassStands = w.attemptPassStands(a)
			}
		}
	}
}

func (w *TaskWorkflow) deriveTaskSlots() {
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if w.deriveGeneratedTaskSlot(slot) {
			continue
		}
		if a := w.Attempt(slot.Attempt); a != nil {
			w.deriveHeldTaskSlot(slot, a)
		}
		if dependency, ok := w.dependencies[slot.Key]; ok {
			slot.DependencyInputs = slices.Clone(dependency.inputs)
			if dependency.delegated != nil {
				result := *dependency.delegated
				slot.DelegatedResult = &result
			}
		}
		if task := w.PlanTask(slot.ID); task != nil {
			// Only the selected slot may use the current plan role (ReadTaskRoles).
			if task.TaskKey() == slot.Key {
				slot.Role = task.Role
				if duty, merge := w.explicitMergeDuty(*task); merge {
					slot.Serves, slot.MergeOccurrence = new(duty.serves), new(duty.occurrence(w.Issue))
				}
			}
			slot.Ready = w.Open && slot.ClosedAt == nil && !slot.Cancelled && !slot.ReleaseRequired && w.ReadyToTake(slot, *task)
			if task.MergeOf != "" && (task.TaskKey() != slot.Key || slot.DeliveryReady != nil && *slot.DeliveryReady) {
				slot.Ready, slot.LaunchReady = false, false
			}
		}
	}
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.Definition.Role != "merger" && !GeneratedMerger(a.TaskKey) {
			continue
		}
		held := ""
		if work := w.HeldWork(a); work != nil {
			held = work.ID
		}
		a.HeldWork = &held
	}
}

func (w *TaskWorkflow) deriveHeldTaskSlot(slot *TaskSlot, held *TaskAttempt) {
	slot.TeamRun = held.TeamRun
	slot.LaunchReady = w.LaunchAllowed(held)
	slot.ReleaseRequired = w.RevokedByFold(held)
}

// applyNextChangeHold holds the next change while a task of the current change is unfinished. It runs
// after readSelectedDeliveryReadiness, since a task that merges on its own finishes at its delivery.
func (w *TaskWorkflow) applyNextChangeHold() {
	w.nextChangeHeld, w.nextChangeEarly = w.currentChangeUnfinished()
	for i := range w.Tasks {
		if slot := &w.Tasks[i]; w.heldForNextChange(slot) {
			slot.Ready, slot.LaunchReady = false, false
		}
	}
}

// currentChangeUnfinished reports whether a task of the current change is unfinished (R22: the next
// change does not start while any current task is unfinished, including a waiting task). The next
// change is the tasks that fix a defect recorded after delivery, and the tasks that attest or need an
// unfinished one of them, since those finish only after the fix; every other selected task is current.
// Closing a held task starts its release. The task still holds the next change until it has a result.
// A task that merges on its own finishes at its delivery, which DeliveryReady also gives work with no
// changes, and a delegated task at its child's verified close (R10).
// It also returns the next-change tasks that run while the change is held: the checks that an
// undelivered current merge waits for, with their next-change inputs, since that merge cannot finish
// before them.
func (w *TaskWorkflow) currentChangeUnfinished() (bool, map[string]bool) {
	next, open := make(map[string]bool), make(map[string]bool)
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if w.FixesDefect(slot) == "" {
			continue
		}
		next[slot.Key] = true
		if a := w.TaskResultAttempt(slot); !slot.Cancelled && (slot.ClosedAt == nil || slot.Attempt != "") && (a == nil || !a.PassStands && !a.Delivered) {
			open[slot.Key] = true
		}
	}
	for grew := len(open) > 0 && w.Plan != nil; grew; {
		grew = false
		for _, task := range w.Plan.Tasks {
			if open[task.TaskKey()] {
				continue
			}
			if slices.ContainsFunc(w.planTaskInputs(task), func(input PlanTask) bool { return open[input.TaskKey()] }) {
				next[task.TaskKey()], open[task.TaskKey()], grew = true, true, true
			}
		}
	}
	held := false
	var merging []PlanTask
	for i := range w.Tasks {
		slot := &w.Tasks[i]
		if slot.Cancelled || slot.ClosedAt != nil && slot.Attempt == "" || next[slot.Key] {
			continue
		}
		index, selected := w.bySlug[slot.ID]
		if !selected {
			continue
		}
		task := w.Plan.Tasks[index]
		if task.TaskKey() != slot.Key || task.Role == "retro" {
			continue
		}
		if task.MergeOf != "" {
			held = held || slot.DeliveryReady == nil || !*slot.DeliveryReady
			continue
		}
		if task.ChildIssue != "" {
			held = held || w.dependencies[task.TaskKey()].delegated == nil
			continue
		}
		a := w.TaskResultAttempt(slot)
		switch {
		case a != nil && (a.Delivered || slot.DeliveryReady != nil && *slot.DeliveryReady):
		case w.authoredFailureStands(a):
		case a == nil || !a.PassStands:
			held = true
		case w.EffectiveSeparatelyMerges(task):
			if merger := w.Plan.mergeOf(task); merger != nil {
				if named := w.Slot(merger.TaskKey()); named != nil && named.DeliveryReady != nil && *named.DeliveryReady {
					continue
				}
			}
			held, merging = true, append(merging, task)
		}
	}
	if !held {
		return false, nil
	}
	early := make(map[string]bool)
	var add func(PlanTask)
	add = func(task PlanTask) {
		if key := task.TaskKey(); next[key] && !early[key] {
			early[key] = true
			for _, input := range w.planTaskInputs(task) {
				add(input)
			}
		}
	}
	for _, task := range merging {
		for _, check := range w.MergePlanChecks(task) {
			add(check)
		}
	}
	return true, early
}

// planTaskInputs returns the tasks of this issue's plan that the task attests or needs.
func (w *TaskWorkflow) planTaskInputs(task PlanTask) []PlanTask {
	var inputs []PlanTask
	for _, id := range append(slices.Clone(task.Attests), taskNeeds(task)...) {
		if input := w.PlanTask(id); input != nil {
			inputs = append(inputs, *input)
		}
	}
	for _, need := range task.QualifiedNeeds {
		if input := w.Plan.TaskByKey(need.TaskKey); strings.EqualFold(need.Issue, w.Issue) && input != nil {
			inputs = append(inputs, *input)
		}
	}
	return inputs
}

// heldForNextChange reports whether the next-change hold stops the slot.
func (w *TaskWorkflow) heldForNextChange(slot *TaskSlot) bool {
	return w.nextChangeHeld && w.FixesDefect(slot) != "" && !w.nextChangeEarly[slot.Key]
}

func (w *TaskWorkflow) IndependentOf(check, contribution *TaskAttempt) bool {
	independent, _ := w.independentOf(check, contribution)
	return independent
}

func (w *TaskWorkflow) independentOf(check, contribution *TaskAttempt) (bool, *TaskAttempt) {
	if contribution == nil {
		return false, nil
	}
	launch := reportingTaskLaunch(check)
	if launch == nil || launch.Agent == "" {
		return false, check
	}
	contributors := w.MergeContributors(contribution)
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if a.Report == nil {
			continue
		}
		task, ambiguous := w.classifyAttempt(a)
		source := reportingTaskLaunch(a)
		if contributors[a.TaskKey] != nil && (task.ProducesWork() || w.attesterOwnsOutput(a, w.DeliveryPull(a))) {
			if source == nil || source.Agent == "" {
				return false, a
			}
			if w.sameTaskAuthor(a, source, check, launch) {
				return false, nil
			}
		}
		if ambiguous && a.ID != check.ID && source != nil && w.sameTaskAuthor(a, source, check, launch) &&
			contribution.Report != nil && a.Report.Commit == contribution.Report.Commit {
			if pull := w.ReportedPull(a); pull != nil && pull == w.ReportedPull(contribution) {
				return false, nil
			}
		}
	}
	return true, nil
}

func reportingTaskLaunch(attempt *TaskAttempt) *AttemptLaunch {
	if attempt.Report != nil {
		for i := range attempt.Launches {
			launch := &attempt.Launches[i]
			if uint64(launch.Number) == attempt.Report.Launch && launch.Session == attempt.Report.Session {
				return launch
			}
		}
	}
	return nil
}

// AuthoredCheckAgentIndependent compares the checker with the reporting launches of the delivery's contributors.
func (w *TaskWorkflow) AuthoredCheckAgentIndependent(check *TaskAttempt, session, agent string) bool {
	delivery := report.CheckDelivery(check.Definition.DependencyInputs)
	if delivery == nil || agent == "" {
		return false
	}
	source := w.Attempt(delivery.Attempt)
	if source == nil {
		return false
	}
	checker := &AttemptLaunch{Session: session, Agent: agent}
	for _, contribution := range w.MergeContributors(source) {
		launch := reportingTaskLaunch(contribution)
		if launch == nil || launch.Agent == "" || canonicalTaskAgent(launch.Agent) == canonicalTaskAgent(agent) ||
			w.sameTaskAuthor(contribution, launch, check, checker) {
			return false
		}
	}
	return true
}

// AuthoredCheckRecorder identifies the independent session that submitted this attempt's original receipt.
func (w *TaskWorkflow) AuthoredCheckRecorder(check *TaskAttempt) string {
	if check.Report != nil {
		if launch := reportingTaskLaunch(check); launch != nil &&
			check.Report.ForLaunch(w.Issue, check.ID, uint64(launch.Number), launch.Session) &&
			w.AuthoredCheckAgentIndependent(check, launch.Session, launch.Agent) {
			return launch.Session
		}
	}
	return ""
}

func canonicalTaskAgent(agent string) string {
	if agent == "owner" {
		return "architect"
	}
	return agent
}

func (w *TaskWorkflow) sameTaskAuthor(a *TaskAttempt, first *AttemptLaunch, b *TaskAttempt, second *AttemptLaunch) bool {
	issue := cmp.Or(a.TeamIssue, w.Issue)
	return first.Session != "" && first.Session == second.Session ||
		a.TeamProject == b.TeamProject && issue == cmp.Or(b.TeamIssue, w.Issue) && sameTaskAgent(first.Agent, second.Agent, issue)
}

func sameTaskAgent(first, second, issue string) bool {
	if first == "" || second == "" {
		return false
	}
	firstProject, firstIssue, firstAgent, firstClaim := legionclaim.CutClaimToken(first)
	secondProject, secondIssue, secondAgent, secondClaim := legionclaim.CutClaimToken(second)
	if firstClaim && firstIssue != issue || secondClaim && secondIssue != issue || firstClaim && secondClaim && firstProject != secondProject {
		return false
	}
	return canonicalTaskAgent(cmp.Or(firstAgent, first)) == canonicalTaskAgent(cmp.Or(secondAgent, second))
}

// ReportAuthorMatches identifies the producer or possible producer of a result pull in any of its agent's sessions.
func (w *TaskWorkflow) ReportAuthorMatches(ctx context.Context, q store.Queryer, a *TaskAttempt, session string) (bool, error) {
	task, ambiguous := w.classifyAttempt(a)
	source := reportingTaskLaunch(a)
	if source == nil || !task.ProducesWork() && !ambiguous || ResultPullRequest(a) == nil {
		return false, nil
	}
	if source.Session == session {
		return true, nil
	}
	for i := range w.Attempts {
		other := &w.Attempts[i]
		for j := range other.Launches {
			launch := &other.Launches[j]
			if launch.Session == session && w.sameTaskAuthor(a, source, other, launch) {
				return true, nil
			}
		}
	}
	if source.Agent == "" {
		return false, nil
	}
	issue := cmp.Or(a.TeamIssue, w.Issue)
	rows, err := q.Query(ctx, `select claim from issue_role_session_holders
		where issue_key = $1 and session = $2 and daemon_proven and claim <> ''`, issue, session)
	if err != nil {
		return false, err
	}
	claims, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(claims, func(token string) bool {
		return sameTaskAgent(source.Agent, token, issue)
	}), nil
}

func (task PlanTask) Testing() bool {
	duty, generated := generatedTaskOf(task.TaskKey())
	return task.Check == nil && !(generated && duty.role == generatedProduction) && (task.Role == "tester" || task.Type == "testing")
}

func (task PlanTask) Checking() bool {
	return task.Check != nil || task.Testing() || task.Role == "reviewer" || task.Role == RoleAcceptance || task.Type == "reviewing" || len(task.Attests) > 0
}

func (task PlanTask) Joins() bool {
	return task.Check == nil && len(task.Attests) == 0 && (task.Role == "joiner" || task.Type == "joining")
}

// HasProducerRole reports whether the task's role produces work, also when the task attests other work.
func (task PlanTask) HasProducerRole() bool {
	return task.Check == nil && report.IsProducerTask(task.Role, task.Type, nil)
}

// checksAndMerges reports whether a task attests work and its role and plan give it that work's merge.
func (task PlanTask) checksAndMerges() bool {
	return len(task.Attests) != 0 && task.HasProducerRole() && task.Merges != nil && *task.Merges
}

func (task PlanTask) ProducesWork() bool {
	return len(task.Attests) == 0 && task.HasProducerRole()
}

// TaskForAttempt reads the reporting launch, or the latest launch while the attempt is running.
func (w *TaskWorkflow) TaskForAttempt(attempt *TaskAttempt) PlanTask {
	task, _ := w.classifyAttempt(attempt)
	return task
}

func (w *TaskWorkflow) classifyAttempt(attempt *TaskAttempt) (PlanTask, bool) {
	launch := attempt.LatestLaunch()
	if attempt.Report != nil {
		launch = reportingTaskLaunch(attempt)
	}
	if launch != nil {
		return TaskForLaunch(attempt, launch.RoleType)
	}
	return PlanTask(attempt.Definition).withRoleTypeFrom(attempt), false
}

// TaskForLaunch classifies a launch from its saved assignment. Ambiguous history counts as a check
// and bars its possible author from passing or carrying a pass over that work.
func TaskForLaunch(attempt *TaskAttempt, roleType string) (task PlanTask, ambiguous bool) {
	task = PlanTask(attempt.Definition)
	if isGeneratedMergeOrRetro(attempt.TaskKey) {
		return task, false
	}
	task.Type = cmp.Or(task.Type, roleType)
	ambiguous = task.Check == nil && len(task.Attests) != 0 && (report.IsProducerTask("", roleType, nil) ||
		roleType == "" && task.HasProducerRole())
	return task, ambiguous
}

func (task PlanTask) withRoleTypeFrom(attempt *TaskAttempt) PlanTask {
	if task.Type == "" && task.Role == attempt.Definition.Role && !isGeneratedMergeOrRetro(attempt.TaskKey) {
		task.Type = attempt.RoleType
	}
	return task
}

func isGeneratedMergeOrRetro(key string) bool {
	duty, generated := generatedTaskOf(key)
	return generated && (duty.role == generatedMerger || duty.role == generatedRetro)
}

// StepPhase names the phase shown for a workflow run by its kind, role or type.
// It returns an empty string for a run without a recognized phase.
func StepPhase(kind, role, roleType string) string {
	task := PlanTask{Role: role, Type: roleType}
	switch {
	case kind == StepKindMerge || role == "merger":
		return "merge"
	case role == RoleAcceptance:
		return "accept"
	case role == "planner" || roleType == "planning":
		return "plan"
	case task.Testing():
		return "test"
	case task.ReviewsWork():
		return "review"
	case task.ProducesWork():
		return "implement"
	default:
		return ""
	}
}

func (w *TaskWorkflow) SeparatelyMerges(task PlanTask) bool {
	return w.Plan.SeparatelyMerges(task)
}

// EffectiveSeparatelyMerges reports the selected task's merge duty after applying its saved attestation result.
func (w *TaskWorkflow) EffectiveSeparatelyMerges(task PlanTask) bool {
	if w.Plan.MergeMode == ExplicitMerges {
		return w.SeparatelyMerges(task)
	}
	legacyDelivery := func(task PlanTask) bool {
		attempt := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		return attempt != nil && attempt.Delivered && legacyProtectedProducer(attempt, w.DeliveryPull(attempt))
	}
	if len(task.Attests) != 0 && !legacyDelivery(task) {
		if attempt := w.TaskResultAttempt(w.Slot(task.TaskKey())); attempt != nil && attempt.Report != nil {
			return w.sourceSeparatelyMerges(task)
		}
	}
	return w.Plan.separatelyMerges(task, func(task PlanTask) bool {
		return task.ProducesWork() || len(task.Attests) != 0 && legacyDelivery(task)
	})
}

func (w *TaskWorkflow) CurrentInputs(task PlanTask) ([]AttemptInput, bool) {
	if _, ready := w.DependencyInputs(task); !ready {
		return nil, false
	}
	inputs := make([]AttemptInput, 0, len(taskNeeds(task))+len(task.Attests))
	add := func(p *PlanTask, attests bool) bool {
		if p.MergeOf != "" {
			return !attests
		}
		if p.ChildIssue != "" {
			return w.dependencies[p.TaskKey()].delegated != nil
		}
		slot := w.Slot(p.TaskKey())
		if w.completedWithoutCommitSatisfies(task, *p, slot, attests) {
			return true
		}
		a := w.TaskResultAttempt(slot)
		if a == nil || !a.PassStands && !a.Delivered {
			return false
		}
		if !w.reviewReadyForSuccessor(a) {
			return false
		}
		if w.needsTaskDelivery(task, *p) && !a.Delivered {
			return false
		}
		if i := slices.IndexFunc(inputs, func(in AttemptInput) bool { return in.Attempt == a.ID }); i >= 0 {
			inputs[i].Attests = inputs[i].Attests || attests
		} else {
			inputs = append(inputs, AttemptInput{Attempt: a.ID, Attests: attests})
		}
		return true
	}
	if !w.visitLocalTaskInputs(task, add) {
		return nil, false
	}
	return inputs, true
}

func (w *TaskWorkflow) completedWithoutCommitSatisfies(task, input PlanTask, slot *TaskSlot, attests bool) bool {
	return slot != nil && slot.CompletedWithoutCommit && !attests && !w.needsTaskDelivery(task, input)
}

func (w *TaskWorkflow) visitLocalTaskInputs(task PlanTask, visit func(*PlanTask, bool) bool) bool {
	add := func(input *PlanTask, attests bool) bool {
		return input != nil && visit(input, attests)
	}
	for _, slug := range taskNeeds(task) {
		if !IsQualifiedNeed(slug) && !add(w.PlanTask(slug), false) {
			return false
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue == w.Issue && need.TaskKey != "" && !add(w.Plan.dependencyTaskByKey(need.TaskKey), false) {
			return false
		}
	}
	for _, slug := range task.Attests {
		if !add(w.PlanTask(slug), true) {
			return false
		}
	}
	return true
}

func (w *TaskWorkflow) ReadyToTake(slot *TaskSlot, task PlanTask) bool {
	inputs, ready := w.taskInputs(task, false)
	return ready && w.readyForTaskInputs(slot, inputs)
}

func (w *TaskWorkflow) InputsHeld(key, attempt string, inputs []AttemptInput) bool {
	for _, round := range w.FailureRounds {
		if !w.roundInputsCurrent(round) {
			continue
		}
		shares := slices.ContainsFunc(inputs, func(in AttemptInput) bool {
			return in.Attests && slices.Contains(round.Inputs, in.Attempt)
		}) || !GeneratedRetro(key) && len(round.Failed) > 0 && w.hasRejectedInput(inputs, round.Failed)
		if !shares || slices.Contains(round.Members, attempt) && !slices.Contains(round.Released, attempt) {
			continue
		}
		if slices.ContainsFunc(round.Released, func(id string) bool {
			old := w.Attempt(id)
			return old != nil && old.TaskKey == key
		}) {
			continue
		}
		return true
	}
	return false
}

func (w *TaskWorkflow) hasRejectedInput(inputs []AttemptInput, rejected []string) bool {
	seen := make(map[string]bool)
	var visit func([]AttemptInput) bool
	visit = func(inputs []AttemptInput) bool {
		for _, in := range inputs {
			if seen[in.Attempt] {
				continue
			}
			seen[in.Attempt] = true
			if slices.Contains(rejected, in.Attempt) {
				return true
			}
			if parent := w.Attempt(in.Attempt); parent != nil && visit(parent.Inputs) {
				return true
			}
		}
		return false
	}
	return visit(inputs)
}

// ProjectFailureRoundFacts exposes individual check results and the currently applicable pending CI failures.
func (w *TaskWorkflow) ProjectFailureRoundFacts() {
	for i := range w.FailureRounds {
		round := &w.FailureRounds[i]
		round.Superseded = !w.roundInputsCurrent(*round)
		for _, id := range unionTaskIDs(slices.Clone(round.Members), round.Failed) {
			if a := w.Attempt(id); a != nil {
				state := w.roundMemberState(a)
				if a.Report != nil && slices.Contains(round.Reports, a.Report.ID) {
					state.Failed = w.roundFailureTargets(*round, a)
				}
				if a.RoundState != nil {
					state.Failed = unionTaskIDs(state.Failed, a.RoundState.Failed)
				}
				state.InputsChanged = a.Current && a.Report != nil && !w.returnableAttempt(a)
				a.RoundState = &state
			}
		}
		for _, id := range round.Members {
			a := w.Attempt(id)
			if a == nil || a.FixCheck == "" || a.Report != nil || a.FailureRound != round.ID {
				continue
			}
			if launch := a.LatestLaunch(); launch == nil || launch.Session == "" {
				a.Findings = unionTaskIDs(a.Findings, w.roundFindings(*round, a.Previous))
			}
		}
	}
	for i := range w.CIFailures {
		failure := &w.CIFailures[i]
		failure.Current = w.currentCIResult(w.Attempt(failure.Source), *failure)
	}
}
