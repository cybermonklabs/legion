package workflowstore

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
)

// The kinds of MissingEvidence. Each kind is the word that the merge gate's Failing list uses for it.
const (
	MissingPullRequestBinding = "task_pull_request_binding"
	MissingDeliveryHead       = "task_delivery_head"
	MissingTaskCheck          = "task_check"
	MissingIndependentPass    = "independent_pass"
	MissingJoinedInput        = "joined_input"
	MissingJoinedMergeContent = "joined_merge_content"
	// MissingInvalidEvidence stands in for an item whose kind is not one of the kinds above, or
	// that lacks an ID its kind requires. Its Failing word fails the merge gate.
	MissingInvalidEvidence = "invalid_evidence"
)

// MissingEvidence is one item of evidence that the merge of a task's pull request does not have (R24).
// Detail explains a known cause in the merge refusal. It leaves the Failing word unchanged.
// Task is the stable key of the task that the item names. Input is the key of the task whose work
// an independent_pass or joined_input item is about. Slug is the plan id that the Failing word
// names. Expected is the revision that the evidence must be for. Found is the revision of the
// evidence that the decision read. Each field is empty when it has no value. Build an item only
// with the constructor of its kind (NewMissingBinding and the others), and pass a list through
// ValidMissingEvidence before it reaches a reader:
//
//   - task_pull_request_binding: no single current task binds the pull request, or its pass does not
//     stand. Task is the bound task when one is bound. The revisions are empty.
//   - task_delivery_head: Expected is the head that is judged. Found is the commit that the
//     delivery task reported.
//   - task_check: Expected is the head, or the joined head for a check of joined inputs. Found
//     is the commit that the check reported.
//   - independent_pass: Found is the commit of a standing pass by an independent agent that did
//     not count, or empty when there is no such pass. Task is the delivery task. For the delivery
//     task's own work, Input is that task too and Expected is the head. For a joined input, Input
//     is the input and Expected is the input's current commit; Slug stays the input's id, so the
//     Failing word stays independent_pass:<input>.
//   - joined_input: Expected is the commit that the input reported. Found is the joined head that
//     does not hold it.
//   - joined_merge_content: Expected is the head. Found is the joined head.
//   - invalid_evidence: Invalid says what made the item it stands for invalid. The other fields
//     are that item's.
type MissingEvidence struct {
	Kind     string
	Task     string
	Input    string
	Slug     string
	Expected string
	Found    string
	Invalid  string
	Detail   string
}

// NewMissingBinding is the task_pull_request_binding item. task is the bound task, or "" when no
// single current task binds the pull request.
func NewMissingBinding(task string) MissingEvidence {
	return checkedEvidence(MissingEvidence{Kind: MissingPullRequestBinding, Task: task})
}

// NewMissingDeliveryHead is the task_delivery_head item of the delivery task.
func NewMissingDeliveryHead(task, expected, found string) MissingEvidence {
	return checkedEvidence(MissingEvidence{Kind: MissingDeliveryHead, Task: task, Expected: expected, Found: found})
}

// NewMissingTaskCheck is the task_check item of the check task with plan id slug.
func NewMissingTaskCheck(task, slug, expected, found string) MissingEvidence {
	return checkedEvidence(MissingEvidence{Kind: MissingTaskCheck, Task: task, Slug: slug, Expected: expected, Found: found})
}

// NewMissingIndependentPass is the independent_pass item of the work of input, which has plan id
// slug, in the delivery of task.
func NewMissingIndependentPass(task, input, slug, expected, found string) MissingEvidence {
	return checkedEvidence(MissingEvidence{Kind: MissingIndependentPass, Task: task, Input: input, Slug: slug, Expected: expected, Found: found})
}

// NewMissingJoinedInput is the joined_input item of input, which has plan id slug, in the delivery
// of task.
func NewMissingJoinedInput(task, input, slug, expected, found string) MissingEvidence {
	return checkedEvidence(MissingEvidence{Kind: MissingJoinedInput, Task: task, Input: input, Slug: slug, Expected: expected, Found: found})
}

// NewMissingJoinedMergeContent is the joined_merge_content item of the delivery task.
func NewMissingJoinedMergeContent(task, expected, found string) MissingEvidence {
	return checkedEvidence(MissingEvidence{Kind: MissingJoinedMergeContent, Task: task, Expected: expected, Found: found})
}

// Problem says what makes the item invalid: a kind that is not declared, or an ID that its kind
// requires and that is empty. It is "" for a valid item.
func (m MissingEvidence) Problem() string {
	var lacks []string
	need := func(name, value string) {
		if value == "" {
			lacks = append(lacks, name)
		}
	}
	switch m.Kind {
	case MissingPullRequestBinding:
	case MissingDeliveryHead, MissingJoinedMergeContent:
		need("Task", m.Task)
		need("Expected", m.Expected)
		need("Found", m.Found)
	case MissingTaskCheck:
		need("Task", m.Task)
		need("Slug", m.Slug)
	case MissingIndependentPass, MissingJoinedInput:
		need("Task", m.Task)
		need("Input", m.Input)
		need("Slug", m.Slug)
	case MissingInvalidEvidence:
		need("Invalid", m.Invalid)
	default:
		return "the kind " + strconv.Quote(m.Kind) + " is not declared"
	}
	if len(lacks) == 0 {
		return ""
	}
	return m.Kind + " lacks " + strings.Join(lacks, ", ")
}

