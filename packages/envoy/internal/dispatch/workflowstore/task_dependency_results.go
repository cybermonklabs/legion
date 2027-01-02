package workflowstore

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type resolvedTaskDependencies struct {
	inputs    []TaskDependencyResult
	ready     bool
	delegated *TaskDependencyResult
	legacy    map[string]legacyBlockerBasis
}

type dependencyResultsReader struct {
	q         store.Queryer
	workflows map[string]*TaskWorkflow
	closed    map[string]*TaskDependencyResult
	active    map[DependencyNode]bool
	blockers  map[string]resolvedTaskDependencies
	legacy    map[string]map[string]legacyBlockerBasis
}

type legacyBlockerBasis struct {
	Receipt   string
	Unchanged bool
	Changed   bool
}

func newDependencyResultsReader(q store.Queryer) *dependencyResultsReader {
	return &dependencyResultsReader{
		q: q, workflows: make(map[string]*TaskWorkflow), closed: make(map[string]*TaskDependencyResult),
		blockers: make(map[string]resolvedTaskDependencies),
		active:   make(map[DependencyNode]bool),
		legacy:   make(map[string]map[string]legacyBlockerBasis),
	}
}

// UnresolvedAdmissionBlockers keeps legacy issue closure compatible before task plans are selected.
func (w *TaskWorkflow) UnresolvedAdmissionBlockers(ctx context.Context, q store.Queryer) ([]string, error) {
	reader := newDependencyResultsReader(q)
	reader.workflows[w.Issue] = w
	var held []string
	for _, issue := range w.blockedBy {
		if !w.Plan.TaskForm() {
			source, err := reader.workflow(ctx, issue)
			if err != nil {
				return nil, err
			}
			if source != nil && !source.Open && !source.Plan.TaskForm() {
				continue
			}
		}
		delivered, err := reader.issueDelivery(ctx, issue)
		if err != nil {
			return nil, err
		}
		if len(delivered) == 0 {
			held = append(held, issue)
		}
	}
	return held, nil
}

type dependencyVisibilityKey struct{}

// WithDependencyVisibility scopes result reads to the projects the caller may access.
func WithDependencyVisibility(ctx context.Context, visible func(project string, private bool) bool) context.Context {
	return context.WithValue(ctx, dependencyVisibilityKey{}, visible)
}

func (r *dependencyResultsReader) visible(ctx context.Context, issue string) (bool, error) {
	visible, ok := ctx.Value(dependencyVisibilityKey{}).(func(string, bool) bool)
	if !ok {
		return true, nil
	}
	defer access.Span(ctx)()
	var project string
	var private bool
	err := r.q.QueryRow(ctx, access.IssueProjectQuery, issue).Scan(&project, &private, nil)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil && visible(project, private), err
}

// FilterTaskDependencyEvidence removes issue references the workflow snapshot's reader cannot see.
func (w *TaskWorkflow) FilterTaskDependencyEvidence(ctx context.Context, q store.Queryer) error {
	var tasks []*PlanTask
	if w.Plan != nil {
		for i := range w.Plan.Tasks {
			tasks = append(tasks, &w.Plan.Tasks[i])
		}
	}
	for i := range w.Attempts {
		tasks = append(tasks, (*PlanTask)(&w.Attempts[i].Definition))
	}
	owners, err := DependencyEvidenceIssues(ctx, q, tasks)
	if err != nil {
		return err
	}
	r := dependencyResultsReader{q: q}
	_, err = FilterHiddenReferences(tasks, owners, func(issues []string) (func(string) bool, error) {
		seen := map[string]bool{w.Issue: true}
		for _, issue := range issues {
			if _, read := seen[issue]; read {
				continue
			}
			allowed, err := r.visible(ctx, issue)
			if err != nil {
				return nil, err
			}
			seen[issue] = allowed
		}
		return func(issue string) bool { return seen[issue] }, nil
	})
	return err
}

// FilterHiddenReferences takes out of tasks, each a reader's copy, every reference to an issue that the reader does not
// see and each dependency input whose evidence such an issue recorded, as owners (DependencyEvidenceIssues) names it,
// where sees tells which of the issues that the tasks and owners name the reader sees. It says whether it took anything
// out.
func FilterHiddenReferences(tasks []*PlanTask, owners map[string]string, sees func(issues []string) (func(string) bool, error)) (bool, error) {
	var issues []string
	for _, task := range tasks {
		issues = task.AppendReferenceIssues(issues)
	}
	for _, issue := range owners {
		issues = append(issues, issue)
	}
	if len(issues) == 0 {
		return false, nil
	}
	visible, err := sees(issues)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(issues, func(issue string) bool { return !visible(issue) }) {
		return false, nil
	}
	hidden := func(input TaskDependencyResult) bool {
		owner := owners[input.Evidence]
		return owner != "" && !visible(owner)
	}
	changed := false
	for _, task := range tasks {
		changed = task.FilterReferenceIssues(visible) || changed
		if slices.ContainsFunc(task.DependencyInputs, hidden) {
			task.DependencyInputs, changed = slices.DeleteFunc(slices.Clone(task.DependencyInputs), hidden), true
		}
	}
	return changed, nil
}

