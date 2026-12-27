package workflowstore

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const taskPullRepositoryProof = `case
	when h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
		then lower(h.verified_head_repository) = lower(h.repo)
	when h.checked_at is not null then coalesce(c.head_in_repo, not f.cross_repository)
	end`

const taskPullRepositoryJoins = `
	left join merge_bot_pull_request_claims c on c.repo = h.repo and c.number = h.number
		and c.head_sha = h.head_sha and c.updated_at is not distinct from h.event_at
	left join lateral (
		select w.cross_repository from pull_request_window_facts w
		where lower(w.repo) = lower(h.repo) and w.number = h.number
			and w.head_sha = h.head_sha and w.event_at is not distinct from h.event_at
		order by (w.repo = h.repo) desc, w.repo collate "C" limit 1
	) f on true`

// TaskPullHead holds the current recorded head and whether its repository was verified at that revision.
type TaskPullHead struct {
	Repository, Head, Branch, Issue, Author string
	State                                   string
	EventAt, FactsAt                        *time.Time
	InRepository                            *bool
	AttributionComplete, Ambiguous          bool
}

// ReadTaskPullHead reads the original pull's current head and its repository evidence together.
func ReadTaskPullHead(ctx context.Context, q store.Queryer, repository string, number int) (TaskPullHead, error) {
	var current TaskPullHead
	err := q.QueryRow(ctx, `
		select h.repo, h.head_sha, h.head_ref, coalesce(h.issue_key, ''), h.event_at, h.facts_at, `+taskPullRepositoryProof+`,
		       coalesce(h.pull_request_author, (select d.author from delivery_pull_requests d
		         where lower(d.repo) = lower(h.repo) and d.number = h.number
		         order by (d.repo = h.repo) desc, d.repo collate "C" limit 1), ''),
		       h.state, h.attribution_complete,
		       exists (select from pull_request_heads other
		         where lower(other.repo) = $1 and other.number = $2 and other.repo <> h.repo)
		from pull_request_heads h`+taskPullRepositoryJoins+`
		where lower(h.repo) = $1 and h.number = $2
		order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C" limit 1`,
		strings.ToLower(repository), number).Scan(&current.Repository, &current.Head, &current.Branch, &current.Issue,
		&current.EventAt, &current.FactsAt, &current.InRepository, &current.Author, &current.State, &current.AttributionComplete, &current.Ambiguous)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return current, err
}

