package workflowstore

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IsTaskPlan reports whether any definition uses a task-form field. An explicitly
// empty list is a task-form plan that cancels every task.
// It also recognizes invalid task-form input so the caller can enforce task authority before validation.
func IsTaskPlan(tasks []PlanTask) bool {
	if len(tasks) == 0 {
		return tasks != nil
	}
	return slices.ContainsFunc(tasks, func(task PlanTask) bool {
		return task.Role != "" || task.Type != "" || task.Agent != "" || task.Model != "" ||
			task.Attests != nil || task.Workspace != nil || task.Merges != nil || task.Repository != "" || task.PullRequest != 0 ||
			task.ChildIssue != "" || len(task.QualifiedNeeds) != 0
	})
}

// TaskForm reports whether the plan defines tasks with attempts instead of positional steps.
func (p *Plan) TaskForm() bool {
	return p != nil && IsTaskPlan(p.Tasks)
}

// HasTaskSlots reports whether the issue has ever selected a task-form workflow.
func HasTaskSlots(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	var found bool
	err := q.QueryRow(ctx, `select exists (select 1 from workflow_task_slots where issue_key = $1)`, issue).Scan(&found)
	return found, err
}

func (task PlanTask) TaskKey() string {
	if task.SlotKey != "" {
		return task.SlotKey
	}
	if task.BlockID != "" {
		return task.BlockID
	}
	return "default/" + task.ID
}

// CarryTaskSlotKeys preserves the slot of an authored block and the equivalent unmarked work,
// default or converted, that an architect is putting into the same issue run's plan.
func (p *Plan) CarryTaskSlotKeys(planID string, source *string, generation *int64, tasks []PlanTask) {
	for i := range tasks {
		tasks[i].SlotKey = ""
	}
	if !p.TaskForm() || source == nil {
		return
	}
	continuesUnmarked := *source == PlanSourceOwner && generation != nil && planID == p.ID && *generation == p.Generation
	for i := range tasks {
		task := &tasks[i]
		prior := p.taskByID(task.ID)
		if prior == nil {
			continue
		}
		if *source != PlanSourceOwner || task.BlockID == "" {
			if *source == PlanSourceDefault && p.Source == PlanSourceDefault && prior.BlockID == task.BlockID && prior.SlotKey != "" {
				task.SlotKey = prior.SlotKey
			}
			continue
		}
		if prior.BlockID == task.BlockID {
			task.SlotKey = prior.SlotKey
			continue
		}
		if continuesUnmarked && prior.BlockID == "" &&
			reflect.DeepEqual(taskExecutionDefinition(*prior), taskExecutionDefinition(*task)) {
			task.SlotKey = prior.TaskKey()
		}
	}
}

// TransferTaskSlotKeys attaches new bindings to the original slots.
func (p *Plan) TransferTaskSlotKeys(tasks []PlanTask, transfers []report.PlanTaskTransfer) error {
	if len(transfers) == 0 {
		return nil
	}
	if !p.TaskForm() {
		return refusal(ErrPlanInput, "transfers require an existing task plan")
	}
	candidate := make(map[string]*PlanTask, len(tasks))
	for i := range tasks {
		candidate[tasks[i].ID] = &tasks[i]
	}
	bindings := make(map[string]string, len(transfers))
	assigned := make(map[string]bool, len(transfers))
	for _, transfer := range transfers {
		switch {
		case p.taskByID(transfer.Task) == nil || candidate[transfer.Task] != nil:
			return refusal(ErrPlanInput, "task transfer must name a removed task, got %q", transfer.Task)
		case p.taskByID(transfer.Binding) != nil || candidate[transfer.Binding] == nil:
			return refusal(ErrPlanInput, "task transfer for %s must name a new binding, got %q", transfer.Task, transfer.Binding)
		case bindings[transfer.Task] != "" || assigned[transfer.Binding]:
			return refusal(ErrPlanInput, "task transfer for %s or binding %s appears more than once", transfer.Task, transfer.Binding)
		}
		bindings[transfer.Task] = transfer.Binding
		assigned[transfer.Binding] = true
	}
	for _, transfer := range transfers {
		prior := p.taskByID(transfer.Task)
		next := candidate[transfer.Binding]
		if !reflect.DeepEqual(transferExecutionDefinition(*prior, bindings), transferExecutionDefinition(*next, nil)) {
			return refusal(ErrPlanInput, "task transfer from %s to %s must keep the original execution definition", prior.ID, next.ID)
		}
	}
	for _, transfer := range transfers {
		candidate[transfer.Binding].SlotKey = p.taskByID(transfer.Task).TaskKey()
	}
	return nil
}

func transferExecutionDefinition(task PlanTask, bindings map[string]string) PlanTask {
	rebind := func(names []string) []string {
		var out []string
		for _, name := range names {
			if binding := bindings[name]; binding != "" {
				name = binding
			}
			out = append(out, name)
		}
		return out
	}
	task = taskExecutionDefinition(task)
	task.ID = ""
	task.Needs = new(rebind(taskNeeds(task)))
	task.Attests = rebind(task.Attests)
	return task
}