// checkedEvidence returns item when it is valid, and else the invalid_evidence item that stands
// for it.
func checkedEvidence(item MissingEvidence) MissingEvidence {
	problem := item.Problem()
	if problem == "" {
		return item
	}
	item.Kind, item.Invalid = MissingInvalidEvidence, problem
	return item
}

// ValidMissingEvidence returns items, in their order, with each invalid item replaced by the
// invalid_evidence item that stands for it. So an item of a kind that is not declared, or one
// that lacks an ID its kind requires, reaches no reader, and the list stays as long as items:
// an invalid item still fails the gate. It is nil when items is nil.
func ValidMissingEvidence(items []MissingEvidence) []MissingEvidence {
	if items == nil {
		return nil
	}
	valid := make([]MissingEvidence, len(items))
	for i, item := range items {
		valid[i] = checkedEvidence(item)
	}
	return valid
}

// FailingName is the item's word in the merge gate's Failing list.
func (m MissingEvidence) FailingName() string {
	switch m.Kind {
	case MissingTaskCheck, MissingIndependentPass, MissingJoinedInput:
		return m.Kind + ":" + m.Slug
	}
	return m.Kind
}

// FailingNames is the Failing view of items, in their order. It is nil when there are no items.
func FailingNames(items []MissingEvidence) []string {
	var names []string
	for _, item := range items {
		names = append(names, item.FailingName())
	}
	return names
}

// JoinedContentScope is one joined input commit and the base on which it was reviewed.
type JoinedContentScope struct {
	Base   string `json:"base"`
	Commit string `json:"commit"`
}

// JoinedMergeProof is the joined scopes and the root tree of the protected merge candidate that holds them.
type JoinedMergeProof struct {
	Scopes []JoinedContentScope `json:"scopes"`
	Tree   string               `json:"tree"`
}

// MergeEvidenceReads answers the revision questions that the snapshot cannot answer.
type MergeEvidenceReads interface {
	// Carries reports whether the accepted commit from carries to head across merges of the base only.
	Carries(ctx context.Context, from, head string) (bool, error)
	// JoinedContains reports whether joinedHead keeps the component commit that was reviewed on base.
	JoinedContains(ctx context.Context, base, joinedHead, commit string) (bool, error)
	// JoinedTree returns the root tree of the protected merge candidate of the pull request at head when
	// it holds every scope of joinedHead, and "" when it does not.
	JoinedTree(ctx context.Context, head, joinedHead string, scopes []JoinedContentScope) (string, error)
}

// MergeEvidence is the decision on the task evidence of one pull request at one head.
// Producer is nil when the decision stopped at the binding or at the delivery head; Basis is then
// empty. Basis is what the decision was made from, with the identity of each report it used.
type MergeEvidence struct {
	Head        string
	Producer    *TaskAttempt
	Accepted    bool
	Missing     []MissingEvidence
	Carried     []string
	ForwardFrom string
	JoinedProof *JoinedMergeProof
	Basis       MergeEvidenceBasis
}

// DecidingReport is the identity of one report that a decision used: the task and the attempt that
// made it, its receipt, the revision it names, its launch, and whether that launch had ended when
// the decision read it. Pass is true when the decision counted the report as a standing pass.
type DecidingReport struct {
	Task        string
	Attempt     string
	Receipt     string
	Commit      string
	Launch      uint64
	LaunchEnded bool
	Pass        bool
}

// MergeEvidenceBasis is what a decision on the task evidence of one pull request was made from:
// the issue and its revision and selected plan in the snapshot it read, the pull request as that
// snapshot held it, the report of the delivery task (Producer), each other report it counted as a
// pass (Reports), the dependency results of other issues that the attempts of those reports were
// granted on (Dependencies), and the issues whose owners a write that depends on the decision
// locks (Owners, MergeEvidenceOwners).
type MergeEvidenceBasis struct {
	Issue              string
	Revision           int64
	Plan               *Plan
	Pull               TaskPull
	Producer           DecidingReport
	Reports            []DecidingReport
	Dependencies       []TaskDependencyResult
	MergePrerequisites []TaskDependencyResult
	Owners             []string
}

// EvidenceBasis is the basis of a decision on w about the pull request repo#number. Its producer is
// the attempt that binds the pull request (MergeProducer), and its passes are the reports receipts.
// A receipt that no attempt of w holds stays in the basis, so the basis never stands.
func (w *TaskWorkflow) EvidenceBasis(repo string, number int, receipts []string) MergeEvidenceBasis {
	basis := w.pullBasis(repo, number, w.MergeProducer(repo, number))
	for _, id := range receipts {
		pass := DecidingReport{Receipt: id, Pass: true}
		if i := slices.IndexFunc(w.Attempts, func(a TaskAttempt) bool { return a.Report != nil && a.Report.ID == id }); i >= 0 {
			pass = decidingReport(&w.Attempts[i], true)
		}
		if !slices.Contains(basis.Reports, pass) {
			basis.Reports = append(basis.Reports, pass)
		}
	}
	return w.withOwners(basis)
}