// DependencyEvidenceIssues is the issue that recorded each delivery outcome that a dependency input of tasks names as
// its evidence, by the outcome's id.
func DependencyEvidenceIssues(ctx context.Context, q store.Queryer, tasks []*PlanTask) (map[string]string, error) {
	var ids []int64
	for _, task := range tasks {
		for _, input := range task.DependencyInputs {
			if id, err := strconv.ParseInt(input.Evidence, 10, 64); err == nil && id > 0 {
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select id::text, issue_key from events
		where id = any($1) and type = 'pull_request.finalized' and issue_key is not null`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owners := make(map[string]string)
	for rows.Next() {
		var id, issue string
		if err := rows.Scan(&id, &issue); err != nil {
			return nil, err
		}
		owners[id] = issue
	}
	return owners, rows.Err()
}

// AppendReferenceIssues appends the issue keys held by a task's resolved references.
func (task PlanTask) AppendReferenceIssues(keys []string) []string {
	if task.ChildIssue != "" {
		keys = append(keys, task.ChildIssue)
	}
	for _, need := range task.QualifiedNeeds {
		keys = append(keys, need.Issue)
	}
	for _, input := range task.DependencyInputs {
		keys = append(keys, input.Issue)
	}
	if task.Check != nil {
		keys = append(keys, task.Check.Issue)
	}
	return keys
}

// FilterReferenceIssues projects the task's stored issue references in a reader's copy.
func (task *PlanTask) FilterReferenceIssues(visible func(string) bool) bool {
	changed := task.ChildIssue != "" && !visible(task.ChildIssue)
	if changed {
		task.ChildIssue = ""
	}
	if task.Check != nil && !visible(task.Check.Issue) {
		task.Check = nil
		changed = true
	}
	inputs := slices.DeleteFunc(slices.Clone(task.DependencyInputs), func(input TaskDependencyResult) bool {
		return !visible(input.Issue)
	})
	if len(inputs) != len(task.DependencyInputs) {
		task.DependencyInputs = inputs
		changed = true
	}
	var hidden map[string]bool
	for _, need := range task.QualifiedNeeds {
		if !visible(need.Issue) {
			if hidden == nil {
				hidden = make(map[string]bool)
			}
			hidden[need.Reference] = true
		}
	}
	if len(hidden) == 0 {
		return changed
	}
	task.QualifiedNeeds = slices.DeleteFunc(slices.Clone(task.QualifiedNeeds), func(need TaskNeed) bool {
		return hidden[need.Reference]
	})
	if task.Needs != nil {
		task.Needs = new(slices.DeleteFunc(slices.Clone(*task.Needs), func(ref string) bool { return hidden[ref] }))
	}
	return true
}

func (w *TaskWorkflow) ResolveDependencies(ctx context.Context, q store.Queryer) error {
	if !w.Plan.TaskForm() {
		return nil
	}
	r := newDependencyResultsReader(q)
	r.workflows[w.Issue] = w
	w.deriveAttempts()
	legacy, err := r.legacyReportBasis(ctx, w)
	if err != nil {
		return err
	}
	w.dependencies = make(map[string]resolvedTaskDependencies)
	w.retainedDependencies = nil
	for _, task := range w.Plan.Tasks {
		inputs, ready, err := r.inputs(ctx, w, task)
		if err != nil {
			return err
		}
		result := resolvedTaskDependencies{inputs: inputs, ready: ready, legacy: legacy}
		if task.ChildIssue != "" {
			result.delegated, err = r.verifiedClose(ctx, task.ChildIssue)
			if err != nil {
				return err
			}
		}
		w.dependencies[task.TaskKey()] = result
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		task := w.Plan.TaskByKey(attempt.TaskKey)
		if task == nil || !w.Plan.retainsLegacyInputs(attempt) {
			continue
		}
		inputs, ready, err := r.attemptInputs(ctx, w, *task, attempt)
		if err != nil {
			return err
		}
		if w.retainedDependencies == nil {
			w.retainedDependencies = make(map[string]resolvedTaskDependencies)
		}
		w.retainedDependencies[attempt.ID] = resolvedTaskDependencies{inputs: inputs, ready: ready}
	}
	return nil
}

func hasTaskDependencies(task PlanTask) bool {
	return len(task.QualifiedNeeds) != 0 || task.ChildIssue != ""
}

// DependencyInputs returns the exact current input evidence that a task grant can bind.
func (w *TaskWorkflow) DependencyInputs(task PlanTask) ([]TaskDependencyResult, bool) {
	if task.ChildIssue != "" {
		return nil, false
	}
	if result, ok := w.dependencies[task.TaskKey()]; ok {
		return result.inputs, result.ready
	}
	return nil, len(task.QualifiedNeeds) == 0
}

// DependencyBasisCurrent checks the evidence underlying a previously accepted result.
func (w *TaskWorkflow) DependencyBasisCurrent(attempt *TaskAttempt) bool {
	if w.dependencies == nil {
		return true
	}
	task := w.Plan.TaskByKey(attempt.TaskKey)
	if task == nil {
		return false
	}
	if retained, ok := w.retainedDependencies[attempt.ID]; ok {
		if !retained.ready {
			return false
		}
		return dependencyBasisMatches(w.Plan, *task, attempt, retained.inputs, true, w.dependencies[task.TaskKey()].legacy)
	}
	inputs, ready := w.DependencyInputs(*task)
	return dependencyBasisMatches(w.Plan, *task, attempt, inputs, ready, w.dependencies[task.TaskKey()].legacy)
}

func (p *Plan) retainsLegacyInputs(attempt *TaskAttempt) bool {
	return p.MergeMode == ExplicitMerges && p.ID == attempt.PlanID && attempt.PlanVersion < p.explicitMergeVersion
}

func (r *dependencyResultsReader) attemptInputs(ctx context.Context, workflow *TaskWorkflow, selected PlanTask, attempt *TaskAttempt) ([]TaskDependencyResult, bool, error) {
	if !workflow.Plan.retainsLegacyInputs(attempt) {
		return r.inputs(ctx, workflow, selected)
	}
	// A retained grant already records its local input attempts. Do not add
	// named result tuples that the old writer never put in that grant.
	saved := PlanTask(attempt.Definition)
	saved.SlotKey = attempt.TaskKey
	if !workflow.Plan.keepsLegacyNeeds(selected, saved) {
		return nil, false, nil
	}
	return r.inputsForMode(ctx, workflow, saved, false)
}

func (p *Plan) keepsLegacyNeeds(selected, saved PlanTask) bool {
	if !slices.Equal(selected.Attests, saved.Attests) || selected.ChildIssue != saved.ChildIssue {
		return false
	}
	waits := p.LegacyMergeWaits[saved.TaskKey()]
	kept := func(issue, source, next string) bool {
		return next == source || waits[issue+"/"+source] != "" && next == waits[issue+"/"+source]
	}
	if !slices.EqualFunc(saved.QualifiedNeeds, selected.QualifiedNeeds, func(before, after TaskNeed) bool {
		return before.Issue == after.Issue && kept(before.Issue, before.TaskKey, after.TaskKey)
	}) {
		return false
	}
	return slices.EqualFunc(taskNeeds(saved), taskNeeds(selected), func(before, after string) bool {
		if before == after {
			return true
		}
		for _, need := range saved.QualifiedNeeds {
			if before == need.Reference {
				return slices.ContainsFunc(selected.QualifiedNeeds, func(next TaskNeed) bool {
					return after == next.Reference && next.Issue == need.Issue && kept(need.Issue, need.TaskKey, next.TaskKey)
				})
			}
		}
		source, next := p.taskByID(before), p.taskByID(after)
		return source != nil && next != nil && kept(p.Issue, source.TaskKey(), next.TaskKey())
	})
}

func dependencyBasisMatches(plan *Plan, selected PlanTask, attempt *TaskAttempt,
	inputs []TaskDependencyResult, ready bool, standing map[string]legacyBlockerBasis,
) bool {
	exact := ready && slices.Equal(inputs, attempt.Definition.DependencyInputs)
	if !unsealedLegacyReceipt(attempt) {
		return exact
	}
	basis := standing[attempt.Report.ID]
	if exact || basis.Changed || !basis.Unchanged {
		return exact && !basis.Changed
	}
	if hasTaskDependencies(selected) || hasTaskDependencies(PlanTask(attempt.Definition)) ||
		!slices.Equal(taskNeeds(selected), taskNeeds(PlanTask(attempt.Definition))) || !slices.Equal(selected.Attests, attempt.Definition.Attests) {
		return false
	}
	for _, names := range [][]string{taskNeeds(selected), selected.Attests} {
		for _, name := range names {
			if input := plan.taskByID(name); input != nil && input.ChildIssue != "" {
				return false
			}
		}
	}
	return true
}

func unsealedLegacyReceipt(attempt *TaskAttempt) bool {
	// A converted receipt can already have been accepted when Dispatch first settles the task decision.
	return attempt.Definition.DependencyInputs == nil && attempt.Report != nil &&
		(attempt.Decision == "" || attempt.Decision == "pass")
}

func (r *dependencyResultsReader) legacyReportBasis(ctx context.Context, workflow *TaskWorkflow) (map[string]legacyBlockerBasis, error) {
	if standing, read := r.legacy[workflow.Issue]; read {
		return standing, nil
	}
	var receipts []string
	for _, attempt := range workflow.Attempts {
		if unsealedLegacyReceipt(&attempt) {
			receipts = append(receipts, attempt.Report.ID)
		}
	}
	standing := make(map[string]legacyBlockerBasis)
	if len(receipts) != 0 {
		// Preserve accepted legacy work only while the declared issue-level basis remains unchanged.
		rows, err := r.q.Query(ctx, `
			select distinct on (accepted.payload->>'receipt') accepted.payload->>'receipt',
			       basis.blockers @> to_jsonb($3::text[]) and basis.blockers <@ to_jsonb($3::text[]),
			       exists (
					select 1 from events changed
					where (changed.issue_key = $1 and changed.seq > accepted.seq and changed.payload->'changed' ? 'blocked_by')
					   or (changed.id > accepted.id and basis.blockers ? changed.issue_key
					       and changed.type = 'issue.updated' and changed.payload->'changed' ? 'closed_at')
			       )
			from events accepted
			join lateral (
				select payload->'blocked_by' as blockers from events snapshot
				where snapshot.issue_key = $1 and snapshot.seq < accepted.seq
				  and jsonb_typeof(snapshot.payload->'blocked_by') = 'array'
				order by snapshot.seq desc limit 1
			) basis on jsonb_array_length(basis.blockers) > 0
			where accepted.issue_key = $1 and accepted.type = '`+report.Event+`' and accepted.payload->>'receipt' = any($2::text[])
			order by accepted.payload->>'receipt', accepted.seq`, workflow.Issue, receipts, workflow.blockedBy)
		if err != nil {
			return nil, err
		}
		bases, err := pgx.CollectRows(rows, pgx.RowToStructByPos[legacyBlockerBasis])
		if err != nil {
			return nil, err
		}
		for _, basis := range bases {
			standing[basis.Receipt] = basis
		}
	}
	r.legacy[workflow.Issue] = standing
	return standing, nil
}

func (r *dependencyResultsReader) workflow(ctx context.Context, issue string) (*TaskWorkflow, error) {
	if workflow, ok := r.workflows[issue]; ok {
		return workflow, nil
	}
	visible, err := r.visible(ctx, issue)
	if err != nil || !visible {
		return nil, err
	}
	workflow, err := readTaskWorkflowFacts(ctx, r.q, issue)
	if errors.Is(err, pgx.ErrNoRows) {
		r.workflows[issue] = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if workflow.Plan.TaskForm() {
		if err := workflow.readMergeInclusions(ctx, r.q); err != nil {
			return nil, err
		}
		workflow.deriveAttempts()
	}
	r.workflows[issue] = workflow
	return workflow, nil
}

func (r *dependencyResultsReader) issueInputs(ctx context.Context, workflow *TaskWorkflow) ([]TaskDependencyResult, bool, error) {
	if held, read := r.blockers[workflow.Issue]; read {
		return slices.Clone(held.inputs), held.ready, nil
	}
	var inputs []TaskDependencyResult
	for _, blocker := range workflow.blockedBy {
		delivery, err := r.issueDelivery(ctx, blocker)
		if err != nil {
			return nil, false, err
		}
		if len(delivery) == 0 {
			r.blockers[workflow.Issue] = resolvedTaskDependencies{}
			return nil, false, nil
		}
		inputs = append(inputs, delivery...)
	}
	r.blockers[workflow.Issue] = resolvedTaskDependencies{inputs: inputs, ready: true}
	return slices.Clone(inputs), true, nil
}

func (r *dependencyResultsReader) inputs(ctx context.Context, workflow *TaskWorkflow, task PlanTask) ([]TaskDependencyResult, bool, error) {
	return r.inputsForMode(ctx, workflow, task, workflow.Plan.MergeMode == ExplicitMerges)
}

func (r *dependencyResultsReader) inputsForMode(ctx context.Context, workflow *TaskWorkflow, task PlanTask, exactReports bool) ([]TaskDependencyResult, bool, error) {
	current, ready, err := r.issueInputs(ctx, workflow)
	if err != nil || !ready {
		return nil, false, err
	}
	readLocal := func(input *PlanTask) (*TaskDependencyResult, error) {
		if task.Check != nil && task.Check.Merger == input.ID {
			result, err := r.explicitMergeResultWithIdentity(ctx, workflow, *input, true)
			if err != nil || result == nil || task.Check.Repository != "" && !strings.EqualFold(task.Check.Repository, result.Repository) {
				return nil, err
			}
			return result, nil
		}
		return r.taskResult(ctx, workflow.Issue, input.TaskKey(), exactReports, false)
	}
	local := make(map[string]bool)
	addChild := func(input *PlanTask) (bool, error) {
		if input == nil || input.ChildIssue == "" || local[input.ChildIssue] {
			return true, nil
		}
		result, err := r.verifiedClose(ctx, input.ChildIssue)
		if err != nil || result == nil {
			return false, err
		}
		local[input.ChildIssue] = true
		current = append(current, *result)
		return true, nil
	}
	if exactReports {
		for _, id := range taskNeeds(task) {
			if input := workflow.Plan.taskByID(id); input != nil && input.ChildIssue == "" {
				result, err := readLocal(input)
				if err != nil || result == nil {
					return nil, false, err
				}
				current = append(current, *result)
			}
		}
	}
	for _, names := range [][]string{taskNeeds(task), task.Attests} {
		for _, id := range names {
			if ready, err := addChild(workflow.Plan.taskByID(id)); err != nil || !ready {
				return nil, false, err
			}
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue == workflow.Issue && need.TaskKey != "" {
			input := workflow.Plan.dependencyTaskByKey(need.TaskKey)
			if ready, err := addChild(input); err != nil || !ready {
				return nil, false, err
			}
			if exactReports || input != nil && input.MergeOf != "" {
				if input == nil {
					return nil, false, nil
				}
				if input.ChildIssue == "" {
					result, err := readLocal(input)
					if err != nil || result == nil {
						return nil, false, err
					}
					current = append(current, *result)
				}
			}
			continue
		}
		if need.TaskKey == "" {
			results, err := r.issueDelivery(ctx, need.Issue)
			if err != nil || len(results) == 0 {
				return nil, false, err
			}
			current = append(current, results...)
			continue
		}
		legacyDelivery := !exactReports && workflow.Plan.LegacyMergeWaits == nil && !task.Checking() && !task.Joins()
		var result *TaskDependencyResult
		var err error
		if merge := workflow.Plan.LegacyMergeWaits[task.TaskKey()][need.Issue+"/"+need.TaskKey]; !exactReports && merge != "" {
			result, err = r.legacyMergeResult(ctx, need, merge)
		} else {
			result, err = r.taskResult(ctx, need.Issue, need.TaskKey, exactReports, legacyDelivery)
		}
		if err != nil || result == nil {
			return nil, false, err
		}
		current = append(current, *result)
	}
	return current, true, nil
}

func (r *dependencyResultsReader) issueDelivery(ctx context.Context, issue string) ([]TaskDependencyResult, error) {
	workflow, err := r.workflow(ctx, issue)
	if err != nil || workflow == nil {
		return nil, err
	}
	var delivered []TaskDependencyResult
	if workflow.Plan.TaskForm() {
		for _, task := range workflow.Plan.Tasks {
			if task.MergeOf != "" {
				result, err := r.explicitMergeResult(ctx, workflow, task)
				if err != nil || result == nil {
					return nil, err
				}
				if result.Evidence != "" {
					delivered = append(delivered, *result)
				}
				continue
			}
			if workflow.Plan.MergeMode == ExplicitMerges || !workflow.Plan.SeparatelyMerges(task) {
				continue
			}
			attempt := workflow.TaskResultAttempt(workflow.Slot(task.TaskKey()))
			if attempt == nil || attempt.Report == nil {
				return nil, nil
			}
			if attempt.PassStands && attempt.Report.Commit == "" &&
				ResultPullRequest(attempt) == nil && task.PullRequest == 0 {
				stands, err := r.attemptInputsStand(ctx, workflow, attempt)
				if err != nil {
					return nil, err
				}
				if stands {
					continue
				}
			}
			result, err := r.protectedTaskFinalization(ctx, workflow, attempt)
			if err != nil || result == nil {
				return nil, err
			}
			delivered = append(delivered, result.result)
		}
	}
	if len(delivered) != 0 {
		return delivered, nil
	}
	closed, err := r.verifiedClose(ctx, issue)
	if err != nil || closed == nil {
		return nil, err
	}
	return []TaskDependencyResult{*closed}, nil
}

func (w *TaskWorkflow) readSelectedDeliveryReadiness(ctx context.Context, q store.Queryer) error {
	reader := newDependencyResultsReader(q)
	reader.workflows[w.Issue] = w
	for _, task := range w.Plan.Tasks {
		slot := w.Slot(task.TaskKey())
		if slot != nil && !slot.Cancelled && task.MergeOf != "" {
			result, err := reader.explicitMergeResult(ctx, w, task)
			if err != nil {
				return err
			}
			slot.DeliveryReady = new(result != nil)
			if source := w.Plan.taskByID(task.MergeOf); source != nil {
				if sourceSlot := w.Slot(source.TaskKey()); sourceSlot != nil {
					sourceSlot.DeliveryReady = new(result != nil && result.Evidence != "")
				}
			}
			continue
		}
		if w.Plan.MergeMode == ExplicitMerges || slot == nil || slot.Cancelled || !w.Plan.SeparatelyMerges(task) {
			continue
		}
		slot.DeliveryReady = new(false)
		if key := w.Plan.LegacyMergeSlots[task.TaskKey()]; key != "" {
			if merger := w.Slot(key); merger != nil {
				merger.DeliveryReady = slot.DeliveryReady
			}
		}
		attempt := w.TaskResultAttempt(slot)
		if attempt == nil || attempt.Report == nil {
			continue
		}
		if attempt.PassStands && attempt.Report.Commit == "" &&
			ResultPullRequest(attempt) == nil && task.PullRequest == 0 {
			stands, err := reader.attemptInputsStand(ctx, w, attempt)
			if err != nil {
				return err
			}
			if stands {
				*slot.DeliveryReady = true
				continue
			}
		}
		proof, err := reader.protectedTaskFinalization(ctx, w, attempt)
		if err != nil {
			return err
		}
		*slot.DeliveryReady = proof != nil
	}
	return nil
}

type protectedTaskDelivery struct {
	result               TaskDependencyResult
	pull                 int
	head                 string
	repositoryID, pullID int64
}

func (r *dependencyResultsReader) protectedTaskFinalization(ctx context.Context, workflow *TaskWorkflow, attempt *TaskAttempt) (*protectedTaskDelivery, error) {
	pull, err := r.taskDeliveryPull(ctx, workflow, attempt)
	if err != nil || pull == nil {
		return nil, err
	}
	delivery, err := r.protectedPullFinalization(ctx, workflow, pull)
	if err != nil || delivery == nil {
		return nil, err
	}
	delivery.result.TaskKey, delivery.result.Attempt = attempt.TaskKey, attempt.ID
	return delivery, nil
}

func (r *dependencyResultsReader) protectedPullFinalization(ctx context.Context, workflow *TaskWorkflow, pull *TaskPull) (*protectedTaskDelivery, error) {
	merge := workflow.DeliveryMerge(pull)
	owner, repository, number, head, base := workflow.Issue, pull.Repository, pull.Number, pull.Head, pull.Base
	facts := workflow.pullFacts(pull)
	repositoryID, pullID := facts.repositoryID, facts.pullRequestID
	if !pull.Protected {
		err := r.q.QueryRow(ctx, `
			select landed.issue_key, landed.repo, landed.number, landed.head_sha, landed.base_ref,
			       coalesce(landed.pull_repository_id, 0), coalesce(landed.pull_request_id, 0)
			from pull_request_heads h
			`+store.AttributedPullRequestMergeTargetJoin+`
			where h.issue_key = $1 and h.repo = $2 and h.number = $3 and h.head_sha = $4
			  and h.pull_repository_id = $5 and h.pull_request_id = $6 and landed.merge_commit_sha = $7`,
			owner, repository, number, head, facts.repositoryID, facts.pullRequestID, merge).
			Scan(&owner, &repository, &number, &head, &base, &repositoryID, &pullID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		visible, err := r.visible(ctx, owner)
		if err != nil || !visible {
			return nil, err
		}
	}
	// The newest pull_request.finalized outcome of the merge decides it, as for whole-issue
	// admission (store.IssueBlockerDecisionJoin): the issue's latest outcome of the pull request's
	// repository, number and merged state, the key delivery's finalized writer compares each new
	// judgment with. A later correction that judges the merge unprotected takes the delivery back.
	// The evidence is the outcome that gave the credit standing now: the oldest protected outcome
	// of this exact merge that no other outcome of the key follows. A replay of the same outcome
	// keeps it, and after a correction it is the newer protected outcome that restored the credit.
	var evidence string
	err := r.q.QueryRow(ctx, `
		select credit.id::text from events credit
		where credit.issue_key = $1 and credit.type = 'pull_request.finalized'
			and lower(credit.payload->>'repository') = lower($2)
			and credit.payload @> jsonb_build_object(
				'number', $3::int, 'head', $4::text, 'merge', $5::text,
				'state', 'merged', 'base', $6::text, 'protected', true)
			and not exists (select from events later
				where later.issue_key = $1 and later.type = 'pull_request.finalized' and later.seq > credit.seq
					and lower(later.payload->>'repository') = lower($2)
					and later.payload @> jsonb_build_object('number', $3::int, 'state', 'merged')
					and not later.payload @> jsonb_build_object(
						'head', $4::text, 'merge', $5::text, 'base', $6::text, 'protected', true))
		order by credit.seq limit 1`, owner, repository, number, head, merge, base).
		Scan(&evidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &protectedTaskDelivery{
		result: TaskDependencyResult{
			Issue: workflow.Issue, Repository: strings.ToLower(repository), Revision: merge, Evidence: evidence,
		},
		pull:         number,
		head:         head,
		repositoryID: repositoryID, pullID: pullID,
	}, nil
}

func (r *dependencyResultsReader) taskDeliveryPull(ctx context.Context, workflow *TaskWorkflow, attempt *TaskAttempt) (*TaskPull, error) {
	pull := workflow.DeliveryPull(attempt)
	if pull == nil || pull.State != "merged" || workflow.DeliveryMerge(pull) == "" {
		return nil, nil
	}
	if !attempt.Delivered {
		basis := workflow.checkedPullDeliveryBasis(attempt)
		if len(basis) == 0 {
			return nil, nil
		}
		for _, check := range basis {
			stands, err := r.attemptInputsStand(ctx, workflow, check)
			if err != nil || !stands {
				return nil, err
			}
		}
	}
	return pull, nil
}

func (r *dependencyResultsReader) legacyMergeResult(ctx context.Context, need TaskNeed, mergeKey string) (*TaskDependencyResult, error) {
	workflow, err := r.workflow(ctx, need.Issue)
	if err != nil || workflow == nil || !workflow.Plan.TaskForm() {
		return nil, err
	}
	merge := workflow.Plan.dependencyTaskByKey(mergeKey)
	if merge == nil || merge.MergeOf == "" {
		return nil, nil
	}
	source := workflow.Plan.taskByID(merge.MergeOf)
	if source == nil || source.TaskKey() != need.TaskKey {
		return nil, nil
	}
	return r.taskResult(ctx, need.Issue, need.TaskKey, false, true)
}

func (r *dependencyResultsReader) taskResult(ctx context.Context, issue, key string, exactReport, needsDelivery bool) (*TaskDependencyResult, error) {
	workflow, err := r.workflow(ctx, issue)
	if err != nil || workflow == nil || !workflow.Plan.TaskForm() {
		return nil, err
	}
	task := workflow.Plan.dependencyTaskByKey(key)
	if task == nil {
		return nil, nil
	}
	if task.MergeOf != "" {
		return r.explicitMergeResult(ctx, workflow, *task)
	}
	if task.ChildIssue != "" {
		return r.verifiedClose(ctx, task.ChildIssue)
	}
	attempt := workflow.TaskResultAttempt(workflow.Slot(task.TaskKey()))
	if attempt == nil || attempt.Report == nil {
		return nil, nil
	}
	result := &TaskDependencyResult{Issue: issue, TaskKey: task.TaskKey(), Attempt: attempt.ID, Revision: attempt.Report.Commit}
	if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil {
		result.Repository = strings.ToLower(launch.Placement.Repository)
	}
	if needsDelivery && workflow.Plan.SeparatelyMerges(*task) {
		pull, err := r.taskDeliveryPull(ctx, workflow, attempt)
		if err != nil || pull == nil {
			return nil, err
		}
		if !pull.Protected {
			proof, err := r.protectedTaskFinalization(ctx, workflow, attempt)
			if err != nil || proof == nil {
				return nil, err
			}
			return &proof.result, nil
		}
		result.Repository, result.Revision = strings.ToLower(pull.Repository), workflow.DeliveryMerge(pull)
		return result, nil
	}
	if exactReport && !attempt.PassStands {
		return nil, nil
	}
	if !attempt.PassStands && !attempt.Delivered || !workflow.reviewReadyForSuccessor(attempt) {
		return nil, nil
	}
	if !attempt.Delivered {
		stands, err := r.attemptInputsStand(ctx, workflow, attempt)
		if err != nil || !stands {
			return nil, err
		}
	}
	if exactReport {
		result.Evidence = attempt.Report.ID
		result.Repository = ""
		if launch := receiptLaunch(attempt); launch != nil && launch.Placement != nil {
			result.Repository = strings.ToLower(launch.Placement.Repository)
			if result.Revision == "" {
				result.Revision = launch.Placement.Revision
			}
		}
	}
	return result, nil
}

func receiptLaunch(attempt *TaskAttempt) *AttemptLaunch {
	for i := range attempt.Launches {
		if uint64(attempt.Launches[i].Number) == attempt.Report.Launch {
			return &attempt.Launches[i]
		}
	}
	return nil
}

func (r *dependencyResultsReader) explicitMergeResult(ctx context.Context, workflow *TaskWorkflow, task PlanTask) (*TaskDependencyResult, error) {
	return r.explicitMergeResultWithIdentity(ctx, workflow, task, false)
}

func (r *dependencyResultsReader) explicitMergeResultWithIdentity(ctx context.Context, workflow *TaskWorkflow, task PlanTask, bound bool) (*TaskDependencyResult, error) {
	duty, merge := workflow.explicitMergeDuty(task)
	if !merge {
		return nil, nil
	}
	if slot := workflow.Slot(task.TaskKey()); slot == nil || slot.Cancelled {
		return nil, nil
	}
	node := DependencyNode{Issue: workflow.Issue, TaskKey: task.TaskKey(), Milestone: TaskResult}
	if r.active[node] {
		return nil, nil
	}
	r.active[node] = true
	defer delete(r.active, node)
	_, source := workflow.generatedSource(duty)
	if source == nil || source.Report == nil {
		return nil, nil
	}
	proof, err := r.protectedTaskFinalization(ctx, workflow, source)
	if err != nil {
		return nil, err
	}
	if proof != nil {
		proof.result.TaskKey = task.TaskKey()
		if bound {
			if proof.repositoryID <= 0 || proof.pullID <= 0 {
				return nil, nil
			}
			proof.result.RepositoryID, proof.result.PullRequest, proof.result.PullID = proof.repositoryID, proof.pull, proof.pullID
		}
		return &proof.result, nil
	}
	if bound || source.Report.Commit != "" || ResultPullRequest(source) != nil {
		return nil, nil
	}
	prerequisites, ready, err := r.inputs(ctx, workflow, task)
	if err != nil || !ready {
		return nil, err
	}
	finished := workflow.TaskResultAttempt(workflow.Slot(task.TaskKey()))
	if finished == nil || !finished.PassStands || workflow.MergerSource(finished) != source ||
		!dependencyBasisMatches(workflow.Plan, task, finished, prerequisites, true, nil) {
		return nil, nil
	}
	result, err := r.taskResult(ctx, workflow.Issue, duty.serves, true, false)
	if err != nil || result == nil {
		return nil, err
	}
	result.TaskKey = task.TaskKey()
	result.Evidence = ""
	return result, nil
}

// AuthoredCheckDelivery resolves the selected merger without requiring the checker's other inputs.
func (w *TaskWorkflow) AuthoredCheckDelivery(ctx context.Context, q store.Queryer, check report.PlanCheck) (*TaskDependencyResult, error) {
	merger := w.Plan.taskByID(check.Merger)
	if merger == nil {
		return nil, nil
	}
	reader := newDependencyResultsReader(q)
	reader.workflows[w.Issue] = w
	return reader.explicitMergeResultWithIdentity(ctx, w, *merger, true)
}

// MergerFinalization returns the current attributed delivery of the attempt's exact source.
func (w *TaskWorkflow) MergerFinalization(ctx context.Context, q store.Queryer, attempt *TaskAttempt) (string, error) {
	source := w.MergerSource(attempt)
	if source == nil {
		return "", nil
	}
	reader := newDependencyResultsReader(q)
	reader.workflows[w.Issue] = w
	proof, err := reader.protectedTaskFinalization(ctx, w, source)
	if err != nil || proof == nil {
		return "", err
	}
	return proof.result.Revision, nil
}

func (r *dependencyResultsReader) attemptInputsStand(ctx context.Context, workflow *TaskWorkflow, attempt *TaskAttempt) (bool, error) {
	node := DependencyNode{Issue: workflow.Issue, TaskKey: attempt.TaskKey, Milestone: TaskResult}
	if r.active[node] {
		return false, nil
	}
	r.active[node] = true
	defer delete(r.active, node)
	selected := workflow.Plan.TaskByKey(attempt.TaskKey)
	if selected == nil {
		return false, nil
	}
	inputs, ready, err := r.attemptInputs(ctx, workflow, *selected, attempt)
	if err != nil {
		return false, err
	}
	if !ready && workflow.Plan.retainsLegacyInputs(attempt) {
		return false, nil
	}
	legacy, err := r.legacyReportBasis(ctx, workflow)
	if err != nil || !dependencyBasisMatches(workflow.Plan, *selected, attempt, inputs, ready, legacy) {
		return false, err
	}
	for _, edge := range attempt.Inputs {
		local := workflow.Attempt(edge.Attempt)
		if local == nil {
			return false, nil
		}
		if !local.Delivered {
			stands, err := r.attemptInputsStand(ctx, workflow, local)
			if err != nil || !stands {
				return false, err
			}
		}
	}
	return true, nil
}

// ContainingMerge records the parent's protected finalization and the exact
// child work its accepted attempt consumed.
type ContainingMerge struct {
	Pull      int
	Head      string
	Finalized TaskDependencyResult
	Inputs    []TaskDependencyResult
}

// ChildContainingMerges reads candidates without claiming Git containment.
// The caller must prove each input revision belongs to the exact landed merge.
// repositoryID is GitHub's id of repository that the child's project recorded, 0 where it recorded
// none: where a work's placement or a pull request carries its repository's id too, the ids decide
// whether it is in repository (sameRepository), as a rename keeps the id and changes the name.
// crossed is whether the caller's read crosses names: such a read takes a placement or a pull
// request by the ids alone, so one without an id is in no repository.
func ChildContainingMerges(ctx context.Context, q store.Queryer, child, repository string, repositoryID int64, crossed bool) ([]ContainingMerge, error) {
	var parent string
	if err := q.QueryRow(ctx, `select coalesce(parent_key, '') from issues where key = $1`, child).Scan(&parent); err != nil || parent == "" {
		return nil, err
	}
	reader := newDependencyResultsReader(q)
	owner, err := reader.workflow(ctx, parent)
	if err != nil || owner == nil || !owner.Plan.TaskForm() {
		return nil, err
	}
	if !slices.ContainsFunc(owner.Plan.Tasks, func(task PlanTask) bool { return task.ChildIssue == child }) {
		return nil, nil
	}
	source, err := reader.workflow(ctx, child)
	if err != nil || source == nil || !source.Plan.TaskForm() {
		return nil, err
	}
	var inputs []TaskDependencyResult
	for _, task := range source.Plan.Tasks {
		slot := source.Slot(task.TaskKey())
		if !task.ProducesWork() || source.Plan.SeparatelyMerges(task) || slot == nil || slot.Cancelled {
			continue
		}
		input, err := reader.taskResult(ctx, child, task.TaskKey(), false, false)
		if err != nil || input == nil {
			return nil, err
		}
		if input.Revision == "" {
			continue
		}
		// One protected pull can stand for the child only if all of the
		// child's unmerged producing tasks belong to that repository.
		if !sameRepository(input.Repository, placedRepositoryID(source, task), repository, repositoryID, crossed) {
			return nil, nil
		}
		inputs = append(inputs, *input)
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	var candidates []ContainingMerge
	for i := range owner.Attempts {
		attempt := &owner.Attempts[i]
		pull := owner.DeliveryPull(attempt)
		if pull == nil || pull.State != "merged" || !sameRepository(pull.Repository, pull.RepositoryID, repository, repositoryID, crossed) {
			continue
		}
		if slices.ContainsFunc(inputs, func(input TaskDependencyResult) bool {
			return !slices.Contains(attempt.Definition.DependencyInputs, input)
		}) {
			continue
		}
		finalized, err := reader.protectedTaskFinalization(ctx, owner, attempt)
		if err != nil {
			return nil, err
		}
		if finalized != nil {
			candidates = append(candidates, ContainingMerge{Pull: finalized.pull, Head: finalized.head, Finalized: finalized.result, Inputs: inputs})
		}
	}
	return candidates, nil
}

// sameRepository answers whether two repositories are one: by GitHub's ids where both are known,
// since a rename keeps the id and a repository that later takes the old name has another, and
// else by name, without case. Where either id is missing, as on a record written before Dispatch
// kept GitHub's ids, a repository that took the other's old name passes for it: no record tells the
// two apart. In a read that crosses names (crossed), a name tells nothing, so two repositories are
// one only where both ids are known and equal.
func sameRepository(name string, id int64, otherName string, otherID int64, crossed bool) bool {
	if id > 0 && otherID > 0 {
		return id == otherID
	}
	return !crossed && strings.EqualFold(name, otherName)
}

// placedRepositoryID is GitHub's id of the repository that the latest launch of task's result
// attempt was placed in, as taskResult takes that placement's repository, and 0 where the placement
// records none.
func placedRepositoryID(workflow *TaskWorkflow, task PlanTask) int64 {
	attempt := workflow.TaskResultAttempt(workflow.Slot(task.TaskKey()))
	if attempt == nil {
		return 0
	}
	if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil {
		return launch.Placement.RepositoryID
	}
	return 0
}

func (r *dependencyResultsReader) verifiedClose(ctx context.Context, issue string) (*TaskDependencyResult, error) {
	if result, read := r.closed[issue]; read {
		return result, nil
	}
	visible, err := r.visible(ctx, issue)
	if err != nil || !visible {
		return nil, err
	}
	rows, err := r.q.Query(ctx, `
		select recorded.id::text, recorded.payload->>'closed_at', i.closed_at
		from issues i join events recorded on recorded.issue_key = i.key
		where i.key = $1 and i.closed_at is not null and i.status = 'done'
		  and recorded.type = 'issue.closed' and recorded.payload #>> '{close,disposition}' = 'verified'
		  and recorded.payload #>> '{close,request_id}' <> ''
		  and recorded.payload->>'closed_at' is not null
		order by recorded.seq`, issue)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result *TaskDependencyResult
	for rows.Next() {
		var event, recordedAt string
		var closedAt time.Time
		if err := rows.Scan(&event, &recordedAt, &closedAt); err != nil {
			return nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, recordedAt)
		if err == nil && at.Equal(closedAt) {
			result = &TaskDependencyResult{Issue: issue, Evidence: event}
			break
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.closed[issue] = result
	return result, nil
}
