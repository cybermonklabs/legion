package workflowstore

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AnswerPullObservations includes old report heads and check scopes, whose commits can outlive a pull's head.
func (w *TaskWorkflow) AnswerPullObservations(extra ...PullCutObservation) []PullCutObservation {
	observations := slices.Clone(extra)
	for pull := range w.pullObservations() {
		facts := w.pullFacts(pull)
		observations = append(observations, PullCutObservation{PullReference: PullReference{pull.Repository, pull.Number},
			RepositoryID: pull.RepositoryID, PullID: pull.PullID, Commits: []string{pull.Head, pull.Merge}, Branch: facts.applicabilityBranch})
		if pull.GitHubReadiness != nil {
			observations = append(observations, PullCutObservation{PullReference: PullReference{pull.Repository, pull.Number}, Commits: []string{pull.GitHubReadiness.Head}})
		}
	}
	add := func(repo string, number int, commits ...string) {
		if repo == "" || number <= 0 {
			return
		}
		if pull := w.Pull(repo, number); pull != nil {
			joined := w.pullFacts(pull).joinedMerge
			commits = slices.DeleteFunc(slices.Clone(commits), func(commit string) bool { return joined != "" && commit == joined })
		}
		observations = append(observations, PullCutObservation{PullReference: PullReference{repo, number}, Commits: commits})
	}
	placement := func(p *report.Placement) {
		if p != nil {
			add(p.Repository, p.PullRequest, p.Revision)
		}
	}
	if w.Plan != nil {
		for _, task := range w.Plan.Tasks {
			add(task.Repository, task.PullRequest)
		}
	}
	for _, a := range w.Attempts {
		add(a.Definition.Repository, a.Definition.PullRequest)
		placement(a.PreparedPlacement)
		for _, launch := range a.Launches {
			placement(launch.Placement)
		}
		if a.Report != nil {
			if p := ResultPullRequest(&a); p != nil {
				add(p.Repository, p.Number, a.Report.Commit, p.MergeCommit)
			}
		}
		if pull := a.BoundPull; pull != nil {
			add(pull.Repository, pull.Number)
		}
		for _, pull := range w.BranchPullChoices(&a) {
			add(pull.Repository, pull.Number, a.Report.Commit)
		}
		for _, check := range a.ReviewChecks {
			add(check.Repository, check.Number, check.Head)
		}
		if step := a.Step; step != nil && step.Repo != nil && step.PullRequest != nil {
			var end string
			if step.EndCommit != nil {
				end = *step.EndCommit
			}
			add(*step.Repo, *step.PullRequest, end)
		}
	}
	if opening := w.OpeningGitHubReference; opening != nil && opening.Kind != "issue" {
		add(opening.Repository, opening.Number)
		if w.Plan == nil {
			pull := report.TaskPull{Repository: opening.Repository, Number: opening.Number, RepositoryID: opening.RepositoryID, PullID: opening.PullID}
			if observed := w.Pull(opening.Repository, opening.Number); observed != nil {
				pull = *observed
			}
			observations = append(observations, PullCutObservation{PullReference: PullReference{opening.Repository, opening.Number}, OpeningPull: &pull})
		}
	}
	checked := func(key taskCheckHead, repository string, number int) {
		for pull := range w.pullObservations() {
			if pull.Number == number && strings.EqualFold(w.pullCheckRepository(pull), repository) {
				repository = pull.Repository
				break
			}
		}
		from := len(observations)
		add(repository, number, key.head)
		for i := from; i < len(observations); i++ {
			observations[i].CheckRepository = key.repository
		}
	}
	for key, state := range w.checkState {
		for _, number := range state.pullRequests {
			checked(key, key.repository, number)
		}
		if state.pullChecks != nil {
			for _, pull := range state.pullChecks.Pulls {
				checked(key, pull.Repository, pull.Number)
			}
		}
	}
	for _, source := range w.positionalSteps {
		step := source.Record()
		if step.Repo != nil && step.PullRequest != nil {
			add(*step.Repo, *step.PullRequest, source.EndCommit)
		}
	}
	for _, failure := range w.CIFailures {
		if attempt := w.Attempt(failure.Source); attempt != nil {
			if pull := ResultPullRequest(attempt); pull != nil {
				add(pull.Repository, pull.Number, failure.Head)
			}
		}
	}
	for i := range w.Tasks {
		if slot := &w.Tasks[i]; slot.Archive != nil {
			if attempt := w.ReleaseOwner(slot); attempt != nil {
				if pull := ResultPullRequest(attempt); pull != nil {
					add(pull.Repository, pull.Number, slot.Archive.Commit)
				}
			}
		}
	}
	return observations
}