// DeliveredEvidenceBasis is the basis of a decision on w about the delivered pull request pull,
// made from the report of producer alone.
func (w *TaskWorkflow) DeliveredEvidenceBasis(pull TaskPull, producer *TaskAttempt) MergeEvidenceBasis {
	return w.withOwners(w.pullBasis(pull.Repository, pull.Number, producer))
}

func (w *TaskWorkflow) pullBasis(repo string, number int, producer *TaskAttempt) MergeEvidenceBasis {
	basis := MergeEvidenceBasis{Issue: w.Issue, Revision: w.Revision, Plan: w.Plan, Pull: TaskPull{Repository: repo, Number: number},
		Producer: decidingReport(producer, false)}
	if pull := w.Pull(repo, number); pull != nil {
		basis.Pull = *pull
	}
	if producer != nil {
		if task := w.Plan.TaskByKey(producer.TaskKey); task != nil {
			if merge := w.Plan.MergeTaskFor(*task); merge != nil {
				basis.MergePrerequisites, _ = w.DependencyInputs(*merge)
			}
		}
	}
	return basis
}

func (w *TaskWorkflow) withOwners(basis MergeEvidenceBasis) MergeEvidenceBasis {
	basis.Dependencies = evidenceDependencies(w.decidingAttempts(basis))
	basis.Owners = w.MergeEvidenceOwners(basis)
	return basis
}

// decidingAttempts returns the attempts of w that hold the reports of basis, the producer first.
func (w *TaskWorkflow) decidingAttempts(basis MergeEvidenceBasis) []*TaskAttempt {
	var attempts []*TaskAttempt
	for _, report := range append([]DecidingReport{basis.Producer}, basis.Reports...) {
		if a := w.Attempt(report.Attempt); a != nil && !slices.Contains(attempts, a) {
			attempts = append(attempts, a)
		}
	}
	return attempts
}

// evidenceDependencies is the union, in order, of the dependency results of other issues that
// attempts were granted on (a child task's ready result among them).
func evidenceDependencies(attempts []*TaskAttempt) []TaskDependencyResult {
	var results []TaskDependencyResult
	for _, a := range attempts {
		for _, input := range a.Definition.DependencyInputs {
			if !slices.Contains(results, input) {
				results = append(results, input)
			}
		}
	}
	return results
}

// MergeEvidenceOwners returns, sorted, the issues whose owners a write that depends on the decision
// on basis locks (store.LockOwners of store.IssueOwner of each): the issue of w, and each issue that
// a deciding report depends on as w holds it now. Those are the issues named by a dependency result
// its attempt was granted on, by a qualified need of its task in the selected plan, and by a
// current dependency result of that task: a child whose ready result a parent's task uses, and the
// joined inputs' children too, since the joined inputs' passes are deciding reports.
func (w *TaskWorkflow) MergeEvidenceOwners(basis MergeEvidenceBasis) []string {
	owners := []string{w.Issue}
	add := func(issue string) {
		if issue != "" && !slices.Contains(owners, issue) {
			owners = append(owners, issue)
		}
	}
	for _, input := range basis.MergePrerequisites {
		add(input.Issue)
	}
	for _, a := range w.decidingAttempts(basis) {
		for _, input := range a.Definition.DependencyInputs {
			add(input.Issue)
		}
		if w.Plan == nil {
			continue
		}
		if task := w.Plan.TaskByKey(a.TaskKey); task != nil {
			for _, need := range task.QualifiedNeeds {
				add(need.Issue)
			}
			inputs, _ := w.DependencyInputs(*task)
			for _, input := range inputs {
				add(input.Issue)
			}
		}
	}
	slices.Sort(owners)
	return owners
}

func decidingReport(a *TaskAttempt, pass bool) DecidingReport {
	if a == nil {
		return DecidingReport{}
	}
	identity := DecidingReport{Task: a.TaskKey, Attempt: a.ID, Pass: pass}
	if a.Report != nil {
		identity.Receipt, identity.Commit, identity.Launch = a.Report.ID, a.Report.Commit, a.Report.Launch
		i := slices.IndexFunc(a.Launches, func(launch AttemptLaunch) bool { return uint64(launch.Number) == a.Report.Launch })
		identity.LaunchEnded = i >= 0 && (a.Launches[i].Retired || a.Launches[i].EndedAt != nil)
	}
	return identity
}

