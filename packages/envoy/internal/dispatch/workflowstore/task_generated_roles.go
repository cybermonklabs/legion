package workflowstore

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	generatedTaskPrefix = "generated/"
	generatedMerger     = "merger"
	generatedRetro      = "retro"
	generatedProduction = "production"
)

var mergeOccurrenceNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("dispatch-merge-occurrence"))

type generatedTask struct {
	role       string
	generation int64
	serves     string
}

func (task generatedTask) key() string {
	return fmt.Sprintf("%s%s/%d/%s", generatedTaskPrefix, task.role, task.generation, task.serves)
}

func generatedTaskOf(key string) (generatedTask, bool) {
	suffix, generated := strings.CutPrefix(key, generatedTaskPrefix)
	if !generated {
		return generatedTask{}, false
	}
	role, remaining, _ := strings.Cut(suffix, "/")
	generationText, serves, _ := strings.Cut(remaining, "/")
	generation, err := strconv.ParseInt(generationText, 10, 64)
	return generatedTask{role: role, generation: generation, serves: serves}, err == nil && serves != "" &&
		(role == generatedMerger || role == generatedRetro || role == generatedProduction)
}

func (task generatedTask) occurrence(issue string) string {
	return uuid.NewSHA1(mergeOccurrenceNamespace, []byte(fmt.Sprintf("%s/%d/%s", issue, task.generation, task.serves))).String()
}

func defaultMergeNeedsAttempt(task PlanTask) bool {
	return len(task.Attests) != 0 && (task.Merges == nil || *task.Merges)
}

func (w *TaskWorkflow) sourceSeparatelyMerges(task PlanTask) bool {
	if w.Plan.MergeMode == ExplicitMerges || w.Plan.LegacyMergeSlots[task.TaskKey()] != "" {
		return w.SeparatelyMerges(task)
	}
	if len(task.Attests) != 0 {
		attempt := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		if attempt == nil || ResultPullRequest(attempt) == nil {
			return false
		}
		task = w.resultMergeTask(attempt, &task)
		if w.Plan.LegacyMergeSlots != nil {
			return w.migratedAttesterMergeStands(attempt, task)
		}
	}
	return w.SeparatelyMerges(task)
}

func (w *TaskWorkflow) migratedAttesterMergeStands(attempt *TaskAttempt, task PlanTask) bool {
	if len(task.Attests) == 0 || task.Merges == nil || !*task.Merges {
		return false
	}
	hasReceipt := func(a *TaskAttempt) bool {
		if a == nil {
			return false
		}
		launch := reportingTaskLaunch(a)
		return launch != nil && launch.Session != "" &&
			a.Report.ForLaunch(w.Issue, a.ID, uint64(launch.Number), launch.Session)
	}
	if !hasReceipt(attempt) {
		return false
	}
	pull := w.savedResultPullIdentity(attempt)
	if !pull.Known() {
		return false
	}
	return slices.ContainsFunc(attempt.Inputs, func(edge AttemptInput) bool {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || !hasReceipt(input) {
			return false
		}
		identity := w.savedResultPullIdentity(input)
		return identity.RepositoryID == pull.RepositoryID && identity.PullID == pull.PullID
	})
}

func (w *TaskWorkflow) generatedTasks() []generatedTask {
	var generated []generatedTask
	for _, task := range w.Plan.Tasks {
		if !w.sourceSeparatelyMerges(task) {
			continue
		}
		duty := generatedTask{generation: w.Plan.Generation, serves: task.TaskKey()}
		if w.Plan.MergeMode != ExplicitMerges {
			duty.role = generatedMerger
			generated = append(generated, duty)
		}
		duty.role = generatedRetro
		generated = append(generated, duty)
	}
	return generated
}

// generatedSource returns the plan task and the attempt that duty serves. Only the current
// generation's duties have a source, except a retro or production check of an earlier generation
// whose own slot holds a run taken for the delivered merge: that run keeps serving the merge after
// a reopen, so it can launch again and report (mergeDutyElsewhere).
func (w *TaskWorkflow) generatedSource(duty generatedTask) (*PlanTask, *TaskAttempt) {
	if w.Plan == nil {
		return nil, nil
	}
	slot := w.Slot(duty.serves)
	if slot == nil {
		return nil, nil
	}
	attempt := w.TaskResultAttempt(slot)
	if duty.role != generatedMerger && attempt != nil && attempt.Delivered &&
		(duty.generation == w.Plan.Generation || w.heldFor(duty, attempt.ID)) {
		return (*PlanTask)(&attempt.Definition), attempt
	}
	if duty.generation != w.Plan.Generation {
		return nil, nil
	}
	index, authored := w.bySlug[slot.ID]
	if !authored || slot.Cancelled {
		return nil, nil
	}
	task := &w.Plan.Tasks[index]
	if task.TaskKey() != duty.serves || !w.sourceSeparatelyMerges(*task) {
		return nil, nil
	}
	return task, attempt
}