// ReadOpeningGitHubReference reads the immutable opening subject and any later verification of that subject.
func ReadOpeningGitHubReference(ctx context.Context, q store.Queryer, issue string, repository *string) (*model.OpeningGitHubReference, error) {
	var opened struct {
		ExternalLinks          []model.ExternalLink          `json:"external_links"`
		OpeningGitHubReference *model.OpeningGitHubReference `json:"opening_github_reference"`
	}
	var createdAt time.Time
	err := q.QueryRow(ctx, `select payload, created_at from events where issue_key = $1 and type = 'issue.created' order by seq limit 1`, issue).Scan(&opened, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	reference := opened.OpeningGitHubReference
	if reference == nil {
		reference = nativeGitHubOpening(opened.ExternalLinks)
	}
	if reference == nil || reference.Kind != "" || repository == nil || !strings.EqualFold(*repository, reference.Repository) {
		return reference, nil
	}
	err = q.QueryRow(ctx, `
		select payload->'opening_github_reference'->>'kind'
		from events where issue_key = $1 and type = 'issue.updated'
		  and payload->'opening_github_reference'->>'repository' = $2
		  and payload->'opening_github_reference'->>'number' = $3
		  and payload->'opening_github_reference'->>'kind' in ('issue', 'pull_request')
		order by seq desc limit 1`, issue, reference.Repository, strconv.Itoa(reference.Number)).Scan(&reference.Kind)
	if !errors.Is(err, pgx.ErrNoRows) {
		return reference, err
	}
	head, err := ReadTaskPullHead(ctx, q, reference.Repository, reference.Number)
	if err != nil {
		return nil, err
	}
	if head.InRepository != nil && *head.InRepository && commitid.Valid(head.Head) && head.Branch != "" &&
		(head.Issue == "" || head.Issue == issue) &&
		(opened.OpeningGitHubReference == nil || head.FactsAt != nil && head.FactsAt.After(createdAt)) {
		reference.Kind = "pull_request"
	}
	return reference, nil
}

func nativeGitHubOpening(links []model.ExternalLink) *model.OpeningGitHubReference {
	if len(links) != 1 || (links[0].Kind != "github_issue" && links[0].Kind != "github_pr") {
		return nil
	}
	kind, separator := "", "/issues/"
	if links[0].Kind == "github_pr" {
		kind, separator = "pull_request", "/pull/"
	}
	path, github := strings.CutPrefix(links[0].URL, "https://github.com/")
	repository, numberText, nativePath := strings.Cut(path, separator)
	if !github || !nativePath {
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(repository)
	number, numberErr := strconv.ParseUint(numberText, 10, 31)
	if err != nil || numberErr != nil || number == 0 {
		return nil
	}
	return &model.OpeningGitHubReference{Repository: refs.ExternalRepo(owner, name), Number: int(number), Kind: kind}
}

// OpeningTaskPull is the single assigned subject of a selected check-only opening-pull default.
func (w *TaskWorkflow) OpeningTaskPull() *TaskPull {
	opening := w.OpeningGitHubReference
	if opening == nil || w.Plan == nil || w.Plan.Source != "default" || slices.ContainsFunc(w.Plan.Tasks, PlanTask.ProducesWork) {
		return nil
	}
	for _, task := range w.Plan.Tasks {
		repository := task.Repository
		if repository == "" && w.Repository != nil {
			repository = *w.Repository
		}
		if task.Checking() && task.PullRequest == opening.Number && strings.EqualFold(repository, opening.Repository) {
			return w.Pull(repository, task.PullRequest)
		}
	}
	return nil
}

func (w *TaskWorkflow) readTaskPulls(ctx context.Context, q store.Queryer) error {
	if !w.Plan.TaskForm() {
		return w.readLegacyTaskPulls(ctx, q)
	}
	var repositories []string
	var numbers []int
	opening := w.OpeningGitHubReference
	if opening != nil && opening.Kind == "pull_request" && w.Plan.Source == "default" &&
		w.Repository != nil && strings.EqualFold(*w.Repository, opening.Repository) &&
		!slices.ContainsFunc(w.Plan.Tasks, PlanTask.ProducesWork) {
		repositories = append(repositories, strings.ToLower(opening.Repository))
		numbers = append(numbers, opening.Number)
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if attempt.Definition.ProducesWork() {
			if pull := attempt.ResultPullRequest(); pull != nil {
				repositories = append(repositories, strings.ToLower(pull.Repository))
				numbers = append(numbers, pull.Number)
				continue
			}
		}
		launch := attempt.LatestLaunch()
		if launch != nil && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			repositories = append(repositories, strings.ToLower(launch.Placement.Repository))
			numbers = append(numbers, launch.Placement.PullRequest)
		}
	}
	var assignedMergerRepos []string
	var assignedMergerPulls []int
	for _, task := range w.Plan.Tasks {
		if task.Role == "merger" && task.Repository != "" && task.PullRequest > 0 {
			assignedMergerRepos = append(assignedMergerRepos, strings.ToLower(task.Repository))
			assignedMergerPulls = append(assignedMergerPulls, task.PullRequest)
		}
	}
	rows, err := q.Query(ctx, taskPullEvidenceQuery, w.Issue, repositories, numbers, assignedMergerRepos, assignedMergerPulls)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p TaskPull
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&p.HeadRepository, &p.OriginalAuthor, &p.OriginalBranch, &p.carriedReceipts, &p.joinedReceipts, &p.landedReceipts,
			&p.repositoryID, &p.pullRequestID, &p.joinedMerge, &p.pendingJoiner, &p.attributedHere, &p.ambiguousAttribution,
			&p.stateAt); err != nil {
			return err
		}
		w.PullRequests = append(w.PullRequests, p)
	}
	return rows.Err()
}

