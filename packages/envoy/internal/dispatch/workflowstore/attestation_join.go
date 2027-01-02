package workflowstore

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func needsAttestationJoin(task PlanTask) bool {
	return task.ChildIssue == "" && (task.Testing() || task.ReviewsWork()) && task.PullRequest == 0 && len(task.Attests) > 1
}

func attestationProducer(task PlanTask) bool {
	return task.ChildIssue == "" && task.ProducesWork()
}

// AttestationPlanProblem describes the first check whose joined revision cannot be selected.
func (g *DependencyGraph) AttestationPlanProblem(ctx context.Context, plan *Plan) (string, error) {
	if !slices.ContainsFunc(plan.Tasks, needsAttestationJoin) {
		return "", nil
	}
	inherited, err := refs.IssueRepository(ctx, g.q, plan.Issue)
	if err != nil {
		return "", err
	}
	var inheritedRepo string
	if inherited != nil {
		inheritedRepo = *inherited
	}
	repositories := make(map[string]string, len(plan.Tasks))
	for _, task := range plan.Tasks {
		if attestationProducer(task) {
			repositories[task.ID] = strings.ToLower(cmp.Or(task.Repository, inheritedRepo))
		}
	}
	for _, check := range plan.Tasks {
		if !needsAttestationJoin(check) {
			continue
		}
		groups := make(map[string][]string)
		for _, id := range check.Attests {
			if repo, local := repositories[id]; local {
				groups[repo] = append(groups[repo], id)
			}
		}
		var joining []string
		for repo, inputs := range groups {
			if repo != "" && len(inputs) >= 2 {
				joining = append(joining, repo)
			}
		}
		if _, problem := selectAttestationRepository(check, inheritedRepo, joining); problem != "" {
			return problem, nil
		}
		for _, repo := range slices.Sorted(maps.Keys(groups)) {
			inputs := groups[repo]
			if repo == "" || len(inputs) < 2 {
				continue
			}
			var candidates []string
			add := func(id string) {
				if candidateRepo, local := repositories[id]; local && candidateRepo == repo && !slices.Contains(candidates, id) {
					candidates = append(candidates, id)
				}
			}
			for _, id := range taskNeeds(check) {
				add(id)
			}
			for _, need := range check.QualifiedNeeds {
				if input := plan.TaskByKey(need.TaskKey); need.Issue == plan.Issue && input != nil {
					add(input.ID)
				}
			}
			slices.Sort(candidates)
			joined, err := g.joinedAttestationTask(ctx, plan, inputs, candidates)
			if err != nil {
				return "", err
			}
			if joined == "" {
				return fmt.Sprintf("task %s attests %s without a joined revision. Add a join that needs these tasks and include it in attests",
					check.ID, strings.Join(inputs, ", ")), nil
			}
		}
	}
	return "", nil
}

func (g *DependencyGraph) joinedAttestationTask(ctx context.Context, plan *Plan, attested, needed []string) (string, error) {
	return selectAttestationJoin(attested, needed, func(id string) (map[string]bool, error) {
		start := plan.taskByID(id)
		if start == nil || !attestationProducer(*start) {
			return nil, nil
		}
		seen := make(map[DependencyNode]bool)
		if err := g.visitAttestationNeeds(ctx, plan, plan, *start, seen); err != nil {
			return nil, err
		}
		reached := make(map[string]bool, len(seen))
		for _, task := range plan.Tasks {
			if seen[taskMilestone(plan.Issue, task, TaskResult)] {
				reached[task.ID] = true
			}
		}
		return reached, nil
	})
}

func selectAttestationJoin(attested, needed []string, reach func(string) (map[string]bool, error)) (string, error) {
	for _, group := range [][]string{needed, attested} {
		covering := make(map[string]map[string]bool)
		for _, candidate := range group {
			reached, err := reach(candidate)
			if err != nil {
				return "", err
			}
			if !slices.ContainsFunc(attested, func(input string) bool { return !reached[input] }) {
				covering[candidate] = reached
			}
		}
		if len(covering) == 0 {
			continue
		}
		for candidate, reached := range covering {
			if !slices.ContainsFunc(slices.Collect(maps.Keys(covering)), func(other string) bool { return !reached[other] }) {
				return candidate, nil
			}
		}
		return "", nil
	}
	return "", nil
}