func (w *TaskWorkflow) generatedPlanTask(id string) *PlanTask {
	duty, generated := generatedTaskOf(id)
	slot := w.Slot(id)
	if !generated || slot == nil {
		return nil
	}
	if duty.role == generatedProduction {
		if attempt := w.ReleaseOwner(slot); attempt != nil {
			return (*PlanTask)(&attempt.Definition)
		}
		return nil
	}
	_, source := w.generatedSource(duty)
	if source == nil || duty.generation != w.Plan.Generation {
		if attempt := w.Attempt(slot.Attempt); attempt != nil {
			return (*PlanTask)(&attempt.Definition)
		}
	}
	definition := &PlanTask{ID: id, BlockID: id, Role: duty.role}
	if source != nil {
		if pull := ResultPullRequest(source); pull != nil {
			definition.Repository, definition.PullRequest = strings.ToLower(pull.Repository), pull.Number
		}
	}
	return definition
}

func (w *TaskWorkflow) deriveGeneratedTaskSlot(slot *TaskSlot) bool {
	duty, generated := generatedTaskOf(slot.Key)
	if !generated {
		return false
	}
	if selected := w.Plan.TaskByKey(slot.Key); selected != nil && selected.MergeOf != "" {
		return false
	}
	if duty.role == generatedMerger && w.Plan.MergeMode == ExplicitMerges {
		return true
	}
	definition := w.generatedPlanTask(slot.ID)
	if definition == nil {
		return true
	}
	slot.Role, slot.Serves, slot.MergeOccurrence = definition.Role, new(duty.serves), new(duty.occurrence(w.Issue))
	attempt := w.Attempt(slot.Attempt)
	if attempt != nil {
		w.deriveHeldTaskSlot(slot, attempt)
	}
	if duty.role == generatedProduction {
		return true
	}
	if !w.Open || slot.ClosedAt != nil || slot.Cancelled || slot.ReleaseRequired ||
		duty.role != generatedMerger && attempt != nil && attempt.Report != nil {
		return true
	}
	inputs, ready := w.generatedInputs(duty, false)
	if ready && attempt == nil && w.mergeDutyElsewhere(slot.Key, inputs[0].Attempt) != nil {
		return true
	}
	slot.Ready = ready && w.readyForTaskInputs(slot, inputs)
	return true
}

// mergeDutyElsewhere finds another generation's retro for the same merge: the attempt that
// reported, or the one that still holds the task. A reopen makes a new plan and a new slot,
// but only the requested work starts again.
func (w *TaskWorkflow) mergeDutyElsewhere(key, source string) *TaskAttempt {
	duty, generated := generatedTaskOf(key)
	if !generated || duty.role != generatedRetro {
		return nil
	}
	var held *TaskAttempt
	for i := range w.Tasks {
		other := &w.Tasks[i]
		task, generated := generatedTaskOf(other.Key)
		if !generated || other.Key == key || task.role != duty.role || task.serves != duty.serves {
			continue
		}
		attempt := w.TaskResultAttempt(other)
		switch {
		case !takenFor(attempt, source):
		case attempt.Report != nil:
			return attempt
		case other.Attempt == attempt.ID:
			held = attempt
		}
	}
	return held
}

// heldFor reports whether duty's own slot holds an attempt taken for the merge of the source attempt.
func (w *TaskWorkflow) heldFor(duty generatedTask, source string) bool {
	slot := w.Slot(duty.key())
	return slot != nil && takenFor(w.Attempt(slot.Attempt), source)
}

func takenFor(attempt *TaskAttempt, source string) bool {
	return attempt != nil && slices.ContainsFunc(attempt.Inputs, func(input AttemptInput) bool { return input.Attempt == source })
}