func taskExecutionDefinition(task PlanTask) PlanTask {
	task.BlockID, task.SlotKey, task.Text = "", "", ""
	task.Guidance, task.RolePrompt = model.PlanTaskGuidance{}, nil
	task.QualifiedNeeds, task.DependencyInputs = nil, nil
	return task
}

// TasksChangedBy answers, in the plan's order, the ids of its tasks that the version tasks removes
// or whose execution definition the version changes.
func (p *Plan) TasksChangedBy(tasks []PlanTask) []string {
	if !p.TaskForm() {
		return nil
	}
	next := make(map[string]PlanTask, len(tasks))
	for _, task := range tasks {
		next[task.ID] = task
	}
	var changed []string
	for _, held := range p.Tasks {
		task, kept := next[held.ID]
		if !kept || !reflect.DeepEqual(comparedExecutionDefinition(held), comparedExecutionDefinition(task)) {
			changed = append(changed, held.ID)
		}
	}
	return changed
}

// comparedExecutionDefinition is the execution definition with each empty list in one form, as
// storage omits an empty list.
func comparedExecutionDefinition(task PlanTask) PlanTask {
	task = taskExecutionDefinition(task)
	if len(taskNeeds(task)) == 0 {
		task.Needs = nil
	}
	if task.Attesters != nil && len(*task.Attesters) == 0 {
		task.Attesters = nil
	}
	if len(task.Steps) == 0 {
		task.Steps = nil
	}
	if len(task.Attests) == 0 {
		task.Attests = nil
	}
	return task
}

func (p *Plan) FixedGroup() bool {
	return p != nil && (p.Group == "default" || p.Group == "owner-alone")
}

// AllowsDefaultWorkText accepts only a body change on the saved generated work
// task. Selecting the first document may attach its blocks, but keeps the slots.
func (p *Plan) AllowsDefaultWorkText(tasks []PlanTask) bool {
	return slices.EqualFunc(p.Tasks, tasks, func(held, next PlanTask) bool {
		if held.TaskKey() != next.TaskKey() {
			return false
		}
		if p.Document == nil && held.BlockID == "" {
			next.BlockID = ""
		}
		held.SlotKey, next.SlotKey = "", ""
		if held.ID == "implementer" && held.Role == "implementer" {
			next.Text = held.Text
		}
		return reflect.DeepEqual(held, next)
	})
}

func taskNeeds(task PlanTask) []string {
	if task.Needs == nil {
		return nil
	}
	return *task.Needs
}

func validateTaskPlan(issue string, tasks []PlanTask) error {
	byID := make(map[string]PlanTask, len(tasks))
	keys := make(map[string]bool, len(tasks))
	pulls := make(map[StepPullRequest]bool)
	for _, task := range tasks {
		if !taskForm.MatchString(task.ID) || byID[task.ID].ID != "" || keys[task.TaskKey()] || task.TaskKey() == PlanningTaskKey {
			return refusal(ErrPlanInput, "task %q needs a valid, unique id and block identity", task.ID)
		}
		if strings.HasPrefix(task.TaskKey(), generatedTaskPrefix) {
			return refusal(ErrPlanInput, "task %s has the key %q, and only a task that Dispatch makes itself has a key that begins with %s",
				task.ID, task.TaskKey(), generatedTaskPrefix)
		}
		if !roleForm.MatchString(task.Role) || task.Steps != nil || task.Attesters != nil {
			return refusal(ErrPlanInput, "task %s needs one role and no positional steps or attesters", task.ID)
		}
		if task.Type != "" && !roleForm.MatchString(task.Type) ||
			task.Agent != "" && !contracts.StepAgentTextHolds(task.Agent) ||
			task.Model != "" && !contracts.StepAgentTextHolds(task.Model) {
			return refusal(ErrPlanInput, "task %s names an invalid role type, agent or model", task.ID)
		}
		if task.Workspace != nil && *task.Workspace != "issue" && *task.Workspace != "worktree" && *task.Workspace != "pod" {
			return refusal(ErrPlanInput, "task %s workspace must be issue, worktree or pod", task.ID)
		}
		if task.ChildIssue != "" && (task.PullRequest != 0 || task.Merges != nil && *task.Merges) {
			return refusal(ErrPlanInput, "task %s delegates to %s and cannot bind a pull request or a separate merge", task.ID, task.ChildIssue)
		}
		if task.PullRequest != 0 {
			pull := StepPullRequest{Repo: strings.ToLower(task.Repository), Number: task.PullRequest}
			if pull.Number < 1 || pull.Repo == "" || pulls[pull] {
				return refusal(ErrPlanInput, "task %s needs a positive pull request number, its repository, and no duplicate binding", task.ID)
			}
			pulls[pull] = true
		}
		byID[task.ID], keys[task.TaskKey()] = task, true
	}
	visiting := make(map[string]bool, len(tasks))
	visited := make(map[string]bool, len(tasks))
	var visit func(PlanTask) error
	visit = func(task PlanTask) error {
		if visiting[task.ID] {
			return refusal(ErrPlanInput, "task %s is in a cycle of dependencies", task.ID)
		}
		if visited[task.ID] {
			return nil
		}
		visiting[task.ID] = true
		for kind, refs := range [][]string{taskNeeds(task), task.Attests} {
			seen := make(map[string]bool, len(refs))
			for _, name := range refs {
				other, local := byID[name]
				qualified := kind == 0 && slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool {
					return need.Reference == name
				})
				if (!local && !qualified) || seen[name] {
					return refusal(ErrPlanInput, "task %s names a missing or duplicate input %q", task.ID, name)
				}
				seen[name] = true
				if !local {
					continue
				}
				if err := visit(other); err != nil {
					return err
				}
			}
		}
		delete(visiting, task.ID)
		visited[task.ID] = true
		return nil
	}
	for _, task := range tasks {
		if err := visit(task); err != nil {
			return err
		}
	}
	plan := &Plan{Issue: issue, Tasks: tasks}
	return validateTaskMergeWaits(plan, plan.SeparatelyMerges, nil)
}

