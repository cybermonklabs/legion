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

// ResolveAttestationJoins projects a local input ID without exposing the intervening plans.
func (w *TaskWorkflow) ResolveAttestationJoins(ctx context.Context, q store.Queryer) error {
	if !w.Plan.TaskForm() {
		return nil
	}
	reader := attestationAttempts{q: q, workflows: map[string]*TaskWorkflow{w.Issue: w}}
	for i := range w.Attempts {
		check := &w.Attempts[i]
		if !check.Current || check.Report != nil {
			continue
		}
		repo := w.attestationRepository(check.Definition.Repository)
		input, _, err := w.joinedAttestationInput(ctx, &reader, check, repo)
		if err != nil {
			return err
		}
		if input != nil {
			check.JoinedInputAttempt = input.ID
		}
	}
	return nil
}

// JoinedAttestationInput finds the report that supplies the exact checkout for an unassigned check.
func (w *TaskWorkflow) JoinedAttestationInput(ctx context.Context, q store.Queryer, check *TaskAttempt, repository string) (*TaskAttempt, []string, error) {
	reader := attestationAttempts{q: q, workflows: map[string]*TaskWorkflow{w.Issue: w}}
	return w.joinedAttestationInput(ctx, &reader, check, repository)
}

func (w *TaskWorkflow) joinedAttestationInput(ctx context.Context, reader *attestationAttempts, check *TaskAttempt, repository string) (*TaskAttempt, []string, error) {
	definition := PlanTask(check.Definition)
	if !w.Plan.TaskForm() || repository == "" || definition.PullRequest != 0 ||
		len(definition.Attests) < 2 || !definition.Testing() && !definition.ReviewsWork() {
		return nil, nil, nil
	}
	var attested, needed, names []string
	commits := make(map[string]bool)
	for _, edge := range check.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || !PlanTask(input.Definition).ProducesWork() || reportLaunch(input, repository) == nil ||
			input.Report.Commit == "" {
			continue
		}
		if edge.Attests {
			attested = append(attested, input.ID)
			commits[strings.ToLower(input.Report.Commit)] = true
			names = append(names, input.Definition.ID)
		} else {
			needed = append(needed, input.ID)
		}
	}
	if len(commits) < 2 {
		return nil, nil, nil
	}
	join, err := selectAttestationJoin(attested, needed, func(id string) (map[string]bool, error) {
		attempt := w.Attempt(id)
		task := w.Plan.TaskByKey(attempt.TaskKey)
		if task == nil || !task.ProducesWork() || !w.localInputsMatchPlan(attempt, *task) ||
			!slices.Equal(task.QualifiedNeeds, attempt.Definition.QualifiedNeeds) {
			return nil, nil
		}
		reached := make(map[string]bool)
		err := reader.visitNeeds(ctx, w.Issue, w, attempt, make(map[[2]string]bool), reached)
		return reached, err
	})
	if err != nil {
		return nil, nil, err
	}
	if join != "" {
		return w.Attempt(join), nil, nil
	}
	slices.Sort(names)
	return nil, names, nil
}

func (w *TaskWorkflow) attestationRepository(repository string) string {
	if repository == "" && w.Repository != nil {
		return *w.Repository
	}
	return repository
}

type attestationAttempts struct {
	q         store.Queryer
	workflows map[string]*TaskWorkflow
}

func (r *attestationAttempts) workflow(ctx context.Context, issue string) (*TaskWorkflow, error) {
	if workflow, read := r.workflows[issue]; read {
		return workflow, nil
	}
	workflow, err := readTaskWorkflowFacts(ctx, r.q, issue)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	r.workflows[issue] = workflow
	return workflow, nil
}

func (r *attestationAttempts) visitNeeds(ctx context.Context, root string, workflow *TaskWorkflow, attempt *TaskAttempt,
	seen map[[2]string]bool, reached map[string]bool) error {
	key := [2]string{workflow.Issue, attempt.ID}
	if seen[key] {
		return nil
	}
	seen[key] = true
	if workflow.Issue == root {
		reached[attempt.ID] = true
	}
	task := PlanTask(attempt.Definition)
	for _, edge := range attempt.Inputs {
		input := workflow.Attempt(edge.Attempt)
		if input == nil {
			continue
		}
		if edge.Attests && !slices.Contains(taskNeeds(task), input.Definition.ID) &&
			!slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool {
				return need.Issue == workflow.Issue && need.TaskKey == input.TaskKey
			}) {
			continue
		}
		if err := r.visitNeeds(ctx, root, workflow, input, seen, reached); err != nil {
			return err
		}
	}
	for _, dependency := range attempt.Definition.DependencyInputs {
		if dependency.Attempt == "" || dependency.Issue == workflow.Issue ||
			!slices.ContainsFunc(task.QualifiedNeeds, func(need TaskNeed) bool {
				return need.Issue == dependency.Issue && need.TaskKey != "" && need.TaskKey == dependency.TaskKey
			}) {
			continue
		}
		other, err := r.workflow(ctx, dependency.Issue)
		if err != nil {
			return err
		}
		if other != nil {
			if input := other.Attempt(dependency.Attempt); input != nil {
				if err := r.visitNeeds(ctx, root, other, input, seen, reached); err != nil {
					return err
				}
			}
		}
	}
	return nil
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
	err := r.q.QueryRow(ctx, `
		select p.key, p.visibility = 'private' from issues i join projects p on p.key = i.project_key
		where i.key = $1`, issue).Scan(&project, &private)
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
	var issues []string
	for _, task := range tasks {
		issues = task.AppendReferenceIssues(issues)
	}
	owners, err := dependencyEvidenceIssues(ctx, q, tasks)
	if err != nil {
		return err
	}
	for _, issue := range owners {
		issues = append(issues, issue)
	}
	r := dependencyResultsReader{q: q}
	seen := map[string]bool{w.Issue: true}
	for _, issue := range issues {
		if _, read := seen[issue]; read {
			continue
		}
		allowed, err := r.visible(ctx, issue)
		if err != nil {
			return err
		}
		seen[issue] = allowed
	}
	for _, task := range tasks {
		task.FilterReferenceIssues(func(issue string) bool { return seen[issue] })
		task.DependencyInputs = slices.DeleteFunc(slices.Clone(task.DependencyInputs), func(input TaskDependencyResult) bool {
			owner := owners[input.Evidence]
			return owner != "" && !seen[owner]
		})
	}
	return nil
}