func (g *DependencyGraph) visitAttestationNeeds(ctx context.Context, root, plan *Plan, task PlanTask, seen map[DependencyNode]bool) error {
	if task.ChildIssue != "" {
		return nil
	}
	node := taskMilestone(plan.Issue, task, TaskResult)
	if seen[node] {
		return nil
	}
	seen[node] = true
	for _, id := range taskNeeds(task) {
		if input := plan.taskByID(id); input != nil {
			if err := g.visitAttestationNeeds(ctx, root, plan, *input, seen); err != nil {
				return err
			}
		}
	}
	for _, need := range task.QualifiedNeeds {
		if need.TaskKey == "" {
			continue
		}
		target := root
		if need.Issue != root.Issue {
			if err := g.load(ctx, []string{need.Issue}); err != nil {
				return err
			}
			target = g.issues[need.Issue].plan
		}
		if input := target.TaskByKey(need.TaskKey); input != nil {
			if err := g.visitAttestationNeeds(ctx, root, target, *input, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// JoinedLaunchBasis records which captured result supplied the launch, and the request before
// Dispatch resolved it to the stored placement.
type JoinedLaunchBasis struct {
	Attempt             string                    `json:"attempt"`
	Pull                *report.ResultPullRequest `json:"pull,omitempty"`
	RequestedRepository string                    `json:"requested_repository,omitempty"`
	RequestedRevision   string                    `json:"requested_revision,omitempty"`
	RequestedPull       int                       `json:"requested_pull,omitempty"`
}

func (b JoinedLaunchBasis) WithRequest(request report.Binding) JoinedLaunchBasis {
	b.RequestedRepository = request.Repository
	b.RequestedRevision = request.Revision
	b.RequestedPull = request.PullRequest
	return b
}

func (b JoinedLaunchBasis) MatchesRequest(request report.Binding) bool {
	return b.Attempt != "" && strings.EqualFold(b.RequestedRepository, request.Repository) &&
		b.RequestedRevision == request.Revision && b.RequestedPull == request.PullRequest
}

func (w *TaskWorkflow) JoinedLaunchBasis(attempt *TaskAttempt, number int64) JoinedLaunchBasis {
	return w.byAttempt[attempt.ID].joinedLaunches[number]
}

func (w *TaskWorkflow) RecordJoinedLaunchBasis(ctx context.Context, tx pgx.Tx, attempt *TaskAttempt, number int64, basis JoinedLaunchBasis) error {
	if basis.Attempt == "" || w.JoinedLaunchBasis(attempt, number).Attempt != "" {
		return nil
	}
	_, err := tx.Exec(ctx, `update workflow_task_attempts
		set task = jsonb_set(task, '{joined_launches}', coalesce(task->'joined_launches', '{}'::jsonb)
			|| jsonb_build_object($3::bigint::text, $4::jsonb))
		where issue_key = $1 and id = $2`, w.Issue, attempt.ID, number, basis)
	return err
}

func selectAttestationRepository(check PlanTask, inherited string, joining []string) (repository, problem string) {
	if len(joining) == 0 {
		return "", ""
	}
	source := strings.ToLower(cmp.Or(check.Repository, inherited))
	if slices.Contains(joining, source) {
		return source, ""
	}
	if check.Repository == "" && len(joining) == 1 {
		return joining[0], ""
	}
	slices.Sort(joining)
	choices := strings.Join(joining, ", ")
	if check.Repository != "" {
		return "", fmt.Sprintf("task %s selects repository %s, but its attested inputs need a join in %s. Choose a repository that holds those inputs or assign a pull request that joins the work",
			check.ID, source, choices)
	}
	return "", fmt.Sprintf("task %s has attested inputs that need joins in %s. Choose one of those repositories in the task or assign a pull request that joins the work",
		check.ID, choices)
}

// JoinedCheckRepository selects the repository of a captured join or reports why the plan cannot select one.
func (w *TaskWorkflow) JoinedCheckRepository(check *TaskAttempt) (repository, problem string) {
	task := PlanTask(check.Definition)
	if !needsAttestationJoin(task) {
		return "", ""
	}
	commits := make(map[string]map[string]bool)
	for _, edge := range check.Inputs {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil || !attestationProducer(PlanTask(input.Definition)) {
			continue
		}
		launch := receiptLaunch(input)
		if launch == nil || input.Report.Commit == "" {
			continue
		}
		repo := strings.ToLower(launch.Placement.Repository)
		if repo == "" {
			continue
		}
		if commits[repo] == nil {
			commits[repo] = make(map[string]bool)
		}
		commits[repo][strings.ToLower(input.Report.Commit)] = true
	}
	var joining []string
	for repo, heads := range commits {
		if len(heads) >= 2 {
			joining = append(joining, repo)
		}
	}
	return selectAttestationRepository(task, w.TaskSourceRepository(task), joining)
}

// JoinedReportPull keeps the joining report's own pull, including IDs proved for its report or launch.
func (w *TaskWorkflow) JoinedReportPull(join *TaskAttempt, repository string) *report.ResultPullRequest {
	named := ResultPullRequest(join)
	if named == nil || !strings.EqualFold(named.Repository, repository) {
		return nil
	}
	resolve := func(repositoryID, pullID int64) *report.ResultPullRequest {
		if repositoryID <= 0 || pullID <= 0 || !named.MatchesIdentity(repositoryID, pullID) {
			return nil
		}
		pull := *named
		pull.RepositoryID, pull.PullID = repositoryID, pullID
		return &pull
	}
	if pull := resolve(named.RepositoryID, named.PullID); pull != nil {
		return pull
	}
	state := w.byAttempt[join.ID]
	if pull := resolve(state.pullRepositoryID, state.pullRequestID); pull != nil {
		return pull
	}
	if launch := reportLaunch(join, repository); launch != nil && launch.Placement.PullRequest == named.Number {
		return resolve(launch.Placement.RepositoryID, launch.Placement.PullID)
	}
	return nil
}

func (w *TaskWorkflow) ObservedJoinedPull(named *report.ResultPullRequest) *TaskPull {
	if named == nil || named.RepositoryID <= 0 || named.PullID <= 0 {
		return nil
	}
	pull := w.Pull(named.Repository, named.Number)
	facts := w.pullFacts(pull)
	if named.RepositoryID != facts.repositoryID || named.PullID != facts.pullRequestID {
		return nil
	}
	return pull
}

func (w *TaskWorkflow) ObservedJoinedReportPull(join *TaskAttempt, repository string, named *report.ResultPullRequest) *TaskPull {
	pull := w.ObservedJoinedPull(named)
	if pull == nil || pull.Head != join.Report.Commit ||
		!strings.EqualFold(pull.HeadRepository, repository) || pull.State != "open" && pull.State != "merged" {
		return nil
	}
	return pull
}

func (w *TaskWorkflow) joinedBasisForPlacement(attempt *TaskAttempt, placement *report.Placement) JoinedLaunchBasis {
	if attempt.Report != nil {
		for _, launch := range attempt.Launches {
			if uint64(launch.Number) == attempt.Report.Launch && launch.Placement != nil && *launch.Placement == *placement {
				return w.JoinedLaunchBasis(attempt, launch.Number)
			}
		}
	}
	if launch := attempt.LatestLaunch(); launch != nil && launch.Placement != nil && *launch.Placement == *placement {
		return w.JoinedLaunchBasis(attempt, launch.Number)
	}
	return JoinedLaunchBasis{}
}

// ResolveAttestationJoins projects a local input ID without exposing the intervening plans.
// It also projects the selected checkout repository for older daemons while the authored plan retains its repository fields.
func (w *TaskWorkflow) ResolveAttestationJoins(ctx context.Context, q store.Queryer, requireAuthority func(*TaskAttempt, int64) (bool, error)) error {
	if !w.Plan.TaskForm() {
		return nil
	}
	reader := attestationAttempts{q: q, workflows: map[string]*TaskWorkflow{w.Issue: w}}
	for i := range w.Attempts {
		check := &w.Attempts[i]
		if !check.Current {
			continue
		}
		if check.Report != nil {
			if err := w.projectWaitingLegacyJoin(ctx, q, check, requireAuthority); err != nil {
				return err
			}
			continue
		}
		if launch := check.LatestLaunch(); launch != nil {
			if saved := w.JoinedLaunchBasis(check, launch.Number); saved.Attempt != "" {
				w.projectJoinedCheck(check, saved.Attempt, launch.Placement.Repository)
				continue
			}
			input, err := w.legacyJoinedInput(ctx, q, check, launch)
			if err != nil {
				return err
			}
			if input != nil {
				w.projectJoinedCheck(check, input.ID, launch.Placement.Repository)
			}
			continue
		}
		repo, problem := w.JoinedCheckRepository(check)
		if repo == "" || problem != "" {
			continue
		}
		input, _, err := w.joinedAttestationInput(ctx, &reader, check, repo)
		if err != nil {
			return err
		}
		if input != nil {
			w.projectJoinedCheck(check, input.ID, repo)
		}
	}
	return nil
}

func (w *TaskWorkflow) projectWaitingLegacyJoin(ctx context.Context, q store.Queryer, check *TaskAttempt, requireAuthority func(*TaskAttempt, int64) (bool, error)) error {
	launch := w.WaitingLegacyCheckout(check)
	if launch == nil {
		return nil
	}
	place, basis, err := w.LegacyJoinedSuccessor(ctx, q, check, launch)
	if errors.Is(err, ErrTaskStale) {
		return nil
	}
	if err != nil || place == nil {
		return err
	}
	allowed, err := requireAuthority(check, launch.Number)
	if err != nil || !allowed {
		return err
	}
	w.projectJoinedCheck(check, basis.Attempt, place.Repository)
	return nil
}

// WaitingLegacyCheckout requires the waiting receipt to be the only obstacle to a ready successor.
func (w *TaskWorkflow) WaitingLegacyCheckout(check *TaskAttempt) *AttemptLaunch {
	if !w.Open || check == nil || check.Report == nil || check.Report.Status != report.Accepted ||
		check.Decision != report.TaskWaiting || w.byAttempt[check.ID].decision != report.TaskWaiting || check.PassStands {
		return nil
	}
	launch := check.LatestLaunch()
	if launch == nil || launch.Retired || launch.Session == "" || launch.Placement == nil || launch.Placement.PullRequest != 0 ||
		testedHead(check, launch.Placement) != launch.Placement.Revision || !check.Report.ForLaunch(w.Issue, check.ID, uint64(launch.Number), launch.Session) {
		return nil
	}
	slot := w.Slot(check.TaskKey)
	if slot == nil || slot.Attempt != check.ID || slot.ClosedAt != nil || slot.Cancelled ||
		!w.launchReady(check, false, false) || !w.MatchesCurrentInputs(check) {
		return nil
	}
	return launch
}

func (w *TaskWorkflow) projectJoinedCheck(check *TaskAttempt, joined, repository string) {
	check.JoinedInputAttempt = joined
	if check.Definition.Repository == "" && check.Authority.Capability == nil &&
		!strings.EqualFold(repository, w.TaskSourceRepository(PlanTask(check.Definition))) {
		check.Definition.Repository = repository
	}
}

// JoinedAttestationInput finds the report that supplies the exact checkout for an unassigned check.
func (w *TaskWorkflow) JoinedAttestationInput(ctx context.Context, q store.Queryer, check *TaskAttempt, repository string) (*TaskAttempt, []string, error) {
	reader := attestationAttempts{q: q, workflows: map[string]*TaskWorkflow{w.Issue: w}}
	return w.joinedAttestationInput(ctx, &reader, check, repository)
}

// LegacyJoinedSuccessor refuses stale pull proof so a retry cannot fall back to the component revision.
func (w *TaskWorkflow) LegacyJoinedSuccessor(ctx context.Context, q store.Queryer, check *TaskAttempt, latest *AttemptLaunch) (*report.Placement, JoinedLaunchBasis, error) {
	var basis JoinedLaunchBasis
	joined, err := w.legacyJoinedInput(ctx, q, check, latest)
	if err != nil || joined == nil {
		return nil, basis, err
	}
	old := latest.Placement
	place := *old
	if ResultPullRequest(joined) == nil {
		place.Revision = joined.Report.Commit
		return &place, JoinedLaunchBasis{Attempt: joined.ID}, nil
	}
	named := w.JoinedReportPull(joined, old.Repository)
	pull := w.ObservedJoinedReportPull(joined, old.Repository, named)
	if pull == nil ||
		old.RepositoryID != 0 && old.RepositoryID != pull.RepositoryID {
		return nil, basis, ErrTaskStale
	}
	place.Repository, place.Revision, place.PullRequest = strings.ToLower(pull.Repository), pull.Head, pull.Number
	place.RepositoryID, place.PullID = named.RepositoryID, named.PullID
	return &place, JoinedLaunchBasis{Attempt: joined.ID, Pull: named}, nil
}

func (w *TaskWorkflow) legacyJoinedInput(ctx context.Context, q store.Queryer,
	check *TaskAttempt, launch *AttemptLaunch) (*TaskAttempt, error) {
	placement := launch.Placement
	if !check.Current || placement == nil || placement.PullRequest != 0 ||
		launch.EndResult != "" && (launch.EndResult != report.CheckoutMismatch || launch.Session != "") ||
		w.JoinedLaunchBasis(check, launch.Number).Attempt != "" {
		return nil, nil
	}
	joined, err := w.joinedInputAfterLegacyCheckout(ctx, q, check, placement)
	if err != nil || joined == nil || joined.Report.Commit == placement.Revision {
		return nil, err
	}
	imported, err := ImportedTaskWorktreePlacement(ctx, q, w.Issue, check.ID, placement)
	if err != nil || imported {
		return nil, err
	}
	return joined, nil
}

func (w *TaskWorkflow) joinedInputAfterLegacyCheckout(ctx context.Context, q store.Queryer,
	check *TaskAttempt, placement *report.Placement) (*TaskAttempt, error) {
	repository, _ := w.JoinedCheckRepository(check)
	if repository == "" || !strings.EqualFold(repository, placement.Repository) {
		return nil, nil
	}
	for _, edge := range slices.Backward(check.Inputs) {
		input := w.Attempt(edge.Attempt)
		if !edge.Attests || input == nil || input.Report == nil {
			continue
		}
		if !attestationProducer(PlanTask(input.Definition)) || reportLaunch(input, repository) == nil ||
			input.Report.Commit != placement.Revision {
			return nil, nil
		}
		joined, _, err := w.JoinedAttestationInput(ctx, q, check, repository)
		return joined, err
	}
	return nil, nil
}

func (w *TaskWorkflow) joinedAttestationInput(ctx context.Context, reader *attestationAttempts, check *TaskAttempt, repository string) (*TaskAttempt, []string, error) {
	definition := PlanTask(check.Definition)
	if !w.Plan.TaskForm() || repository == "" || !needsAttestationJoin(definition) {
		return nil, nil, nil
	}
	var attested, needed, names []string
	commits := make(map[string]bool)
	for _, edge := range check.Inputs {
		input := w.Attempt(edge.Attempt)
		if input == nil || !attestationProducer(PlanTask(input.Definition)) || reportLaunch(input, repository) == nil ||
			input.Report.Commit == "" {
			continue
		}
		if edge.Attests {
			attested = append(attested, input.ID)
			commits[strings.ToLower(input.Report.Commit)] = true
			names = append(names, input.Definition.ID)
		}
		if !edge.Attests || slices.Contains(taskNeeds(definition), input.Definition.ID) ||
			slices.ContainsFunc(definition.QualifiedNeeds, func(need TaskNeed) bool {
				return need.Issue == w.Issue && need.TaskKey == input.TaskKey
			}) {
			needed = append(needed, input.ID)
		}
	}
	if len(commits) < 2 {
		return nil, nil, nil
	}
	join, err := selectAttestationJoin(attested, needed, func(id string) (map[string]bool, error) {
		attempt := w.Attempt(id)
		task := w.Plan.TaskByKey(attempt.TaskKey)
		if task == nil || !attestationProducer(*task) || !w.localInputsMatchPlan(attempt, *task) ||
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
	task := PlanTask(attempt.Definition)
	if task.ChildIssue != "" {
		return nil
	}
	key := [2]string{workflow.Issue, attempt.ID}
	if seen[key] {
		return nil
	}
	seen[key] = true
	if workflow.Issue == root {
		reached[attempt.ID] = true
		if result := workflow.TaskResultAttempt(workflow.Slot(attempt.TaskKey)); result != nil &&
			workflow.inputStillStands(attempt, false) {
			reached[result.ID] = true
		}
	}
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