// ValidateTaskPlanModels refuses two named models for the same explicit agent key.
func ValidateTaskPlanModels(tasks []PlanTask) error {
	byAgent := make(map[string]*PlanTask)
	for i := range tasks {
		task := &tasks[i]
		if task.Agent == "" || task.Model == "" {
			continue
		}
		if other := byAgent[task.Agent]; other != nil && other.Model != task.Model {
			return refusal(ErrPlanInput, "task %s assigns agent %q model %q, but task %s assigns it model %q",
				task.ID, task.Agent, task.Model, other.ID, other.Model)
		}
		byAgent[task.Agent] = task
	}
	return nil
}

const singleTaskMergeRemedy = "Name a separate merge task for the work and make sure the next task depends on the work or the merge task."

// DuplicateTaskPullBindingReason identifies both tasks and the change that resolves their binding.
func DuplicateTaskPullBindingReason(task, other, repository string, number int) string {
	return fmt.Sprintf("task %s duplicates the binding of pull request %s#%d by task %s. %s", task, repository, number, other, singleTaskMergeRemedy)
}

// ValidateSavedTaskPullBindings checks whether a selection introduces two bindings to one pull request.
func ValidateSavedTaskPullBindings(ctx context.Context, q store.Queryer, previous, selected *Plan, prior *TaskWorkflow) error {
	if len(selected.Tasks) < 2 {
		return nil
	}
	continuesSelected := previous.TaskForm() && previous.ID == selected.ID && previous.Generation == selected.Generation
	previousDeclaration := func(task PlanTask) *PlanTask {
		held := previous.TaskByKey(task.TaskKey())
		if held == nil || held.TaskKey() != task.TaskKey() ||
			!continuesSelected && (task.BlockID == "" || task.BlockID != held.BlockID) ||
			held.PullRequest != task.PullRequest || !strings.EqualFold(held.Repository, task.Repository) {
			return nil
		}
		return held
	}
	owns := func(task PlanTask, identity ReportPullIdentity) bool {
		if prior != nil {
			if attempt := prior.TaskResultAttempt(prior.Slot(task.TaskKey())); attempt != nil {
				if attempt.Delivered && prior.savedResultPullIdentity(attempt) == identity {
					return false
				}
				task = task.withRoleTypeFrom(attempt)
			}
		}
		return task.canBindResultPull()
	}
	type declaration struct {
		PlanTask
		owner, retained, retainedOwner bool
	}
	declared := make(map[ReportPullIdentity][]declaration)
	for _, task := range selected.Tasks {
		if task.PullRequest == 0 {
			continue
		}
		identity, err := TaskBoundPullIdentity(ctx, q, selected.Issue, task.TaskKey(), task.Repository, task.PullRequest)
		if err != nil {
			return err
		}
		if identity.Known() {
			held := previousDeclaration(task)
			next := declaration{PlanTask: task, owner: owns(task, identity), retained: held != nil,
				retainedOwner: held != nil && owns(*held, identity)}
			for _, other := range declared[identity] {
				if !next.retained || !other.retained ||
					next.owner && other.owner && (!next.retainedOwner || !other.retainedOwner) {
					return refusal(ErrPlanInput, "%s", DuplicateTaskPullBindingReason(task.ID, other.ID, task.Repository, task.PullRequest))
				}
			}
			declared[identity] = append(declared[identity], next)
		}
	}
	if len(declared) == 0 || prior == nil {
		return nil
	}
	workflow := *prior
	workflow.Plan = selected
	for _, task := range selected.Tasks {
		attempt := prior.TaskResultAttempt(prior.Slot(task.TaskKey()))
		if attempt == nil || attempt.Report == nil || attempt.Delivered {
			continue
		}
		pull := ResultPullRequest(attempt)
		if pull == nil || !workflow.resultBindsPull(attempt, pull.Repository, pull.Number) {
			continue
		}
		identity := prior.savedResultPullIdentity(attempt)
		for _, other := range declared[identity] {
			if other.TaskKey() == task.TaskKey() || !other.owner {
				continue
			}
			if other.retainedOwner && prior.resultBindsPull(attempt, pull.Repository, pull.Number) {
				continue
			}
			return refusal(ErrPlanInput, "%s", DuplicateTaskPullBindingReason(task.ID, other.ID, other.Repository, other.PullRequest))
		}
	}
	return nil
}