func dependencyEvidenceIssues(ctx context.Context, q store.Queryer, tasks []*PlanTask) (map[string]string, error) {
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
	return keys
}

// FilterReferenceIssues projects the task's stored issue references in a reader's copy.
func (task *PlanTask) FilterReferenceIssues(visible func(string) bool) bool {
	changed := task.ChildIssue != "" && !visible(task.ChildIssue)
	if changed {
		task.ChildIssue = ""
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
	inputs, ready := w.DependencyInputs(*task)
	return dependencyBasisMatches(w.Plan, *task, attempt, inputs, ready, w.dependencies[task.TaskKey()].legacy)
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
			       basis.blockers @> to_jsonb($4::text[]) and basis.blockers <@ to_jsonb($4::text[]),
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
			where accepted.issue_key = $1 and accepted.type = $2 and accepted.payload->>'receipt' = any($3::text[])
			order by accepted.payload->>'receipt', accepted.seq`, workflow.Issue, report.Event, receipts, workflow.blockedBy)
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
	current, ready, err := r.issueInputs(ctx, workflow)
	if err != nil || !ready {
		return nil, false, err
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
	for _, names := range [][]string{taskNeeds(task), task.Attests} {
		for _, id := range names {
			if ready, err := addChild(workflow.Plan.taskByID(id)); err != nil || !ready {
				return nil, false, err
			}
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.Issue == workflow.Issue && need.TaskKey != "" {
			if ready, err := addChild(workflow.Plan.TaskByKey(need.TaskKey)); err != nil || !ready {
				return nil, false, err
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
		result, err := r.taskResult(ctx, need.Issue, need.TaskKey, !task.Checking() && !task.Joins())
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
			if !workflow.Plan.SeparatelyMerges(task) {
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
		if slot == nil || slot.Cancelled || !w.Plan.SeparatelyMerges(task) {
			continue
		}
		slot.DeliveryReady = new(false)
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
	result TaskDependencyResult
	pull   int
	head   string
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
	if !pull.Protected {
		facts := workflow.pullFacts(pull)
		err := r.q.QueryRow(ctx, `
			select landed.issue_key, landed.repo, landed.number, landed.head_sha, landed.base_ref
			from pull_request_heads h
			`+store.AttributedPullRequestMergeTargetJoin+`
			where h.issue_key = $1 and h.repo = $2 and h.number = $3 and h.head_sha = $4
			  and h.pull_repository_id = $5 and h.pull_request_id = $6 and landed.merge_commit_sha = $7`,
			owner, repository, number, head, facts.repositoryID, facts.pullRequestID, merge).
			Scan(&owner, &repository, &number, &head, &base)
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
	// admission (store.IssueBlockerDeliveryJoin): the issue's latest outcome of the pull request's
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
		pull: number,
		head: head,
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

func (r *dependencyResultsReader) taskResult(ctx context.Context, issue, key string, needsDelivery bool) (*TaskDependencyResult, error) {
	workflow, err := r.workflow(ctx, issue)
	if err != nil || workflow == nil || !workflow.Plan.TaskForm() {
		return nil, err
	}
	task := workflow.Plan.TaskByKey(key)
	if task == nil {
		return nil, nil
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
	if !attempt.PassStands && !attempt.Delivered || !workflow.reviewReadyForSuccessor(attempt) {
		return nil, nil
	}
	if !attempt.Delivered {
		stands, err := r.attemptInputsStand(ctx, workflow, attempt)
		if err != nil || !stands {
			return nil, err
		}
	}
	return result, nil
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
	inputs, ready, err := r.inputs(ctx, workflow, *selected)
	if err != nil {
		return false, err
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
func ChildContainingMerges(ctx context.Context, q store.Queryer, child, repository string) ([]ContainingMerge, error) {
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
		input, err := reader.taskResult(ctx, child, task.TaskKey(), false)
		if err != nil || input == nil {
			return nil, err
		}
		if input.Revision == "" {
			continue
		}
		// One protected pull can stand for the child only if all of the
		// child's unmerged producing tasks belong to that repository.
		if !strings.EqualFold(input.Repository, repository) {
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
		if pull == nil || pull.State != "merged" || !strings.EqualFold(pull.Repository, repository) {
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