// MergeEvidenceStands reports whether w still holds all that the decision on basis was made from.
// Read w under the issue owner's lock (store.LockOwners of store.IssueOwner) in the transaction
// that writes. The decision read its snapshot and GitHub outside that transaction, so each write
// that depends on it calls MergeEvidenceStands first and writes nothing when it answers false.
// It compares:
//   - the issue revision. Every event of the issue moves it. The versions of the Verification
//     document (artifact.version) and the check results that the decision's verification used are
//     events of the issue, so an equal revision also confirms them;
//   - the selected plan, whole (SameSelectedTaskPlan), because a plan write moves no revision;
//   - the pull request's head, base, state, merge, protection and head repository, because a
//     write to the pull request's head row moves no revision;
//   - the producer's report by attempt, receipt and revision. For an open pull request, the
//     producer must still be the one attempt that binds it (MergeProducer), and its pass must stand;
//   - each report in Reports by attempt, receipt, revision and launch: its pass must still stand,
//     its task must not be cancelled, and its launch must not have ended since the decision;
//   - the dependency results of other issues that the deciding attempts were granted on, by issue,
//     task, attempt and revision. That those results are still current is part of the standing
//     checked above (PassStands through InputsCurrent and DependencyBasisCurrent), the same
//     standing the decision used. A child's correction need not move a revision of this issue, so
//     the caller also holds the lock of each owner in basis.Owners, and the held workflow reads
//     the child's stored rows under that lock (ReadTaskWorkflow resolves them).
func (w *TaskWorkflow) MergeEvidenceStands(basis MergeEvidenceBasis) bool {
	if !w.Open || w.Issue != basis.Issue || w.Revision != basis.Revision || !SameSelectedTaskPlan(w.Plan, basis.Plan) {
		return false
	}
	pull := w.Pull(basis.Pull.Repository, basis.Pull.Number)
	if pull == nil || pull.Head != basis.Pull.Head || pull.Base != basis.Pull.Base || pull.State != basis.Pull.State ||
		pull.Merge != basis.Pull.Merge || pull.Protected != basis.Pull.Protected ||
		!strings.EqualFold(pull.HeadRepository, basis.Pull.HeadRepository) {
		return false
	}
	if basis.Producer.Attempt == "" || !w.holdsReport(basis.Producer) {
		return false
	}
	if pull.State == "open" {
		source := w.MergeProducer(pull.Repository, pull.Number)
		if source == nil || source.ID != basis.Producer.Attempt || !source.PassStands {
			return false
		}
		if task := w.Plan.TaskByKey(source.TaskKey); task != nil {
			if merge := w.Plan.MergeTaskFor(*task); merge != nil {
				inputs, ready := w.DependencyInputs(*merge)
				if _, local := w.CurrentInputs(*merge); !local || !ready || !slices.Equal(inputs, basis.MergePrerequisites) {
					return false
				}
			}
		}
	}
	for _, report := range basis.Reports {
		if !w.holdsReport(report) {
			return false
		}
	}
	return slices.Equal(evidenceDependencies(w.decidingAttempts(basis)), basis.Dependencies)
}

// holdsReport reports whether the attempt of want still holds that report. For a pass, the pass
// must still stand, its task must not be cancelled, and its launch must be as the decision read it.
func (w *TaskWorkflow) holdsReport(want DecidingReport) bool {
	a := w.Attempt(want.Attempt)
	if a == nil {
		return false
	}
	got := decidingReport(a, want.Pass)
	if !want.Pass {
		got.LaunchEnded = want.LaunchEnded
	}
	if got != want {
		return false
	}
	if !want.Pass {
		return true
	}
	slot := w.Slot(a.TaskKey)
	return a.PassStands && slot != nil && !slot.Cancelled
}

// SameSelectedTaskPlan reports whether the issue still selects the exact task plan prior. A task
// plan's plan.recorded event has no owner and moves no issue's last_seq, so the workflow's Revision
// does not show a plan write. A newly selected plan, a new version of the selected plan, and a
// write at the same version that fills task metadata or sets the production check role (PutPlan)
// each leave Revision as it was. So the whole plan is compared: its id, generation, document,
// group, production check role and tasks.
func SameSelectedTaskPlan(held, prior *Plan) bool {
	return held.TaskForm() && prior.TaskForm() && reflect.DeepEqual(held, prior)
}

// NeedsIndependentPass reports whether R24 requires a standing independent pass for the task's work.
// R19's third group (owner-alone) waives the independent pass.
func (w *TaskWorkflow) NeedsIndependentPass(task PlanTask) bool {
	return task.ProducesWork() && w.Plan.Group != "owner-alone"
}

// MergeProducer returns the unique current result that binds the pull and merges separately.
// A migrated attester can share its pull with the nonmerging results it originally attested.
func (w *TaskWorkflow) MergeProducer(repo string, number int) *TaskAttempt {
	producer := w.pullProducer(repo, number)
	if producer == nil {
		return w.migratedAttesterMergeProducer(repo, number)
	}
	if _, merges := w.resultPullBinding(producer, repo, number); !merges {
		return nil
	}
	return producer
}

// OwnsMergeDuty reports whether the attempt's selected result is the sole merge binding for this pull.
func (w *TaskWorkflow) OwnsMergeDuty(attempt *TaskAttempt, pull *TaskPull) bool {
	if attempt == nil || pull == nil {
		return false
	}
	result := ResultPullRequest(attempt)
	if result == nil || w.MergeProducer(pull.Repository, pull.Number) != attempt {
		return false
	}
	facts := w.pullFacts(pull)
	if identity := w.savedResultPullIdentity(attempt); identity.Known() {
		return identity.RepositoryID == facts.repositoryID && identity.PullID == facts.pullRequestID
	}
	return resultNamesPull(attempt, pull.Repository, pull.Number) && result.MatchesIdentity(facts.repositoryID, facts.pullRequestID)
}

// OwedJoinedMergeSource returns the one report whose recorded joined approval still needs landing evidence.
func (w *TaskWorkflow) OwedJoinedMergeSource(pull *TaskPull) *TaskAttempt {
	facts := w.pullFacts(pull)
	var source *TaskAttempt
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !w.JoinedDeliveryOwed(pull, a.Report) {
			continue
		}
		identity := w.savedResultPullIdentity(a)
		if identity.Known() && (identity.RepositoryID != facts.repositoryID || identity.PullID != facts.pullRequestID) {
			continue
		}
		if source != nil {
			return nil
		}
		source = a
	}
	return source
}