// ValidateArchitectPlanAttestations checks new selections made under a held plan attempt.
// prior is read before the candidate is written so a new graph cannot make undelivered work look finished.
func ValidateArchitectPlanAttestations(previous, selected *Plan, prior *TaskWorkflow, cancellations map[string]string) error {
	if selected.Group == "owner-alone" || previous != nil &&
		(previous.Group == "default" || previous.ID == selected.ID && reflect.DeepEqual(previous.Document, selected.Document)) {
		return nil
	}
	w := TaskWorkflow{Plan: selected}
	attested := planAttestations(selected)
	var reasons []string
	var omitted int
	for _, task := range selected.Tasks {
		if slices.Contains(task.Attests, task.ID) {
			return refusal(ErrPlanInput, "task %s cannot attest itself", task.ID)
		}
		launched, recorded := prior.launchedTask(task.TaskKey())
		recordedWork := recorded && launched.ProducesWork() && !task.ProducesWork()
		if task.ChildIssue != "" || !w.NeedsIndependentPass(task) && !recordedWork || attested[task.ID] {
			continue
		}
		if prior != nil {
			old := previous.TaskByKey(task.TaskKey())
			if old != nil && old.TaskKey() == task.TaskKey() {
				unchanged := reflect.DeepEqual(comparedExecutionDefinition(*old), comparedExecutionDefinition(task))
				if unchanged && prior.cancelsRunningAttester(old.ID, cancellations) {
					continue
				}
				owesOwnMerge := recordedWork && prior.Plan != nil && prior.Plan.SeparatelyMerges(launched) &&
					prior.Slot(task.TaskKey()).DeliveryReady == nil
				// A new ID can keep this key only through a validated transfer of the same work.
				if (unchanged || old.ID != task.ID) && !owesOwnMerge && prior.attestedWorkFinished(*old, selected) {
					continue
				}
			}
		}
		if len(reasons) == 20 {
			omitted++
			continue
		}
		reasons = append(reasons, fmt.Sprintf(
			"no task checks %s. Add a task whose attests names %s.", task.ID, task.ID))
	}
	if len(reasons) == 0 {
		return nil
	}
	if omitted != 0 {
		reasons = append(reasons, fmt.Sprintf("This answer names the first 20 tasks without a check. It omits %d.", omitted))
	}
	return refusal(ErrPlanInput, "%s", strings.Join(reasons, " "))
}

func (w *TaskWorkflow) launchedTask(key string) (PlanTask, bool) {
	if w == nil {
		return PlanTask{}, false
	}
	a := w.TaskResultAttempt(w.Slot(key))
	if a == nil || a.RoleType == "" {
		return PlanTask{}, false
	}
	return w.TaskForAttempt(a), true
}

func planAttestations(plan *Plan) map[string]bool {
	attested := make(map[string]bool)
	for _, checker := range plan.Tasks {
		for _, id := range checker.Attests {
			if id != checker.ID {
				attested[id] = true
			}
		}
	}
	return attested
}

func (w *TaskWorkflow) cancelsRunningAttester(task string, cancellations map[string]string) bool {
	for id := range cancellations {
		checker := w.PlanTask(id)
		if checker == nil || checker.ID == task || !slices.Contains(checker.Attests, task) {
			continue
		}
		slot := w.Slot(checker.TaskKey())
		attempt := w.TaskResultAttempt(slot)
		if attempt == nil || !attempt.Current {
			continue
		}
		launch := attempt.LatestLaunch()
		if launch != nil && launch.Session != "" && !launch.Retired && launch.EndedAt == nil &&
			(attempt.Report == nil || attempt.Report.Launch < uint64(launch.Number)) {
			return true
		}
	}
	return false
}

func (w *TaskWorkflow) attestedWorkFinished(task PlanTask, selected *Plan) bool {
	slot := w.Slot(task.TaskKey())
	if slot == nil || slot.Cancelled || slot.Ready || slot.LaunchReady {
		return false
	}
	if slot.CompletedWithoutCommit {
		return true
	}
	result := w.TaskResultAttempt(slot)
	if result == nil || !result.PassStands && !result.Delivered ||
		result.Definition.Role != task.Role || result.Definition.Type != task.Type || result.Definition.Agent != task.Agent {
		return false
	}
	if slot.DeliveryReady != nil {
		return *slot.DeliveryReady
	}
	if result.Delivered {
		return true
	}
	for i := range w.Attempts {
		carrier := &w.Attempts[i]
		if carrier.Delivered && w.MergeContributors(carrier)[task.TaskKey()] == result {
			return true
		}
	}
	for _, p := range []*Plan{w.Plan, selected} {
		for _, producer := range p.Tasks {
			if p.SeparatelyMerges(producer) {
				included, _ := mergePlanTasks(p, producer)
				if slices.ContainsFunc(included, func(input PlanTask) bool { return input.TaskKey() == task.TaskKey() }) {
					return false
				}
			}
		}
	}
	return true
}