const taskPullEvidenceQuery = `
	with known_subjects as (
		select b.repo, b.number, b.original_author, b.original_branch, true as bound
		from workflow_task_pull_requests b where b.issue_key = $1
		union all
		select distinct r.repo, r.number, null::text, null::text, false
		from unnest($2::text[], $3::integer[]) r(repo, number)
		where not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
		union
		select distinct lower(p.repo), p.number, null::text, null::text, false
		from workflow_run_reports report
		join pull_request_heads p using (pull_repository_id, pull_request_id)
		where report.issue_key = $1 and report.state in ('accepted', 'applied')
		  and not exists (select from workflow_task_pull_requests b where b.repo = lower(p.repo) and b.number = p.number)
	), subjects as (
		select repo, number, original_author, original_branch, bound, false as needs_issue from known_subjects
		union all
		select distinct r.repo, r.number, null::text, null::text, false, true
		from unnest($4::text[], $5::integer[]) r(repo, number)
		where not exists (select from known_subjects s where s.repo = r.repo and s.number = r.number)
		  and not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
	)
	select h.repo, h.number, case when s.bound and not proof.own then '' else h.head_sha end,
	       coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
	       proof.own and ` + store.ProtectedPullRequestMerge + `,
	       case when proof.own then h.repo else '' end,
	       coalesce(s.original_author, ''), coalesce(s.original_branch, ''),
	       array(select c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and proof.own and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and not c.joined_withdrawn
	               and (h.state = 'merged' or h.state = 'open' and r.default_branch = h.base_ref and c.base_sha = r.base_sha)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.joined_scopes is not null),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.joined_scopes is not null
	               and not c.joined_withdrawn and c.landed_sha = h.merge_commit_sha),
	       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
	       coalesce(case when proof.own and ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.issue_key is distinct from h.issue_key
	                     then j.delivered_merge end, ''),
	       coalesce(case when proof.own and ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
	                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
	       (h.issue_key is not distinct from $1 and h.attribution_complete),
	       (select count(*) > 1 from pull_request_heads other
	         where lower(other.repo) = lower(h.repo) and other.number = h.number
	           and other.issue_key = $1 and other.attribution_complete),
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end
	from subjects s cross join lateral (
		select observed.* from (
			select p.*, row_number() over (order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C") as observation_rank
			from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
		) observed
		where observed.observation_rank = 1 or observed.issue_key = $1 and observed.attribution_complete
	) h` + taskPullRepositoryJoins + `
	cross join lateral (select (` + taskPullRepositoryProof + `) is true as own) proof
	` + store.PullRequestDefaultBranchJoins + ` ` + store.PullRequestMergeTargetJoin + `
	where s.bound or h.attribution_complete and (h.issue_key = $1 or not s.needs_issue and h.issue_key is null)
	order by s.repo, h.number, h.observation_rank`

func (p *TaskPull) HasJoinedApproval(receipt string) bool {
	return p != nil && slices.Contains(p.joinedReceipts, receipt)
}

func (p *TaskPull) JoinedDeliveryOwed(receipt *report.Receipt) bool {
	return p != nil && p.Protected && receipt != nil &&
		p.HasJoinedApproval(receipt.ID) && !slices.Contains(p.landedReceipts, receipt.ID)
}

func (w *TaskWorkflow) readLegacyTaskPulls(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
		       `+store.ProtectedPullRequestMerge+`,
		       array(select c.receipt_id::text from workflow_task_carried_heads c
		             where c.issue_key = h.issue_key and c.repository = lower(h.repo) and c.pull_request = h.number
		               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
		               and (h.state = 'merged' or h.state = 'open' and r.default_branch = h.base_ref and c.base_sha = r.base_sha)),
		       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.issue_key is distinct from h.issue_key
		                     then j.delivered_merge end, ''),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
		                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
		       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end
		from pull_request_heads h `+store.PullRequestDefaultBranchJoins+` `+store.PullRequestMergeTargetJoin+`
		where h.issue_key = $1 and h.attribution_complete order by h.repo, h.number`, func(row pgx.Rows) error {
		var p TaskPull
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected, &p.carriedReceipts,
			&p.repositoryID, &p.pullRequestID, &p.joinedMerge, &p.pendingJoiner, &p.stateAt); err != nil {
			return err
		}
		p.attributedHere = true
		w.PullRequests = append(w.PullRequests, p)
		return nil
	})
}