func (w *TaskWorkflow) attesterOwnsOutput(attempt *TaskAttempt, pull *TaskPull) bool {
	if attempt == nil || !attesterReportedPull(attempt) || !w.OwnsMergeDuty(attempt, pull) {
		return false
	}
	output := w.savedResultPullIdentity(attempt)
	if !output.Known() {
		return false
	}
	return !slices.ContainsFunc(attempt.Inputs, func(edge AttemptInput) bool {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil {
			return false
		}
		identity := w.savedResultPullIdentity(input)
		return identity == output ||
			resultNamesPull(input, pull.Repository, pull.Number)
	})
}

func attesterReportedPull(attempt *TaskAttempt) bool {
	return attempt.Definition.Check == nil && len(attempt.Definition.Attests) != 0 &&
		attempt.Report != nil && attempt.Report.PullRequest != nil
}

func (w *TaskWorkflow) suppliesPullOutput(attempt *TaskAttempt, pull *TaskPull) bool {
	return attempt != nil && (w.TaskForAttempt(attempt).ProducesWork() || w.attesterOwnsOutput(attempt, pull))
}

func (w *TaskWorkflow) migratedAttesterMergeProducer(repo string, number int) *TaskAttempt {
	if w.Plan == nil || w.Plan.MergeMode == ExplicitMerges || w.Plan.LegacyMergeSlots == nil {
		return nil
	}
	facts := w.pullFacts(w.Pull(repo, number))
	target := ReportPullIdentity{RepositoryID: facts.repositoryID, PullID: facts.pullRequestID}
	var producer *TaskAttempt
	var inputs []*TaskAttempt
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if !w.currentResultBindsPullIdentity(attempt, repo, number, target) {
			continue
		}
		_, merges := w.resultPullBinding(attempt, repo, number)
		if !merges {
			inputs = append(inputs, attempt)
			continue
		}
		if producer != nil || w.Plan.LegacyMergeSlots[attempt.TaskKey] != "" {
			return nil
		}
		producer = attempt
	}
	if producer == nil {
		return nil
	}
	identity := w.savedResultPullIdentity(producer)
	for _, input := range inputs {
		launch := reportingTaskLaunch(input)
		if launch == nil || !input.Report.ForLaunch(w.Issue, input.ID, uint64(launch.Number), launch.Session) ||
			w.savedResultPullIdentity(input) != identity || !slices.ContainsFunc(producer.Inputs, func(edge AttemptInput) bool {
			return edge.Attests && edge.Attempt == input.ID
		}) {
			return nil
		}
	}
	return producer
}

func (w *TaskWorkflow) pullProducer(repo string, number int) *TaskAttempt {
	facts := w.pullFacts(w.Pull(repo, number))
	identity := ReportPullIdentity{RepositoryID: facts.repositoryID, PullID: facts.pullRequestID}
	var producer *TaskAttempt
	for i := range w.Attempts {
		a := &w.Attempts[i]
		if !w.currentResultBindsPullIdentity(a, repo, number, identity) {
			continue
		}
		if producer != nil {
			return nil
		}
		producer = a
	}
	return producer
}

func (w *TaskWorkflow) currentResultBindsPull(attempt *TaskAttempt, repository string, number int) bool {
	return w.TaskResultAttempt(w.Slot(attempt.TaskKey)) == attempt && w.resultBindsPull(attempt, repository, number)
}

func (w *TaskWorkflow) currentResultBindsPullIdentity(attempt *TaskAttempt, repository string, number int, identity ReportPullIdentity) bool {
	if w.currentResultBindsPull(attempt, repository, number) {
		return true
	}
	result := ResultPullRequest(attempt)
	return result != nil && identity.Known() && w.savedResultPullIdentity(attempt) == identity &&
		w.currentResultBindsPull(attempt, result.Repository, result.Number)
}

func (w *TaskWorkflow) competingPullBindingDetail(repository string, number int, head string) string {
	pull := w.Pull(repository, number)
	if w.Plan == nil || pull == nil || pull.Head != head {
		return ""
	}
	target := ReportPullIdentity{RepositoryID: pull.RepositoryID, PullID: pull.PullID}
	if !target.Known() {
		return ""
	}
	var names []string
	for _, task := range w.Plan.Tasks {
		attempt := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		if attempt != nil && w.currentResultBindsPullIdentity(attempt, repository, number, target) && w.savedResultPullIdentity(attempt) == target {
			names = append(names, task.ID)
		}
	}
	if len(names) < 2 || w.migratedAttesterMergeProducer(repository, number) != nil {
		return ""
	}
	slices.Sort(names)
	return fmt.Sprintf("Tasks %s bind the same pull request %s#%d. %s", strings.Join(names, ", "), repository, number, singleTaskMergeRemedy)
}

// MergeBindingRefusals reports definite competing bindings on this issue's current open pulls.
func (w *TaskWorkflow) MergeBindingRefusals() []string {
	var refusals []string
	for i := range w.PullRequests {
		pull := &w.PullRequests[i]
		if pull.State != "open" || w.Pull(pull.Repository, pull.Number) != pull {
			continue
		}
		if detail := w.competingPullBindingDetail(pull.Repository, pull.Number, pull.Head); detail != "" {
			refusals = append(refusals, detail)
		}
	}
	slices.Sort(refusals)
	return refusals
}