type taskWait struct {
	id        string
	delivered bool
}

func (w *TaskWorkflow) needsTaskDelivery(task, input PlanTask) bool {
	return !task.Checking() && !task.Joins() && w.sourceSeparatelyMerges(input)
}

// ValidateRecordedMergeWaits refuses the selected plan of w, a workflow read after the plan was
// written, when the gate would hold a merge for a check that waits for that merge. For each task, it
// first asks whether the report of the task's current attempt can still stand, so that the attempt
// gives the task's result, or whether the task is taken again (readyForTaskInputs). A report can
// stand while each recorded input, down the chain, stands or can stand again: an input can stand
// again while its task waits for a CI fix or the fix has not reported, because a fix that passes at
// the same commit restores the old pass (inputStillStands). A reported attempt also needs a pass, or
// a reported pass that waits for its checks (SettleReviewChecks), and no current failure round that
// returns it, since the return takes the plan's definition (RetryTask). An attempt that has not
// reported also needs a confirmed launch that runs, or a launch that it may confirm. A delivered
// attempt gave its result. An attempt that gives the result gives the work that the merge holds, the
// work of its recorded inputs (MergeEvidence). Where the plan's task attests work, it also gives the
// duty to merge that its report will give (EffectiveSeparatelyMerges); otherwise that duty comes from
// the plan. For a task that is taken again or not taken yet, both come from the plan: from the task's
// definition, and from its inputs, each of which that does not merge on its own answers the same
// question. A plan version can drop recorded work from a task's inputs, or change the definition that
// gives the task its merge, so the plan's own graph does not show those waits.
func (w *TaskWorkflow) ValidateRecordedMergeWaits() error {
	if w.Plan == nil {
		return nil
	}
	duty := make(map[string]bool, len(w.Plan.Tasks))
	recorded := make(map[string][]PlanTask)
	for _, task := range w.Plan.Tasks {
		duty[task.ID] = w.mergesOnItsOwn(task)
		slot := w.Slot(task.TaskKey())
		if !duty[task.ID] || slot == nil || slot.Cancelled || slot.DeliveryReady != nil && *slot.DeliveryReady {
			continue
		}
		var checks []PlanTask
		switch source := w.TaskResultAttempt(slot); {
		case source != nil && source.Delivered:
			continue
		case w.givesResult(source):
			checks = w.sourceMergeChecks(task, source)
		default:
			checks = w.mergeEvidenceChecks(task, w.plannedContributors(task, make(map[string]*TaskAttempt)), "", 0)
		}
		if len(checks) != 0 {
			recorded[task.ID] = checks
		}
	}
	if len(recorded) == 0 {
		return nil
	}
	merges := func(task PlanTask) bool { return duty[task.ID] }
	if err := validateTaskMergeWaits(w.Plan, merges, recorded); err != nil {
		return fmt.Errorf("%w. A task that has not merged waits also for the checks of the work that its result holds or will hold", err)
	}
	return nil
}

func (w *TaskWorkflow) givesResult(a *TaskAttempt) bool {
	switch {
	case a == nil:
		return false
	case a.Delivered:
		return true
	case !w.inputsCanStand(a):
		return false
	case a.Report != nil:
		return (a.PassStands || w.passStandsOn(a, w.inputsCanStand) || w.reviewAwaitsChecks(a)) && !w.roundReturns(a)
	}
	launch := a.LatestLaunch()
	return a.Current && (launch != nil && launch.Session != "" && !launch.Retired || w.LaunchAllowed(a))
}

func (w *TaskWorkflow) mergesOnItsOwn(task PlanTask) bool {
	switch a := w.TaskResultAttempt(w.Slot(task.TaskKey())); {
	case !w.givesResult(a):
		return w.plannedSeparatelyMerges(task)
	case a.Report == nil && len(task.Attests) != 0:
		return w.SeparatelyMerges(w.attemptMergeTask(a, task))
	}
	return w.EffectiveSeparatelyMerges(task)
}