// ReadAnswerPullObservations resolves the pull identity of delivery evidence in the same snapshot.
func (w *TaskWorkflow) ReadAnswerPullObservations(ctx context.Context, q store.Queryer, extra ...PullCutObservation) ([]PullCutObservation, error) {
	observations := w.AnswerPullObservations(extra...)
	var joinRepos, joinCommits []string
	for key, facts := range w.pullState {
		if facts.joinedMerge != "" {
			joinRepos, joinCommits = append(joinRepos, strings.ToLower(key.repository)), append(joinCommits, facts.joinedMerge)
		}
	}
	if len(joinRepos) != 0 {
		rows, err := q.Query(ctx, `select distinct h.repo, h.number, h.head_sha, h.merge_commit_sha
			from unnest($1::text[], $2::text[]) joined(repo, revision)
			join pull_request_heads h on lower(h.repo) = joined.repo and h.merge_commit_sha = joined.revision`, joinRepos, joinCommits)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p PullCutObservation
			var head, merge string
			if err := rows.Scan(&p.Repository, &p.Number, &head, &merge); err != nil {
				rows.Close()
				return nil, err
			}
			p.Commits = []string{head, merge}
			observations = append(observations, p)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	inputs := w.answerDependencyInputs()
	if len(inputs) != 0 {
		var issues, attempts, inputRepos, revisions []string
		var evidence []int64
		for _, input := range inputs {
			id, _ := strconv.ParseInt(input.Evidence, 10, 64)
			issues, attempts, inputRepos, revisions, evidence = append(issues, input.Issue), append(attempts, input.Attempt), append(inputRepos, input.Repository), append(revisions, input.Revision), append(evidence, id)
		}
		rows, err := q.Query(ctx, `with i as (
				select * from unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::bigint[]) i(issue, attempt, repo, revision, evidence))
			select coalesce(e.payload->>'repository', r.result_pull_request->>'repository', l.placement->>'repository', ''),
			coalesce((e.payload->>'number')::int, (r.result_pull_request->>'number')::int, (l.placement->>'pull_request')::int, 0), i.revision
			from i
			left join events e on e.id = i.evidence and e.type = 'pull_request.finalized'
			left join lateral (select result_pull_request from workflow_run_reports r where r.issue_key = i.issue and r.run_id::text = i.attempt
				and r.state in ('accepted', 'applied') order by seq desc limit 1) r on true
			left join lateral (select placement from workflow_run_launches l where l.issue_key = i.issue and l.run_id::text = i.attempt
				order by launch desc limit 1) l on true
			union
			select h.repo, h.number, i.revision from i join pull_request_heads h on lower(h.repo) = lower(i.repo)
				and (h.head_sha = i.revision or h.merge_commit_sha = i.revision)`, issues, attempts, inputRepos, revisions, evidence)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p PullCutObservation
			var revision string
			if err := rows.Scan(&p.Repository, &p.Number, &revision); err != nil {
				rows.Close()
				return nil, err
			}
			if p.Repository != "" && p.Number > 0 {
				p.Commits = []string{revision}
				observations = append(observations, p)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	var repositories []string
	var numbers []int
	for _, p := range observations {
		if p.Repository != "" && p.Number > 0 {
			repositories, numbers = append(repositories, strings.ToLower(p.Repository)), append(numbers, p.Number)
		}
	}
	if len(repositories) != 0 {
		rows, err := q.Query(ctx, `select h.repo, h.number, coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
			h.head_sha, coalesce(h.merge_commit_sha, ''), case when pull_request_head_in_repo(h.repo, h.number) then h.head_ref else '' end,
			exists (select from workflow_task_pull_requests b where b.issue_key = $1 and lower(b.repo) = lower(h.repo) and b.number = h.number),
			h.state, h.base_ref, case when not h.base_sha_unordered and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
				and h.base_sha_event_at is not distinct from h.event_at then coalesce(h.base_sha, '') else '' end,
			coalesce(pull_request_head_in_repo(h.repo, h.number) and (`+store.ProtectedPullRequestMerge+`), false)
			from unnest($2::text[], $3::integer[]) named(repo, number)
			join pull_request_heads h on lower(h.repo) = named.repo and h.number = named.number
			left join merge_window_repositories r on r.repo = lower(h.repo)
			left join repository_default_branches b on b.repo = lower(h.repo)`, w.Issue, repositories, numbers)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var p PullCutObservation
			var head, merge string
			var opening report.TaskPull
			if err := rows.Scan(&p.Repository, &p.Number, &p.RepositoryID, &p.PullID, &head, &merge, &p.Branch, &p.TaskBound,
				&opening.State, &opening.Base, &opening.BaseCommit, &opening.Protected); err != nil {
				rows.Close()
				return nil, err
			}
			p.Commits = []string{head, merge}
			p.TaskBound = p.TaskBound || IsLegionBranch(w.Issue, p.Branch)
			if ref := w.OpeningGitHubReference; w.Plan == nil && ref != nil && ref.Kind != "issue" &&
				strings.EqualFold(ref.Repository, p.Repository) && ref.Number == p.Number {
				opening.Repository, opening.Number, opening.Head, opening.Merge = p.Repository, p.Number, head, merge
				opening.RepositoryID, opening.PullID = p.RepositoryID, p.PullID
				p.OpeningPull = &opening
			}
			observations = append(observations, p)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	if len(repositories) != 0 {
		rows, err := q.Query(ctx, `select workflow_task_readiness_base_tip(
			r.default_branch, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at))
			from merge_window_repositories r
			left join workflow_task_readiness_base_tips tip on tip.repo = r.repo and tip.base_ref = r.default_branch
			where lower(r.repo) = any($1::text[])`, repositories)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var head *string
			if err := rows.Scan(&head); err != nil {
				rows.Close()
				return nil, err
			}
			if head != nil && *head != "" {
				observations = append(observations, PullCutObservation{VisibleCommits: []string{*head}})
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return observations, nil
}

func (w *TaskWorkflow) answerDependencyInputs() []report.TaskDependencyResult {
	var inputs []report.TaskDependencyResult
	if w.Plan != nil {
		for _, task := range w.Plan.Tasks {
			inputs = append(inputs, task.DependencyInputs...)
		}
	}
	for _, attempt := range w.Attempts {
		inputs = append(inputs, attempt.Definition.DependencyInputs...)
	}
	for _, slot := range w.Tasks {
		inputs = append(inputs, slot.DependencyInputs...)
		if slot.DelegatedResult != nil {
			inputs = append(inputs, *slot.DelegatedResult)
		}
	}
	return inputs
}

// DaemonHoldsAttempt uses custody rather than a caller-supplied task or team name.
func (w *TaskWorkflow) DaemonHoldsAttempt(project string, attempt *report.TaskAttempt) bool {
	return project == w.Project || project != "" && attempt != nil && attempt.TeamProject == project && w.TeamHoldsAttempt(attempt)
}

// TeamHoldsAttempt says whether the attempt's team still has its task.
func (w *TaskWorkflow) TeamHoldsAttempt(attempt *report.TaskAttempt) bool {
	if !attempt.Current || w.RevokedByFold(attempt) {
		return false
	}
	slot := w.Slot(attempt.TaskKey)
	return slot != nil && slot.Attempt == attempt.ID && slot.ClosedAt == nil && !slot.Cancelled && !slot.ReleaseRequired
}

// ImportedPulls holds the pull addresses of one import, by the plan task and the attempt that it sent them for.
type ImportedPulls struct {
	plan     string
	tasks    map[string]PullReference
	attempts map[string]importedAttemptPulls
}

type importedAttemptPulls struct {
	definition PullReference
	prepared   importedPlacement
	launches   map[int64]PullReference
}

type importedPlacement struct {
	PullReference
	Revision string
}

// ReadImportedPulls reads what the daemon of project sent. The import stored that project on each of its
// attempts, so the daemon of a project that the issue moved to later gets nothing here.
func (w *TaskWorkflow) ReadImportedPulls(ctx context.Context, q store.Queryer, project string) (ImportedPulls, error) {
	imported := ImportedPulls{tasks: make(map[string]PullReference), attempts: make(map[string]importedAttemptPulls)}
	var tasks []struct {
		ID          string `json:"id"`
		Repository  string `json:"repository"`
		PullRequest int    `json:"pull_request"`
	}
	var attempts []struct {
		ID                string            `json:"id"`
		Task              string            `json:"task"`
		PreparedPlacement *report.Placement `json:"prepared_placement"`
		Launches          []struct {
			Number    int64             `json:"number"`
			Placement *report.Placement `json:"placement"`
		} `json:"launches"`
	}
	err := q.QueryRow(ctx, `select i.plan_id::text, coalesce(i.contents#>'{plan,tasks}', '[]'), coalesce(i.contents->'attempts', '[]') ||
			coalesce((select jsonb_agg(c.contents->'attempt') from workflow_task_import_continuations c where c.issue_key = i.issue_key), '[]')
		from workflow_task_imports i where i.issue_key = $1 and i.plan_id is not null`, w.Issue).Scan(&imported.plan, &tasks, &attempts)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportedPulls{}, nil
	}
	if err != nil {
		return ImportedPulls{}, err
	}
	sent := make(map[string]PullReference, len(tasks))
	for _, task := range tasks {
		sent[task.ID] = PullReference{Repository: task.Repository, Number: task.PullRequest}
	}
	for _, input := range attempts {
		stored := w.Attempt(input.ID)
		if stored == nil || stored.TeamProject != project || stored.PlanID != imported.plan || stored.Task != input.Task {
			continue
		}
		pulls := importedAttemptPulls{definition: sent[input.Task], launches: make(map[int64]PullReference)}
		if p := input.PreparedPlacement; p != nil {
			pulls.prepared = importedPlacement{PullReference: PullReference{p.Repository, p.PullRequest}, Revision: p.Revision}
		}
		for _, launch := range input.Launches {
			if p := launch.Placement; p != nil {
				pulls.launches[launch.Number] = PullReference{p.Repository, p.PullRequest}
			}
		}
		imported.tasks[input.Task], imported.attempts[input.ID] = sent[input.Task], pulls
	}
	return imported, nil
}