func (w *TaskWorkflow) savedResultPullIdentity(attempt *TaskAttempt) ReportPullIdentity {
	state := w.byAttempt[attempt.ID]
	identity := ReportPullIdentity{RepositoryID: state.pullRepositoryID, PullID: state.pullRequestID}
	if identity.Known() {
		return identity
	}
	launch := reportingTaskLaunch(attempt)
	if launch != nil && resultPullMatchesPlacement(ResultPullRequest(attempt), launch.Placement) {
		return ReportPullIdentity{RepositoryID: launch.Placement.RepositoryID, PullID: launch.Placement.PullID}
	}
	return ReportPullIdentity{}
}

func resultPullMatchesPlacement(pull *report.ResultPullRequest, placement *report.Placement) bool {
	return pull != nil && placement != nil && pull.Number == placement.PullRequest &&
		strings.EqualFold(pull.Repository, placement.Repository) && pull.MatchesIdentity(placement.RepositoryID, placement.PullID)
}

func (w *TaskWorkflow) resultBindsPull(a *TaskAttempt, repo string, number int) bool {
	binds, _ := w.resultPullBinding(a, repo, number)
	return binds
}

func (w *TaskWorkflow) resultPullBinding(a *TaskAttempt, repo string, number int) (binds, merges bool) {
	if a == nil || a.Report == nil {
		return false, false
	}
	slot, selected := w.Slot(a.TaskKey), w.Plan.TaskByKey(a.TaskKey)
	if slot == nil || slot.Serves != nil || selected == nil {
		return false, false
	}
	definition := w.resultMergeTask(a, selected)
	if definition.Check != nil {
		return false, false
	}
	merges = w.SeparatelyMerges(definition)
	if w.Plan.MergeMode == ExplicitMerges && merges {
		if (!definition.ProducesWork() && selected.PullRequest == 0 && !attesterReportedPull(a)) || ResultPullRequest(a) == nil {
			return false, false
		}
		exact := w.resultPullIsCurrent(a, repo, number)
		return exact, exact
	}
	if !merges && w.Plan.MergeMode != ExplicitMerges && w.Plan.LegacyMergeSlots != nil && len(selected.Attests) != 0 {
		if w.migratedAttesterMergeStands(a, definition) {
			exact := w.resultPullIsCurrent(a, repo, number)
			return exact, exact
		}
		if !definition.ProducesWork() {
			return false, false
		}
	}
	binds = resultNamesPull(a, repo, number) && definition.canBindResultPull() && (merges || a.Report.PullRequest != nil)
	return binds, merges
}

func (w *TaskWorkflow) resultPullIsCurrent(attempt *TaskAttempt, repo string, number int) bool {
	current := w.pullFacts(w.Pull(repo, number))
	original := w.pullFacts(w.DeliveryPull(attempt))
	return current.latest && current.repositoryID > 0 && current.pullRequestID > 0 &&
		original.repositoryID == current.repositoryID && original.pullRequestID == current.pullRequestID
}

func (task PlanTask) canBindResultPull() bool {
	return task.ProducesWork() || task.Merges != nil && *task.Merges
}

func resultNamesPull(a *TaskAttempt, repo string, number int) bool {
	if a == nil {
		return false
	}
	pull := ResultPullRequest(a)
	return pull != nil && pull.Number == number && strings.EqualFold(pull.Repository, repo)
}

func mergeResultMatchesPlacement(a *TaskAttempt, pull *report.ResultPullRequest) bool {
	launch := reportingTaskLaunch(a)
	if launch == nil || !resultPullMatchesPlacement(pull, launch.Placement) {
		return false
	}
	return a.Report.PullRequest != nil ||
		launch.RoleType != "testing" && !report.IsReviewTaskRole("", launch.RoleType)
}

func (w *TaskWorkflow) resultMergeTask(a *TaskAttempt, selected *PlanTask) PlanTask {
	definition := w.TaskForAttempt(a)
	definition.ID, definition.SlotKey, definition.Merges = selected.ID, selected.TaskKey(), selected.Merges
	if len(definition.Attests) != 0 && definition.Merges != nil && *definition.Merges {
		pull := ResultPullRequest(a)
		if pull == nil || !mergeResultMatchesPlacement(a, pull) && !slices.ContainsFunc(a.Inputs, func(input AttemptInput) bool {
			return input.Attests && resultNamesPull(w.Attempt(input.Attempt), pull.Repository, pull.Number)
		}) {
			definition.Merges = nil
		}
	}
	return definition
}