func validateTaskMergeWaits(plan *Plan, merges func(PlanTask) bool, recorded map[string][]PlanTask) error {
	graph := make(map[taskWait][]taskWait, len(plan.Tasks))
	for _, task := range plan.Tasks {
		ready := taskWait{id: task.ID}
		for _, input := range plan.sameIssueNeeds(task) {
			graph[ready] = append(graph[ready], taskWait{id: input.ID, delivered: !task.Checking() && !task.Joins() && merges(input)})
		}
		for _, id := range task.Attests {
			graph[ready] = append(graph[ready], taskWait{id: id})
		}
		if merges(task) {
			delivered := taskWait{id: task.ID, delivered: true}
			_, checks := mergePlanTasks(plan, task)
			graph[delivered] = append(graph[delivered], ready)
			for _, check := range slices.Concat(checks, recorded[task.ID]) {
				graph[delivered] = append(graph[delivered], taskWait{id: check.ID})
			}
		}
	}
	visited := make(map[taskWait]bool, len(graph))
	active := make(map[taskWait]int, len(graph))
	var path []taskWait
	var visit func(taskWait) error
	visit = func(wait taskWait) error {
		if start, cycling := active[wait]; cycling {
			names := make([]string, 0, len(path)-start+1)
			for _, step := range path[start:] {
				names = append(names, taskWaitName(step))
			}
			names = append(names, taskWaitName(wait))
			return refusal(ErrPlanInput, "cycle of task dependencies through merge delivery: %s", strings.Join(names, " needs "))
		}
		if visited[wait] {
			return nil
		}
		active[wait] = len(path)
		path = append(path, wait)
		for _, dependency := range graph[wait] {
			if err := visit(dependency); err != nil {
				return err
			}
		}
		path = path[:len(path)-1]
		delete(active, wait)
		visited[wait] = true
		return nil
	}
	for _, task := range plan.Tasks {
		if err := visit(taskWait{id: task.ID}); err != nil {
			return err
		}
	}
	return nil
}

func taskWaitName(wait taskWait) string {
	if wait.delivered {
		return wait.id + " (delivered)"
	}
	return wait.id + " (ready)"
}