// VisibleTaskSlots includes closed generated work so its release can be opened explicitly.
func (w *TaskWorkflow) VisibleTaskSlots(includeTakeRepository bool) []TaskSlot {
	slots := make([]TaskSlot, 0, len(w.Tasks))
	for _, slot := range w.Tasks {
		duty, generated := generatedTaskOf(slot.Key)
		if generated {
			if duty.role == generatedProduction && w.ReleaseOwner(&slot) == nil {
				continue
			}
			if duty.role != generatedProduction && slot.Attempt == "" && !slot.Ready && slot.ClosedAt == nil &&
				(slot.DeliveryReady == nil || !*slot.DeliveryReady) {
				continue
			}
		}
		if includeTakeRepository && (generated || slot.Role == generatedMerger) && (slot.Ready || slot.Attempt != "") {
			task := w.Plan.TaskByKey(slot.Key)
			if task == nil && generated {
				task = w.generatedPlanTask(slot.ID)
			}
			if task != nil && (generated || task.MergeOf != "") {
				slot.TakeRepository = w.TaskSourceRepository(*task)
			}
		}
		slots = append(slots, slot)
	}
	return slots
}

// IsGeneratedRetro reports whether the attempt is for a generated retro.
func IsGeneratedRetro(a *TaskAttempt) bool {
	return GeneratedRetro(a.TaskKey)
}

// GeneratedRetro reports whether key names a generated retrospective task.
func GeneratedRetro(key string) bool {
	task, generated := generatedTaskOf(key)
	return generated && task.role == generatedRetro
}

// RevokedByFold reports whether the fold ended this attempt's authority.
func (w *TaskWorkflow) RevokedByFold(a *TaskAttempt) bool {
	return a != nil && w.byAttempt[a.ID].revokedByFold
}

// HeldRetro allows a current generated retro to finish through a non-cancelling close.
func (w *TaskWorkflow) HeldRetro(attempt *TaskAttempt) bool {
	return !w.cancelledClose && attempt != nil && attempt.Current && !w.RevokedByFold(attempt) && IsGeneratedRetro(attempt)
}

// ProductionMerge gives the pull request a generated production attempt checks and the one merge it
// checks: that pull request's verified protected delivery (TaskPull.DeliveryMerge), its own
// protected merge or the merge of the pull request it merged through when that one delivers it.
// An intermediate merge is never the subject, and the merge is empty while no protected delivery
// of the pull request is proven, so nothing may launch, report or stand on it. Placement, launch,
// report and standing all read the subject here.
func (w *TaskWorkflow) ProductionMerge(attempt *TaskAttempt) (pull *TaskPull, merge string, production bool) {
	source, production := w.ProductionSource(attempt)
	if source == nil {
		return nil, "", production
	}
	if pull = w.DeliveryPull(source); pull != nil {
		merge = w.DeliveryMerge(pull)
	}
	return pull, merge, production
}

// MergerLaunchPullIdentity ties a fresh merger to the producer's original open pull.
func (w *TaskWorkflow) MergerLaunchPullIdentity(attempt *TaskAttempt, placement *report.Placement) (ReportPullIdentity, bool) {
	source := w.MergerSource(attempt)
	if source == nil {
		return ReportPullIdentity{}, false
	}
	if ResultPullRequest(source) == nil {
		return ReportPullIdentity{}, placement.PullRequest == 0
	}
	original := w.DeliveryPull(source)
	current := w.Pull(placement.Repository, placement.PullRequest)
	if original == nil || current == nil || current.State != "open" || current.Head != placement.Revision ||
		!strings.EqualFold(current.HeadRepository, placement.Repository) {
		return ReportPullIdentity{}, false
	}
	facts, observed := w.pullFacts(original), w.pullFacts(current)
	identity := ReportPullIdentity{RepositoryID: facts.repositoryID, PullID: facts.pullRequestID}
	return identity, identity.Known() && observed.latest &&
		identity.RepositoryID == observed.repositoryID && identity.PullID == observed.pullRequestID
}

// ProductionSource returns the delivered attempt a generated production check serves.
func (w *TaskWorkflow) ProductionSource(attempt *TaskAttempt) (*TaskAttempt, bool) {
	duty, generated := generatedTaskOf(attempt.TaskKey)
	if !generated || duty.role != generatedProduction {
		return nil, false
	}
	for _, edge := range attempt.Inputs {
		source := w.Attempt(edge.Attempt)
		if source != nil && source.TaskKey == duty.serves && source.Delivered {
			return source, true
		}
	}
	return nil, true
}