// MergeEvidence decides whether the task evidence lets the pull request merge at head (R24). It
// returns an item in Missing for each missing piece of evidence. When it does not know which task
// binds the pull request, Missing has a task_pull_request_binding item, so Missing is never empty
// for an unknown binding. The independent pass of a task comes only from TaskAttempt.Independent,
// which applies the author rule (IndependentOf). NeedsIndependentPass applies the R19 waiver.
// Each item comes from the constructor of its kind. The decision reads only w and reads, and
// writes nothing. A write that depends on it calls MergeEvidenceStands on its Basis first.
func (w *TaskWorkflow) MergeEvidence(ctx context.Context, reads MergeEvidenceReads, head, repo, base string, number int) (MergeEvidence, error) {
	decided := MergeEvidence{Head: head}
	producer := w.MergeProducer(repo, number)
	if producer == nil || !producer.PassStands {
		var task string
		if producer != nil {
			task = producer.TaskKey
		}
		decided.Missing = []MissingEvidence{NewMissingBinding(task)}
		if producer == nil {
			decided.Missing[0].Detail = w.competingPullBindingDetail(repo, number, head)
		}
		return decided, nil
	}
	if task := w.Plan.TaskByKey(producer.TaskKey); task != nil {
		if merge := w.Plan.MergeTaskFor(*task); merge != nil {
			if _, ready := w.CurrentInputs(*merge); !ready {
				decided.Missing = []MissingEvidence{NewMissingTaskCheck(merge.TaskKey(), merge.ID, head, "")}
				return decided, nil
			}
		}
	}
	contributors := w.MergeContributors(producer)
	joinedHead := producer.Report.Commit
	type checkHead struct {
		commit string
		base   string
		joined bool
	}
	compared := make(map[checkHead]bool)
	var carried, deciding []string
	var joinedScopes []JoinedContentScope
	carries := func(a *TaskAttempt, component bool) (bool, error) {
		if a == nil || !a.PassStands || a.Report == nil || !commitid.Valid(checkedCommit(a)) {
			return false, nil
		}
		if !component && checkedCommit(a) == head {
			deciding = append(deciding, a.Report.ID)
			return true, nil
		}
		checked := checkHead{commit: checkedCommit(a), base: base, joined: component}
		if component {
			launch := reportLaunch(a, repo)
			if launch == nil || !commitid.Valid(launch.ReviewBase) {
				return false, nil
			}
			checked.base = launch.ReviewBase
			scope := JoinedContentScope{Base: checked.base, Commit: checked.commit}
			if !slices.Contains(joinedScopes, scope) {
				joinedScopes = append(joinedScopes, scope)
			}
		}
		pass, known := compared[checked]
		if !known {
			var err error
			if component {
				pass, err = reads.JoinedContains(ctx, checked.base, joinedHead, checked.commit)
			} else {
				pass, err = reads.Carries(ctx, checked.commit, head)
			}
			if err != nil {
				return false, err
			}
			compared[checked] = pass
		}
		if pass {
			deciding = append(deciding, a.Report.ID)
			if !slices.Contains(carried, a.Report.ID) {
				carried = append(carried, a.Report.ID)
			}
		}
		return pass, nil
	}
	if pass, err := carries(producer, false); err != nil || !pass {
		decided.Missing = []MissingEvidence{NewMissingDeliveryHead(producer.TaskKey, head, producer.Report.Commit)}
		return decided, err
	}
	accepted := true
	componentPass := make(map[string]bool, len(contributors)-1)
	for _, task := range w.Plan.Tasks {
		input := contributors[task.TaskKey()]
		if input == nil || input == producer || reportLaunch(input, repo) == nil {
			continue
		}
		pass, err := carries(input, true)
		if err != nil {
			return MergeEvidence{}, err
		}
		componentPass[input.TaskKey] = pass
	}
	passed := make(map[string]bool, len(contributors))
	unproved := make(map[string]string)
	unidentified := make(map[string]*TaskAttempt)
	var missing []MissingEvidence
	plannedChecks := w.MergePlanChecks(*w.Plan.TaskByKey(producer.TaskKey))
	contributed := make(map[string]bool, len(contributors))
	for _, task := range w.Plan.Tasks {
		contributed[task.ID] = contributors[task.TaskKey()] != nil
	}
	for _, task := range w.Plan.Tasks {
		if task.Check != nil || !task.Checking() {
			continue
		}
		slot := w.Slot(task.TaskKey())
		if slot == nil || slot.Cancelled {
			continue
		}
		a := w.TaskResultAttempt(slot)
		if task.Role == RoleAcceptance {
			if w.Plan.Group != "owner-alone" && (a == nil || a.LatestLaunch() == nil || a.LatestLaunch().Placement == nil ||
				a.LatestLaunch().Placement.PullRequest != number || !strings.EqualFold(a.LatestLaunch().Placement.Repository, repo)) &&
				!slices.ContainsFunc(plannedChecks, func(check PlanTask) bool { return check.TaskKey() == task.TaskKey() }) &&
				!acceptanceNeedsMerge(w.Plan, task, contributed) {
				continue
			}
			pass, err := carries(a, false)
			if err != nil {
				return MergeEvidence{}, err
			}
			accepted = accepted && pass
			continue
		}
		if !slices.ContainsFunc(task.Attests, func(name string) bool { return w.contributionNamed(contributors, name) }) {
			continue
		}
		component := w.checksJoinedComponents(a, producer, contributors, repo)
		ok, err := carries(a, component)
		if err != nil {
			return MergeEvidence{}, err
		}
		if !ok {
			expected, found := head, ""
			if component {
				expected = joinedHead
			}
			if a != nil && a.Report != nil {
				found = checkedCommit(a)
			}
			if a != nil && a.PassStands && a.Report != nil {
				for _, key := range a.Independent {
					unproved[key] = checkedCommit(a)
				}
			}
			missing = append(missing, NewMissingTaskCheck(task.TaskKey(), task.ID, expected, found))
			continue
		}
		for _, key := range a.Independent {
			if contributors[key] == producer || componentPass[key] {
				passed[key] = true
			} else {
				unproved[key] = checkedCommit(a)
			}
		}
		for _, edge := range a.Inputs {
			input := w.Attempt(edge.Attempt)
			if !edge.Attests || input == nil || contributors[input.TaskKey] == nil || slices.Contains(a.Independent, input.TaskKey) {
				continue
			}
			if _, missing := w.independentOf(a, input); missing != nil {
				unidentified[input.TaskKey] = missing
			}
		}
	}
	for _, task := range w.Plan.Tasks {
		key := task.TaskKey()
		if input := contributors[key]; w.suppliesPullOutput(input, w.Pull(repo, number)) {
			if w.Plan.Group != "owner-alone" && !passed[key] {
				expected := head
				if input != producer {
					expected = ""
					if input.Report != nil {
						expected = input.Report.Commit
					}
				}
				item := NewMissingIndependentPass(producer.TaskKey, key, task.ID, expected, unproved[key])
				if unknown := unidentified[key]; unknown != nil {
					missingFact := "the reporting launch has no saved agent key"
					if reportingTaskLaunch(unknown) == nil {
						missingFact = "the report's launch is missing"
					}
					item.Detail = fmt.Sprintf("Dispatch cannot establish the agent identity of task %s (attempt %s) because %s.", unknown.Task, unknown.ID, missingFact)
				}
				missing = append(missing, item)
			} else if input != producer && !componentPass[key] {
				var expected string
				if input.Report != nil {
					expected = input.Report.Commit
				}
				missing = append(missing, NewMissingJoinedInput(producer.TaskKey, key, task.ID, expected, joinedHead))
			}
		}
	}
	var joinedProof *JoinedMergeProof
	if accepted && len(missing) == 0 && len(joinedScopes) != 0 {
		tree, err := reads.JoinedTree(ctx, head, joinedHead, joinedScopes)
		if err != nil {
			return MergeEvidence{}, err
		}
		if tree == "" {
			missing = append(missing, NewMissingJoinedMergeContent(producer.TaskKey, head, joinedHead))
		} else {
			joinedProof = &JoinedMergeProof{Scopes: joinedScopes, Tree: tree}
		}
	}
	if len(carried) > 0 && !slices.Contains(carried, producer.Report.ID) {
		carried = append(carried, producer.Report.ID)
	}
	if joinedHead != head {
		decided.ForwardFrom = joinedHead
	}
	decided.Producer, decided.Accepted, decided.Missing = producer, accepted, missing
	decided.Carried, decided.JoinedProof = carried, joinedProof
	decided.Basis = w.EvidenceBasis(repo, number, deciding)
	return decided, nil
}