// SyncTaskPlan updates task slots for a selected plan while the caller holds the issue lock.
// It preserves attempts, reports and archives, and refuses to reopen custody that has not ended.
// reasons gives the cancel reason of each removed task by its id.
// It answers the tasks whose run it changed: one whose start it retired, or whose passed report it
// made stale.
//
// Each slot this sync cancels is stamped with the write that cancelled it: the selected plan and
// its version, zero for a plan with no document (report.TaskCancellation). A plan node changes its
// tasks only at a higher version (PutPlan), and the plan an issue selects only moves to a newer node
// (MadePlan.compare), so two removals of one slot share the pair only in one case: the daemon's write
// that passes over an owner's plan (PutPlan's PassesOverOwner) puts the default plan back on the same
// node at version zero, so a slot that a default of that node removed before can be removed again
// under the same pair. The plan route allows that write only while the issue holds no task attempt
// and no recorded step. A replay of the write, which changes no slot, names the same pair. A removal
// without a reason is stamped as one with.
// The stamp is set only here, where the slot is cancelled, so a slot already cancelled keeps the one
// it has whatever later plan versions say. A restore clears it: the trigger of migration
// 20261229185330 clears it on every write that leaves a slot not cancelled.
func SyncTaskPlan(ctx context.Context, tx pgx.Tx, issue string, previous, selected *Plan, reasons map[string]string) ([]string, error) {
	if !selected.TaskForm() {
		return nil, nil
	}
	workflow := &TaskWorkflow{Plan: selected}
	if previous.TaskForm() && slices.ContainsFunc(selected.Tasks, defaultMergeNeedsAttempt) {
		retained, err := readTaskWorkflowFacts(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		workflow = retained
		workflow.Plan = selected
	}
	generated := workflow.generatedTasks()
	keys := make([]string, len(selected.Tasks), len(selected.Tasks)+len(generated))
	slugs := make([]string, len(selected.Tasks), len(selected.Tasks)+len(generated))
	defects := make([]string, len(selected.Tasks), len(selected.Tasks)+len(generated))
	merges := make([]bool, len(selected.Tasks), len(selected.Tasks)+len(generated))
	for i, task := range selected.Tasks {
		keys[i], slugs[i], defects[i] = task.TaskKey(), task.ID, task.FixesDefect
		merges[i] = workflow.sourceSeparatelyMerges(task)
	}
	for _, task := range generated {
		key := task.key()
		keys, slugs, defects = append(keys, key), append(slugs, key), append(defects, "")
		merges = append(merges, false)
	}
	reopened, runs, err := reopenCancelledTasks(ctx, tx, issue, keys)
	if err != nil {
		return nil, err
	}
	changed := make([]string, 0, len(selected.Tasks))
	old := make(map[string]string)
	if previous.TaskForm() {
		for _, task := range previous.Tasks {
			body, err := json.Marshal(task)
			if err != nil {
				return nil, err
			}
			old[task.TaskKey()] = string(body)
		}
	}
	for i, task := range selected.Tasks {
		key := keys[i]
		body, err := json.Marshal(task)
		if err != nil {
			return nil, err
		}
		if reopened[key] || old[key] != string(body) {
			changed = append(changed, task.ID)
			before := previous.TaskByKey(key)
			if before != nil && len(task.Attests) != 0 && !task.ProducesWork() &&
				(before.PullRequest != task.PullRequest || !strings.EqualFold(before.Repository, task.Repository)) {
				if err := updateUnstartedCheckPull(ctx, tx, issue, task); err != nil {
					return nil, err
				}
			}
		}
		delete(old, key)
	}
	// A restore sets cancelled false, and the trigger clears the slot's cancellation stamp with it.
	// The trigger, not this statement, clears it, so the release before, whose restore names no
	// stamp column, clears it too.
	if err := upsertTaskPlanSlots(ctx, tx, issue, keys, slugs, defects, merges); err != nil {
		return nil, err
	}
	if len(old) > 0 {
		removed := make([]string, 0, len(old))
		for key := range old {
			removed = append(removed, key)
		}
		given, err := json.Marshal(reasons)
		if err != nil {
			return nil, err
		}
		version := 0
		if selected.Document != nil {
			version = selected.Document.Version
		}
		_, err = tx.Exec(ctx, `
			update workflow_task_slots set cancelled = true, readiness_revision = readiness_revision + 1,
				cancel_reason = $3::jsonb->>task_id, cancellation_plan_id = $4::uuid, cancellation_plan_version = $5
			where issue_key = $1 and not cancelled and task_key = any($2::text[])
		`, issue, removed, given, selected.ID, version)
		if err != nil {
			return nil, err
		}
		workflow, err := ReadTaskWorkflow(ctx, tx, issue)
		if err != nil {
			return nil, err
		}
		staled, err := workflow.FinishFailureRounds(ctx, tx)
		if err != nil {
			return nil, err
		}
		runs = append(runs, staled...)
	}
	slices.Sort(runs)
	return slices.Compact(runs), TaskReadinessChanged(ctx, tx, selected, changed)
}

func (w *TaskWorkflow) syncMergeDutySlots(ctx context.Context, tx pgx.Tx, attempt *TaskAttempt) error {
	task := w.Plan.TaskByKey(attempt.TaskKey)
	if task == nil || len(task.Attests) == 0 || w.TaskResultAttempt(w.Slot(attempt.TaskKey)) != attempt ||
		!w.sourceSeparatelyMerges(*task) {
		return nil
	}
	keys, slugs, defects, merges := []string{attempt.TaskKey}, []string{task.ID}, []string{task.FixesDefect}, []bool{true}
	for _, duty := range w.generatedTasks() {
		if duty.serves != attempt.TaskKey || w.Slot(duty.key()) != nil {
			continue
		}
		key := duty.key()
		keys, slugs, defects, merges = append(keys, key), append(slugs, key), append(defects, ""), append(merges, false)
	}
	return upsertTaskPlanSlots(ctx, tx, w.Issue, keys, slugs, defects, merges)
}

func upsertTaskPlanSlots(ctx context.Context, tx pgx.Tx, issue string, keys, slugs, defects []string, merges []bool) error {
	_, err := tx.Exec(ctx, `
		insert into workflow_task_slots as slot (issue_key, task_key, task_id, fixes_defect, merges)
		select $1, t.key, t.slug, nullif(t.defect, '')::uuid, t.merges
		from unnest($2::text[], $3::text[], $4::text[], $5::boolean[]) t(key, slug, defect, merges)
		on conflict (issue_key, task_key) do update
		set task_id = excluded.task_id, fixes_defect = excluded.fixes_defect, merges = excluded.merges,
		    cancelled = false,
		    attempt = case when slot.cancelled then null else slot.attempt end,
		    result_attempt = case when slot.cancelled then null else slot.result_attempt end,
		    closed_at = case when slot.cancelled then null else slot.closed_at end,
		    release_id = case when slot.cancelled then null else slot.release_id end
		where slot.cancelled or slot.task_id <> excluded.task_id
			or slot.fixes_defect is distinct from excluded.fixes_defect or slot.merges is distinct from excluded.merges
	`, issue, keys, slugs, defects, merges)
	return err
}

const retireLaunchesSQL = `update workflow_run_launches l set retired = true from workflow_task_attempts a
	where a.issue_key = $1 and a.task_key = any($2::text[]) and l.issue_key = a.issue_key and l.run_id = a.id and not l.retired`

func updateUnstartedCheckPull(ctx context.Context, tx pgx.Tx, issue string, task PlanTask) error {
	_, err := tx.Exec(ctx, `
		update workflow_task_attempts a
		set task = a.task || jsonb_build_object('repository', $3::text, 'pull_request', $4::int)
		from workflow_task_slots s
		where s.issue_key = $1 and s.task_key = $2 and not s.cancelled and s.closed_at is null
		  and a.issue_key = s.issue_key and a.id = s.attempt and a.task->>'role' = $5
		  and coalesce(a.task->>'type', '') = $6 and a.task->'attests'->>0 is not null
		  and not exists (select 1 from workflow_run_launches l
		      where l.issue_key = a.issue_key and l.run_id = a.id)
		  and not exists (select 1 from workflow_run_reports r
		      where r.issue_key = a.issue_key and r.run_id = a.id)`,
		issue, task.TaskKey(), task.Repository, task.PullRequest, task.Role, task.Type)
	return err
}

// A plan edit is not proof that a worker has stopped. An exact launch end (or
// completed release) must precede new custody. Retire ended launches so any later
// report from the original binding is kept as history, not a current result.
func reopenCancelledTasks(ctx context.Context, tx pgx.Tx, issue string, keys []string) (map[string]bool, []string, error) {
	rows, err := tx.Query(ctx, `select task_key from workflow_task_slots
		where issue_key = $1 and cancelled and task_key = any($2::text[])`, issue, keys)
	if err != nil {
		return nil, nil, err
	}
	cancelled, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(cancelled) == 0 {
		return nil, nil, err
	}
	reopening := make(map[string]bool, len(cancelled))
	for _, key := range cancelled {
		reopening[key] = true
	}
	workflow, err := ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, nil, err
	}
	for _, attempt := range workflow.Attempts {
		if !reopening[attempt.TaskKey] {
			continue
		}
		for _, launch := range attempt.Launches {
			if !launch.Retired && launch.EndedAt == nil {
				return nil, nil, refusal(ErrPlanInput, "task %s cannot be re-added before launch %d of attempt %s ends", attempt.TaskKey, launch.Number, attempt.ID)
			}
		}
	}
	for _, round := range workflow.FailureRounds {
		for _, id := range round.Members {
			a := workflow.Attempt(id)
			// Keep the old owed attempt out of the round. It is skipped as long
			// as its slot is cancelled, so the other members can settle it.
			if a != nil && reopening[a.TaskKey] && !slices.Contains(round.Released, id) &&
				(a.Report == nil || a.Decision == "waiting") {
				return nil, nil, refusal(ErrPlanInput, "task %s cannot be re-added before failure round %s settles", a.TaskKey, round.ID)
			}
		}
	}
	rows, err = tx.Query(ctx, `
		with retired as (`+retireLaunchesSQL+`
			returning a.id, a.task_id)
		select distinct r.task_id from retired r
		where `+AttemptStarted("$1", "r.id"),
		issue, cancelled)
	if err != nil {
		return nil, nil, err
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	return reopening, runs, err
}

func TaskReadinessChanged(ctx context.Context, tx pgx.Tx, plan *Plan, changed []string) error {
	_, err := TaskReadinessMoved(ctx, tx, plan, changed)
	return err
}

// TaskReadinessMoved advances the readiness revision of each slot of the plan's issue that the changed tasks reach:
// the changed tasks, the tasks that need or attest them, and the generated merger and retro checks of the
// separately merging tasks among them. It answers the id of each slot it moved, in that order: a plan task's
// id, or a generated task's key, which is its id. A task with no slot moves nothing and is not answered.
func TaskReadinessMoved(ctx context.Context, tx pgx.Tx, plan *Plan, changed []string) ([]string, error) {
	if len(changed) == 0 || !plan.TaskForm() {
		return nil, nil
	}
	affected := make(map[string]bool, len(changed))
	for _, task := range changed {
		affected[task] = true
	}
	taskID := make(map[string]string, len(plan.Tasks))
	for _, task := range plan.Tasks {
		taskID[task.TaskKey()] = task.ID
	}
	for again := true; again; {
		again = false
		for _, task := range plan.Tasks {
			if !affected[task.ID] && (slices.ContainsFunc(taskNeeds(task), func(in string) bool { return affected[in] }) ||
				slices.ContainsFunc(task.Attests, func(in string) bool { return affected[in] }) ||
				slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool {
					return need.Issue == plan.Issue && affected[taskID[need.TaskKey]]
				})) {
				affected[task.ID], again = true, true
			}
		}
	}
	keys := make([]string, 0, len(affected))
	for _, task := range plan.Tasks {
		if affected[task.ID] {
			keys = append(keys, task.TaskKey())
		}
	}
	for _, key := range changed {
		if _, generated := generatedTaskOf(key); generated {
			keys = append(keys, key)
		}
	}
	for _, source := range plan.Tasks {
		workflow := TaskWorkflow{Plan: plan}
		if !workflow.SeparatelyMerges(source) {
			continue
		}
		contributions, checks := mergePlanTasks(plan, source)
		touched := func(task PlanTask) bool { return affected[task.ID] }
		duty := generatedTask{generation: plan.Generation, serves: source.TaskKey()}
		if slices.ContainsFunc(contributions, touched) || slices.ContainsFunc(checks, touched) {
			duty.role = generatedMerger
			keys = append(keys, duty.key())
			duty.role = generatedRetro
			keys = append(keys, duty.key())
		}
	}
	rows, err := tx.Query(ctx, `update workflow_task_slots set readiness_revision = readiness_revision + 1
		where issue_key = $1 and task_key = any($2::text[]) returning task_key, task_id`, plan.Issue, keys)
	if err != nil {
		return nil, err
	}
	slotID := make(map[string]string, len(keys))
	var key, id string
	if _, err := pgx.ForEachRow(rows, []any{&key, &id}, func() error {
		slotID[key] = id
		return nil
	}); err != nil {
		return nil, err
	}
	moved := make([]string, 0, len(slotID))
	for _, key := range keys {
		if id, found := slotID[key]; found {
			moved = append(moved, id)
			delete(slotID, key)
		}
	}
	return moved, nil
}