func (w *TaskWorkflow) retroMayLaunch(a *TaskAttempt) bool {
	latest := a.LatestLaunch()
	if a.Definition.PullRequest == 0 || latest != nil && !latest.Retired {
		return true
	}
	duty, _ := generatedTaskOf(a.TaskKey)
	for _, edge := range a.Inputs {
		if source := w.Attempt(edge.Attempt); source != nil && source.TaskKey == duty.serves {
			return source.Delivered || w.pullHoldsReport(w.Pull(a.Definition.Repository, a.Definition.PullRequest), source.Report)
		}
	}
	return false
}

func (w *TaskWorkflow) convertedMergerMayLaunch(a *TaskAttempt) bool {
	repo, number := a.Definition.Repository, a.Definition.PullRequest
	producer := w.MergeProducer(repo, number)
	return (producer == nil || producer.PassStands) && !w.producerTakenAgain(repo, number)
}

// ConvertedMergerHeadApproved reports whether the present head of the pull request at place holds
// the report of the producer whose result binds that pull request (MergeProducer): the head is the
// reported commit, or a merge of main that carries the report. A converted merger launches at a
// head other than its latest launch's only when this holds. With no producer, or with more than
// one, no moved head is approved; the merger's first launch, and a launch at the head that its
// latest launch had, need no approval.
func (w *TaskWorkflow) ConvertedMergerHeadApproved(place *report.Placement) bool {
	producer := w.MergeProducer(place.Repository, place.PullRequest)
	return producer != nil && w.pullHoldsReport(w.Pull(place.Repository, place.PullRequest), producer.Report)
}

func (w *TaskWorkflow) producerTakenAgain(repo string, number int) bool {
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !w.resultBindsPull(a, repo, number) {
			continue
		}
		if result := w.TaskResultAttempt(w.Slot(a.TaskKey)); result == nil || result.ID != a.ID && !result.PassStands {
			return true
		}
	}
	return false
}

func (w *TaskWorkflow) pullHoldsReport(pull *TaskPull, receipt *report.Receipt) bool {
	return pull != nil && receipt != nil && receipt.Commit != "" &&
		(pull.Head == receipt.Commit || slices.Contains(w.pullFacts(pull).carriedReceipts, receipt.ID))
}