// checksJoinedComponents reports whether check attests only joined inputs of producer, each
// at the commit that the check reported.
func (w *TaskWorkflow) checksJoinedComponents(check, producer *TaskAttempt, contributors map[string]*TaskAttempt, repo string) bool {
	if reportLaunch(check, repo) == nil {
		return false
	}
	found := false
	for _, edge := range check.Inputs {
		if !edge.Attests {
			continue
		}
		source := w.Attempt(edge.Attempt)
		if source == nil || source == producer || contributors[source.TaskKey] != source ||
			reportLaunch(source, repo) == nil || source.Report.Commit != check.Report.Commit {
			return false
		}
		found = true
	}
	return found
}

// JoinedProofTask reports whether MergeEvidence can prove a launch of task against its review
// base: task is a joined input (it produces work that it does not merge itself, and another task
// that produces work needs or attests it: MergeContributors) or a check that attests one
// (checksJoinedComponents).
func (w *TaskWorkflow) JoinedProofTask(task PlanTask) bool {
	if w.Plan == nil {
		return false
	}
	joined := func(t PlanTask) bool {
		return t.ProducesWork() && !w.SeparatelyMerges(t) && slices.ContainsFunc(w.Plan.Tasks, func(other PlanTask) bool {
			return other.ID != t.ID && other.ProducesWork() && (slices.Contains(taskNeeds(other), t.ID) || slices.Contains(other.Attests, t.ID) ||
				slices.ContainsFunc(other.QualifiedNeeds, func(need TaskNeed) bool { return need.Issue == w.Plan.Issue && need.TaskKey == t.TaskKey() }))
		})
	}
	return joined(task) || task.Checking() && slices.ContainsFunc(task.Attests, func(slug string) bool {
		attested := w.PlanTask(slug)
		return attested != nil && joined(*attested)
	})
}

// reportLaunch returns the launch that made the attempt's report in repo, or nil.
func reportLaunch(attempt *TaskAttempt, repo string) *AttemptLaunch {
	if attempt == nil || attempt.Report == nil {
		return nil
	}
	i := slices.IndexFunc(attempt.Launches, func(launch AttemptLaunch) bool {
		return uint64(launch.Number) == attempt.Report.Launch && launch.Session == attempt.Report.Session &&
			launch.Placement != nil && strings.EqualFold(launch.Placement.Repository, repo)
	})
	if i < 0 {
		return nil
	}
	return &attempt.Launches[i]
}

func (w *TaskWorkflow) contributionNamed(tasks map[string]*TaskAttempt, slug string) bool {
	task := w.PlanTask(slug)
	return task != nil && tasks[task.TaskKey()] != nil
}
