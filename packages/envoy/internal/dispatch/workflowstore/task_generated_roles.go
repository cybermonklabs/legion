package workflowstore

import (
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

func (plan *Plan) generatedTasks() []generatedTask {
	var generated []generatedTask
	workflow := TaskWorkflow{Plan: plan}
	for _, task := range plan.Tasks {
		if !workflow.SeparatelyMerges(task) {
			continue
		}
		duty := generatedTask{generation: plan.Generation, serves: task.TaskKey()}
		for _, role := range []string{generatedMerger, generatedRetro} {
			duty.role = role
			generated = append(generated, duty)
		}
		if plan.ProductionCheckRole != "" {
			duty.role = generatedProduction
			generated = append(generated, duty)
		}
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
	if task.TaskKey() != duty.serves || !w.SeparatelyMerges(*task) {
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
	if duty.role == generatedProduction {
		definition.Type = generatedProduction
		definition.Role = w.Plan.ProductionCheckRole
		if source != nil {
			definition.Agent = w.productionTesterAgent(*source)
			if delivered := w.DeliveryPull(source); delivered != nil && w.DeliveryMerge(delivered) != "" {
				definition.Repository, definition.PullRequest = strings.ToLower(delivered.Repository), delivered.Number
			}
		}
	}
	return definition
}

func (w *TaskWorkflow) productionTesterAgent(source TaskAttempt) string {
	for _, attempt := range slices.Backward(w.Attempts) {
		if attempt.PassStands && PlanTask(attempt.Definition).Testing() && slices.Contains(attempt.Independent, source.TaskKey) {
			if launch := attempt.LatestLaunch(); launch != nil && !launch.Retired {
				return launch.Agent
			}
		}
	}
	return ""
}

func (w *TaskWorkflow) deriveGeneratedTaskSlot(slot *TaskSlot) bool {
	duty, generated := generatedTaskOf(slot.Key)
	if !generated {
		return false
	}
	definition := w.generatedPlanTask(slot.ID)
	slot.Role, slot.Serves, slot.MergeOccurrence = definition.Role, new(duty.serves), new(duty.occurrence(w.Issue))
	attempt := w.Attempt(slot.Attempt)
	if attempt != nil {
		w.deriveHeldTaskSlot(slot, attempt)
	}
	if !w.Open || slot.ClosedAt != nil || slot.Cancelled || slot.ReleaseRequired ||
		duty.role != generatedMerger && attempt != nil && attempt.Report != nil {
		return true
	}
	inputs, ready := w.generatedInputs(duty)
	if ready && attempt == nil && w.mergeDutyElsewhere(slot.Key, inputs[0].Attempt) != nil {
		return true
	}
	slot.Ready = ready && w.readyForTaskInputs(slot, inputs)
	return true
}

// mergeDutyElsewhere returns the attempt of another slot of key's retro or production check, of any
// generation of the plan, that does that work for the merge of the source attempt: an attempt that
// reported on that merge, else one whose slot still holds it. A reopen selects a plan of a new
// generation, and a generated slot's key names its generation, so the new plan holds a second slot
// for a merge whose retro or production check an earlier generation ran or still runs. That merge
// has its one retro and its one production check (R13), and the reopen starts only the requested
// work (R22), so the second slot is not offered.
func (w *TaskWorkflow) mergeDutyElsewhere(key, source string) *TaskAttempt {
	duty, generated := generatedTaskOf(key)
	if !generated || duty.role == generatedMerger {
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

// MergeProductionCheck returns the attempt that checks merge, the delivered attempt of a task, for
// the generated production check key: the slot's own result where it checks that merge, else the
// check of the merge that another generation's slot ran or runs (mergeDutyElsewhere), else the
// slot's own result.
func (w *TaskWorkflow) MergeProductionCheck(key, merge string) *TaskAttempt {
	own := w.TaskResultAttempt(w.Slot(key))
	if takenFor(own, merge) {
		return own
	}
	if other := w.mergeDutyElsewhere(key, merge); other != nil {
		return other
	}
	return own
}

// VisibleTaskSlots includes closed generated work so its release can be opened explicitly.
func (w *TaskWorkflow) VisibleTaskSlots(includeTakeRepository bool) []TaskSlot {
	slots := make([]TaskSlot, 0, len(w.Tasks))
	for _, slot := range w.Tasks {
		if _, generated := generatedTaskOf(slot.Key); generated {
			if slot.Attempt == "" && !slot.Ready && slot.ClosedAt == nil {
				continue
			}
			if includeTakeRepository && (slot.Ready || slot.Attempt != "") {
				slot.TakeRepository = w.TaskSourceRepository(*w.generatedPlanTask(slot.ID))
			}
		}
		slots = append(slots, slot)
	}
	return slots
}

// IsGeneratedRetro reports whether the attempt is for a generated retro.
func IsGeneratedRetro(a *TaskAttempt) bool {
	task, generated := generatedTaskOf(a.TaskKey)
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

// HeldProductionCheck allows a generated production check that is still open to launch after an
// ordinary close that is not a fold. R13 (spec#b-w-retro-merge): "A configured production check runs
// for each actual merge. It holds close." R22 (spec#b-w-done): "Cancellation and manual close create
// neither delivery nor a pass." Only a verified close runs the close blockers, so an ordinary close
// (a status write with no close request) can leave the configured check open, and the check is still
// owed. The check is open while its attempt is current, not revoked by a fold, has no report, serves
// a delivered source (ProductionSource), and its slot holds it unreleased; the daemon closes the slot
// when the check closes.
//
// A verified close is excluded. While the Verification configures work after the merge (SAMI-1),
// closeProductionChecks (api/core/issue_close.go) holds a verified close until the configured check
// has a standing pass (LEGION's v-done, dispatch://INFRA-3570/artifact/verification-md#b-v-done@v160),
// so a verified close with the check still open came too early, and a relaunch must not hide it.
// Without such work Dispatch does not hold the verified close, so such a close is not premature, and
// it is still excluded: that close judged every configured check, so nothing is owed after it. A
// cancelled close, a fold among them, is excluded as HeldRetro excludes it.
//
// Only an attempt whose TeamIssue names the issue holds the check after the close: the done issue's
// daemon keeps the check's worker and relaunches it (INFRA-10393). A team of another issue holds the
// check as its outside task, whose daemon does not relaunch it on a closed source issue. An attempt
// whose TeamIssue is empty, which the rest of this package reads as the issue's own team, is refused
// here too: an own-team take records TeamIssue whenever the issue has a plan custody attempt
// (api/legion/task_take_authority.go), and the take of a retro after the close requires it as well
// (api/legion/workflow_tasks.go, held.TeamIssue == workflow.Issue).
func (w *TaskWorkflow) HeldProductionCheck(a *TaskAttempt) bool {
	if w.Open || w.closeDisposition != model.IssueCloseOrdinary || w.closeFoldedInto != "" ||
		a == nil || a.TeamIssue != w.Issue || !a.Current || w.RevokedByFold(a) || a.Report != nil {
		return false
	}
	if source, production := w.ProductionSource(a); !production || source == nil {
		return false
	}
	slot := w.Slot(a.TaskKey)
	return slot != nil && slot.Attempt == a.ID && slot.ClosedAt == nil && !slot.Cancelled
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

// ConvertedMergerHeadApproved reports whether the present head of the pull request at place holds
// the report of the producer whose result binds that pull request (MergeProducer): the head is the
// reported commit, or a merge of main that carries the report. The producer's pass must stand, as
// MergeEvidence asks: a stale pass offers the producer's task again, and two writers must not work
// on one branch. With no such producer, a producer whose pass does not stand, or a producer with
// no report, no head is approved.
func (w *TaskWorkflow) ConvertedMergerHeadApproved(place *report.Placement) bool {
	producer := w.MergeProducer(place.Repository, place.PullRequest)
	return producer != nil && producer.PassStands && w.pullHoldsReport(w.Pull(place.Repository, place.PullRequest), producer.Report)
}

func (w *TaskWorkflow) pullHoldsReport(pull *TaskPull, receipt *report.Receipt) bool {
	return pull != nil && receipt != nil && receipt.Commit != "" &&
		(pull.Head == receipt.Commit || slices.Contains(w.pullFacts(pull).carriedReceipts, receipt.ID))
}

func (w *TaskWorkflow) generatedInputs(duty generatedTask) ([]AttemptInput, bool) {
	task, source := w.generatedSource(duty)
	if source == nil || !source.PassStands && !source.Delivered {
		return nil, false
	}
	inputs := []AttemptInput{{Attempt: source.ID}}
	if duty.role == generatedProduction {
		return inputs, source.Delivered && w.Plan.ProductionCheckRole != ""
	}
	if source.Delivered {
		return inputs, duty.role == generatedRetro
	}
	pull := w.ReportedPull(source)
	if pull == nil && (ResultPullRequest(source) != nil || task.Merges == nil) ||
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
	for _, check := range checks {
		slot := w.Slot(check.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.TaskResultAttempt(slot)
		if a == nil || !a.PassStands || !w.reviewReadyForSuccessor(a) {
			return nil, false
		}
		if pull != nil && !w.pullHoldsReport(pull, a.Report) {
			return nil, false
		}
		inputs = append(inputs, AttemptInput{Attempt: a.ID})
		if check.Role != "acceptance" {
			for _, key := range a.Independent {
				independent[key] = true
			}
		}
	}
	for _, contribution := range included {
		if w.NeedsIndependentPass(contribution) && !independent[contribution.TaskKey()] {
			return nil, false
		}
	}
	return inputs, true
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
			if input != nil && !input.Delivered && PlanTask(input.Definition).ProducesWork() && !w.SeparatelyMerges(PlanTask(input.Definition)) {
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
// carry of its receipt, with no joined approval there. The gate records such a carry at a merge of
// the base while a check waits for its decider (R41), so the gate runs again on the next owed mark
// and records the approval once every check passes there.
func (w *TaskWorkflow) AwaitsJoinedApproval(source *TaskAttempt, pull *TaskPull) bool {
	return source.Report != nil && pull.Head != source.Report.Commit && len(w.MergeContributors(source)) > 1 &&
		slices.Contains(w.pullFacts(pull).carriedReceipts, source.Report.ID) && !w.HasJoinedApproval(pull, source.Report.ID)
}

// forwardMergeAwaitsDecisions applies R41 to the merger's check hold (PullChecksAllowMerge). With
// DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, after a merge of the base into the pull request,
// Dispatch counts no pass at an earlier head by itself: a check that CI does not run holds no
// result at the new head until its decider records a new result or a carry (result-carries), and
// the merger is that decider when it made the merge. So once the gate proved that the source's
// receipt carries to this head (carriedReceipts) and either recorded the source's joined approval
// there or kept its carry while such checks wait (keptReceipts), a scoped check with no CI case and
// no result here does not hold the merger, also after a handoff or a restart: the merger gets its
// task and can record the decision. The gate fails that check at this head and records no joined
// approval until every check passed, so the protected write waits; with the setting on, the merge
// bot's interim waiver of a check that names no branch and holds no result (NoBranchNoResult) no
// longer lets such a check through either. The gate keeps a carry only with the setting on; with
// it off, the rule needs the joined approval (R27). A recorded failure, a CI check that did not
// pass, and a scope not yet published for this head still hold the merger.
func (w *TaskWorkflow) forwardMergeAwaitsDecisions(source *TaskAttempt, pull *TaskPull) bool {
	facts := w.pullFacts(pull)
	if source.Report == nil || pull.Head == source.Report.Commit || !slices.Contains(facts.carriedReceipts, source.Report.ID) ||
		!w.HasJoinedApproval(pull, source.Report.ID) && !slices.Contains(facts.keptReceipts, source.Report.ID) {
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
		if !w.SeparatelyMerges(source) {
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
		for _, id := range taskNeeds(task) {
			if input, ok := byID[id]; ok && !workflow.SeparatelyMerges(input) {
				add(input)
			}
		}
		for _, need := range task.QualifiedNeeds {
			if need.Issue == plan.Issue {
				if input := plan.TaskByKey(need.TaskKey); input != nil && !workflow.SeparatelyMerges(*input) {
					add(*input)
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
		if task.ID == source.ID || !task.Checking() {
			continue
		}
		if slices.ContainsFunc(task.Attests, func(id string) bool { return included[id] }) ||
			task.Role == "acceptance" && acceptanceNeedsMerge(task, byID, included) {
			checks = append(checks, task)
		}
	}
	return contributions, checks
}

func acceptanceNeedsMerge(acceptance PlanTask, byID map[string]PlanTask, included map[string]bool) bool {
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
		for _, id := range taskNeeds(task) {
			if included[id] || byID[id].Checking() && needs(byID[id]) {
				return true
			}
		}
		return false
	}
	return needs(acceptance)
}