func (w *TaskWorkflow) generatedInputs(duty generatedTask, replayMerger bool) ([]AttemptInput, bool) {
	task, source := w.generatedSource(duty)
	if task == nil {
		return nil, false
	}
	if source == nil || !source.PassStands && !source.Delivered {
		return nil, false
	}
	inputs := []AttemptInput{{Attempt: source.ID}}
	if duty.role == generatedProduction {
		return inputs, source.Delivered && w.heldFor(duty, source.ID)
	}
	merge := w.Plan.mergeOf(*task)
	if merge != nil {
		prerequisites, ready := w.CurrentInputs(*merge)
		if !ready {
			return nil, false
		}
		for _, prerequisite := range prerequisites {
			if !slices.Contains(inputs, prerequisite) {
				inputs = append(inputs, prerequisite)
			}
		}
	}
	if source.Delivered {
		return inputs, duty.role == generatedRetro
	}
	pull := w.ReportedPull(source)
	if pull == nil && replayMerger {
		pull = w.DeliveryPull(source)
	}
	replayUnreadPull := pull == nil && replayMerger
	if replayUnreadPull {
		pull = w.ReportedPullObservation(source)
	}
	if pull == nil && (ResultPullRequest(source) != nil ||
		merge == nil && task.Merges == nil || merge != nil && source.Report.Commit != "") ||
		pull != nil && (pull.State != "open" || !w.pullHoldsReport(pull, source.Report)) {
		return nil, false
	}
	if duty.role == generatedMerger && pull != nil && !w.PullChecksAllowMerge(pull) && !w.forwardMergeAwaitsDecisions(source, pull) {
		return nil, false
	}
	if !w.reviewReadyForSuccessor(source) || pull != nil && w.NeedsJoinedCarry(source, pull) {
		return nil, false
	}
	included, checks := mergePlanTasks(w.Plan, *task)
	independent := make(map[string]bool)
	for _, key := range source.Independent {
		independent[key] = true
	}
	for _, check := range checks {
		slot := w.Slot(check.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.TaskResultAttempt(slot)
		if a == nil || !a.PassStands || !replayUnreadPull && !w.reviewReadyForSuccessor(a) {
			return nil, false
		}
		if pull != nil && !w.pullHoldsReport(pull, a.Report) {
			return nil, false
		}
		input := AttemptInput{Attempt: a.ID}
		if !slices.Contains(inputs, input) {
			inputs = append(inputs, input)
		}
		if check.Role != "acceptance" {
			for _, key := range a.Independent {
				independent[key] = true
			}
		}
	}
	if merge != nil && pull == nil {
		return inputs, true
	}
	for _, contribution := range included {
		attempt := w.TaskResultAttempt(w.Slot(contribution.TaskKey()))
		needsPass := w.NeedsIndependentPass(contribution)
		if attempt != nil {
			needsPass = w.Plan.Group != "owner-alone" && w.suppliesPullOutput(attempt, pull)
		}
		if needsPass && !independent[contribution.TaskKey()] {
			return nil, false
		}
	}
	return inputs, true
}

func (w *TaskWorkflow) explicitMergeDuty(task PlanTask) (generatedTask, bool) {
	if task.MergeOf == "" {
		return generatedTask{}, false
	}
	source := w.Plan.taskByID(task.MergeOf)
	if source == nil {
		return generatedTask{}, false
	}
	if w.Plan.MergeMode != ExplicitMerges && w.Plan.LegacyMergeSlots[source.TaskKey()] != task.TaskKey() {
		return generatedTask{}, false
	}
	return generatedTask{role: generatedMerger, generation: w.Plan.Generation, serves: source.TaskKey()}, true
}

func (w *TaskWorkflow) MergeContributors(source *TaskAttempt) map[string]*TaskAttempt {
	contributors := make(map[string]*TaskAttempt)
	var collect func(*TaskAttempt)
	collect = func(attempt *TaskAttempt) {
		if _, seen := contributors[attempt.TaskKey]; seen {
			return
		}
		contributors[attempt.TaskKey] = attempt
		for _, edge := range attempt.Inputs {
			input := w.Attempt(edge.Attempt)
			if input == nil || input.Delivered {
				continue
			}
			task := w.TaskForAttempt(input)
			if task.ProducesWork() && !w.SeparatelyMerges(task) {
				collect(input)
			}
		}
	}
	collect(source)
	return contributors
}

func (w *TaskWorkflow) NeedsJoinedCarry(source *TaskAttempt, pull *TaskPull) bool {
	if source.Report != nil && w.HasJoinedApproval(pull, source.Report.ID) && !slices.Contains(w.pullFacts(pull).carriedReceipts, source.Report.ID) {
		return true
	}
	for _, input := range w.MergeContributors(source) {
		if input != source && (!input.PassStands || !w.pullHoldsReport(pull, input.Report)) {
			return true
		}
	}
	return false
}

// AwaitsJoinedApproval reports whether the joined delivery source holds pull's head only by the
// carry of its receipt, with no joined approval there, where a read of the gate can record that
// approval: with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, the gate records such a carry at a merge
// of the base while a check waits for its decider (R41), and records the approval once every check
// passes there. A carry the gate kept so while the setting was on asks for the read after the
// setting goes off too: the gate then counts the result at the joined head and records the
// approval.
func (w *TaskWorkflow) AwaitsJoinedApproval(source *TaskAttempt, pull *TaskPull) bool {
	if source.Report == nil || pull.Head == source.Report.Commit || len(w.MergeContributors(source)) < 2 {
		return false
	}
	facts := w.pullFacts(pull)
	return slices.Contains(facts.carriedReceipts, source.Report.ID) && !w.HasJoinedApproval(pull, source.Report.ID) &&
		(w.forwardMergeManualResults || slices.Contains(facts.keptReceipts, source.Report.ID))
}

type forwardMergeManualResultsKey struct{}

// WithForwardMergeManualResults is ctx with DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on or off, as each
// read of a task workflow from ctx applies it (forwardMergeAwaitsDecisions). The setting is the
// server's, and every reader of the workflow that decides whether the merger may start must agree
// on it: the routes, the check states settler, the merge bot gate and the notice passes each read
// under a context that holds it (core.Deps.WorkflowContext). A context without it reads as off.
func WithForwardMergeManualResults(ctx context.Context, on bool) context.Context {
	return context.WithValue(ctx, forwardMergeManualResultsKey{}, on)
}

func forwardMergeManualResultsOf(ctx context.Context) bool {
	on, _ := ctx.Value(forwardMergeManualResultsKey{}).(bool)
	return on
}

func (w *TaskWorkflow) forwardMergeAwaitsDecisions(source *TaskAttempt, pull *TaskPull) bool {
	facts := w.pullFacts(pull)
	kept := w.forwardMergeManualResults && source.Report != nil && slices.Contains(facts.keptReceipts, source.Report.ID)
	if source.Report == nil || pull.Head == source.Report.Commit || !slices.Contains(facts.carriedReceipts, source.Report.ID) ||
		!w.HasJoinedApproval(pull, source.Report.ID) && !kept {
		return false
	}
	set := w.checkSet(w.pullCheckRepository(pull), pull.Head)
	ids, known := w.scopedPullChecks(set, w.checkFacts(set), pull)
	if !known {
		return false
	}
	for _, id := range ids {
		if !slices.ContainsFunc(set.Checks, func(check TaskCheck) bool {
			return check.ID == id && check.Cursor != 0 && (check.State == model.PassStandsYes ||
				check.CI == "" && check.State == model.PassStandsNo && check.Reason == model.PassSubjectReasonNoResult)
		}) {
			return false
		}
	}
	return true
}

func (w *TaskWorkflow) missingMergeCheckHead(attempt *TaskAttempt) bool {
	if checkedCommit(attempt) != "" || !PlanTask(attempt.Definition).Checking() {
		return false
	}
	for _, source := range w.Plan.Tasks {
		if !w.EffectiveSeparatelyMerges(source) {
			continue
		}
		work := w.TaskResultAttempt(w.Slot(source.TaskKey()))
		if work == nil {
			continue
		}
		if pull := w.ReportedPull(work); pull == nil || pull.State != "open" {
			continue
		}
		_, checks := mergePlanTasks(w.Plan, source)
		if slices.ContainsFunc(checks, func(check PlanTask) bool { return check.TaskKey() == attempt.TaskKey }) {
			return true
		}
	}
	return false
}

// MergePlanChecks returns the selected plan tasks that check the work included in source.
func (w *TaskWorkflow) MergePlanChecks(source PlanTask) []PlanTask {
	_, checks := mergePlanTasks(w.Plan, source)
	return checks
}

func (p *Plan) MergePlanTasks(source PlanTask) ([]PlanTask, []PlanTask) {
	return mergePlanTasks(p, source)
}

func mergePlanTasks(plan *Plan, source PlanTask) ([]PlanTask, []PlanTask) {
	byID := make(map[string]PlanTask, len(plan.Tasks))
	for _, task := range plan.Tasks {
		byID[task.ID] = task
	}
	workflow := TaskWorkflow{Plan: plan}
	included := make(map[string]bool)
	var add func(PlanTask)
	add = func(task PlanTask) {
		if included[task.ID] {
			return
		}
		included[task.ID] = true
		for _, input := range plan.sameIssueNeeds(task) {
			if input.ChildIssue == "" && input.MergeOf == "" && !workflow.SeparatelyMerges(input) {
				add(input)
			}
		}
		if task.HasProducerRole() {
			for _, id := range task.Attests {
				if input, ok := byID[id]; ok && input.ChildIssue == "" && input.HasProducerRole() && !workflow.SeparatelyMerges(input) {
					add(input)
				}
			}
		}
	}
	add(source)
	var contributions, checks []PlanTask
	for _, task := range plan.Tasks {
		if included[task.ID] {
			contributions = append(contributions, task)
		}
		if task.ID == source.ID || task.Check != nil || !task.Checking() {
			continue
		}
		if slices.ContainsFunc(task.Attests, func(id string) bool { return included[id] }) ||
			task.Role == "acceptance" && acceptanceNeedsMerge(plan, task, included) {
			checks = append(checks, task)
		}
	}
	return contributions, checks
}

func acceptanceNeedsMerge(plan *Plan, acceptance PlanTask, included map[string]bool) bool {
	seen := make(map[string]bool)
	var needs func(PlanTask) bool
	needs = func(task PlanTask) bool {
		if seen[task.ID] {
			return false
		}
		seen[task.ID] = true
		if slices.ContainsFunc(task.Attests, func(id string) bool { return included[id] }) {
			return true
		}
		for _, input := range plan.sameIssueNeeds(task) {
			if included[input.ID] || input.Checking() && needs(input) {
				return true
			}
		}
		return false
	}
	return needs(acceptance)
}

func (p *Plan) sameIssueNeeds(task PlanTask) []PlanTask {
	var inputs []PlanTask
	for _, id := range taskNeeds(task) {
		if input := p.taskByID(id); input != nil {
			inputs = append(inputs, *input)
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue != p.Issue || need.TaskKey == "" {
			continue
		}
		if input := p.TaskByKey(need.TaskKey); input != nil {
			inputs = append(inputs, *input)
		}
	}
	return inputs
}
