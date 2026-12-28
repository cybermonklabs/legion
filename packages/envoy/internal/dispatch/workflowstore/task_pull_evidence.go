package workflowstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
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
	var issueRepositories []string
	var issueNumbers []int
	opening := w.OpeningGitHubReference
	if opening != nil && opening.Kind == "pull_request" && w.Plan.Source == "default" &&
		w.Repository != nil && strings.EqualFold(*w.Repository, opening.Repository) &&
		!slices.ContainsFunc(w.Plan.Tasks, PlanTask.ProducesWork) {
		repositories = append(repositories, strings.ToLower(opening.Repository))
		numbers = append(numbers, opening.Number)
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if p := attempt.PreparedPlacement; p != nil {
			issueRepositories = append(issueRepositories, strings.ToLower(p.Repository))
			issueNumbers = append(issueNumbers, p.PullRequest)
		}
		if PlanTask(attempt.Definition).ProducesWork() {
			if pull := ResultPullRequest(attempt); pull != nil {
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
	for _, task := range w.Plan.Tasks {
		if task.Role == "merger" && task.Repository != "" && task.PullRequest > 0 {
			issueRepositories = append(issueRepositories, strings.ToLower(task.Repository))
			issueNumbers = append(issueNumbers, task.PullRequest)
		}
	}
	rows, err := q.Query(ctx, taskPullEvidenceQuery, w.Issue, repositories, numbers, issueRepositories, issueNumbers)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p TaskPull
		var facts taskPullState
		var readiness *taskPullWindowReadiness
		var configured, baseCurrent, policyCurrent bool
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.BaseCommit, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner,
			&p.HeadRepository, &p.OriginalAuthor, &p.OriginalBranch, &facts.applicabilityBranch, &facts.applicabilityRepository,
			&facts.carriedReceipts, &facts.joinedReceipts, &facts.landedReceipts,
			&readiness, &configured, &baseCurrent, &policyCurrent); err != nil {
			return err
		}
		p.GitHubReadiness = readiness.forPull(p, configured, baseCurrent, policyCurrent)
		w.addPull(p, facts)
	}
	return rows.Err()
}

type taskPullWindowReadiness struct {
	Head                string                `json:"head"`
	BaseRef             string                `json:"base_ref"`
	Review              string                `json:"review"`
	Conflict            string                `json:"conflict"`
	NonCandidate        bool                  `json:"non_candidate"`
	HeadApprovals       int                   `json:"head_approvals"`
	AllApprovalsCurrent bool                  `json:"all_approvals_current"`
	OpenReviewRequests  *int                  `json:"open_review_requests"`
	Rules               *taskPullReviewPolicy `json:"rules"`
	HeadChecks          *struct {
		Commit   string          `json:"commit"`
		Contexts []taskPullCheck `json:"contexts"`
	} `json:"head_checks"`
}

type taskPullReviewPolicy struct {
	Required []string `json:"required"`
	Checks   struct {
		Read      bool
		CheckApps map[string][]int64
	} `json:"checks"`
	Reviews *struct {
		Approvals                                      int
		CodeOwners, LastPushApproval, ThreadResolution bool
		RequiredReviewers                              bool
	} `json:"reviews"`
}

type taskPullCheck struct {
	Name  string    `json:"name"`
	App   int64     `json:"app"`
	Run   int64     `json:"run"`
	State string    `json:"state"`
	At    time.Time `json:"at"`
}

func (o *taskPullWindowReadiness) forPull(p TaskPull, configured, baseCurrent, policyCurrent bool) *report.GitHubReadiness {
	if !configured {
		return nil
	}
	if o == nil {
		return &report.GitHubReadiness{State: report.GitHubReadinessUnknown}
	}
	fact := &report.GitHubReadiness{Head: o.Head, State: report.GitHubReadinessUnknown}
	switch {
	case o.Head != p.Head || o.BaseRef != p.Base:
		fact.State = report.GitHubReadinessStale
	case o.Review == "REVIEW_REQUIRED" || o.Review == "CHANGES_REQUESTED" ||
		o.OpenReviewRequests != nil && *o.OpenReviewRequests > 0 || baseCurrent && o.Conflict == "CONFLICTING":
		fact.State = report.GitHubReadinessNo
	case !o.NonCandidate && baseCurrent && policyCurrent && o.Conflict == "MERGEABLE" &&
		o.OpenReviewRequests != nil && *o.OpenReviewRequests == 0 && o.reviewPolicyMet() && o.requiredChecksEnded():
		fact.State = report.GitHubReadinessYes
	}
	return fact
}

func (o *taskPullWindowReadiness) reviewPolicyMet() bool {
	if o.Rules == nil || !o.Rules.Checks.Read || o.Rules.Reviews == nil {
		return false
	}
	reviews := o.Rules.Reviews
	if o.Review == "NONE" {
		return reviews.Approvals == 0 && !reviews.CodeOwners && !reviews.LastPushApproval &&
			!reviews.ThreadResolution && !reviews.RequiredReviewers
	}
	if (reviews.CodeOwners || reviews.RequiredReviewers || reviews.LastPushApproval) && !o.AllApprovalsCurrent {
		return false
	}
	return o.Review == "APPROVED" && o.HeadApprovals >= max(1, reviews.Approvals)
}

func (o *taskPullWindowReadiness) requiredChecksEnded() bool {
	for _, name := range o.Rules.Required {
		if checknames.DispatchWritten(name) {
			continue
		}
		if o.HeadChecks == nil || o.HeadChecks.Commit != o.Head {
			return false
		}
		pins := o.Rules.Checks.CheckApps[name]
		type source struct {
			app    int64
			status bool
		}
		latest := make(map[source]taskPullCheck)
		for _, check := range o.HeadChecks.Contexts {
			if check.Name != name || len(pins) != 0 && (check.Run == 0 || !slices.Contains(pins, check.App)) {
				continue
			}
			key := source{check.App, check.Run == 0}
			if prior, ok := latest[key]; !ok || check.Run > prior.Run || key.status && check.At.After(prior.At) {
				latest[key] = check
			}
		}
		if len(latest) < max(1, len(pins)) {
			return false
		}
		for _, check := range latest {
			switch check.State {
			case "COMPLETED", "SUCCESS", "FAILURE", "ERROR":
			default:
				return false
			}
		}
	}
	return true
}

const taskPullEvidenceQuery = `
	with known_subjects as (
		select b.repo, b.number, b.original_author, b.original_branch, true as bound
		from workflow_task_pull_requests b where b.issue_key = $1
		union all
		select distinct r.repo, r.number, null::text, null::text, false
		from unnest($2::text[], $3::integer[]) r(repo, number)
		where not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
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
	       case when (not s.bound or proof.own)
	                 and not h.base_sha_unordered
	                 and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
	                 and h.base_sha_event_at is not distinct from h.event_at
	            then coalesce(h.base_sha, '') else '' end,
	       proof.own and coalesce(` + store.ProtectedPullRequestMerge + `, false),
	       coalesce(case when ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.issue_key is distinct from h.issue_key
	                     then j.delivered_merge end, ''),
	       coalesce(case when ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
	                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
	       case when proof.own then h.repo else '' end,
	       coalesce(s.original_author, ''), coalesce(s.original_branch, ''),
	       case when pull_request_head_in_repo(h.repo, h.number) then coalesce(h.head_ref, '') else '' end,
	       coalesce(h.read_via, h.repo),
	       array(select c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and proof.own and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (h.state = 'merged' and (not c.joined_withdrawn or c.landed_sha = h.merge_commit_sha)
	                 or h.state = 'open' and not c.joined_withdrawn and ` + store.RepositoryDefaultBranch + ` = h.base_ref and c.base_sha = r.base_sha
	                   and not exists (
	                     select from workflow_task_carried_heads pending
	                     where (pending.issue_key, pending.repository, pending.pull_request, pending.base_ref, pending.head_sha, pending.base_sha) =
	                           (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
	                       and not pending.joined_withdrawn and pending.joined_scopes is not null
	                       and pending.joined_approvals -> -1 ->> 'confirmed_at' is null))),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.joined_scopes is not null),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.joined_scopes is not null
	               and c.landed_sha = h.merge_commit_sha),
	       w.github_readiness, watched.repo is not null,
	       coalesce(w.github_readiness->>'base' = workflow_task_readiness_base_tip(
	           h.base_ref, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)), false),
	       coalesce(w.github_readiness#>>'{rules,ref}' =
	          workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref)
	          and (w.github_readiness#>>'{rules,policy_at}')::timestamptz is not distinct from
	              (select max(p.recorded_at) from merge_window_readiness_policy_fences p where p.repo = w.repo), false)
	from subjects s cross join lateral (
		select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
		order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1
	) h` + taskPullRepositoryJoins + `
	cross join lateral (select (` + taskPullRepositoryProof + `) is true as own) proof
	left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)
	` + store.PullRequestMergeTargetJoin + `
	left join pull_request_window_facts w on w.repo = lower(h.repo) and w.number = h.number
	left join workflow_task_readiness_base_tips tip on tip.repo = lower(h.repo) and tip.base_ref = h.base_ref
	left join workflow_task_readiness_repositories watched on watched.repo = lower(h.repo)
	where s.bound or h.attribution_complete and (h.issue_key = $1 or not s.needs_issue and h.issue_key is null)
	order by h.repo, h.number`

// HasJoinedApproval reports whether the pull request's joined delivery holds an
// approval for the receipt. A nil pull request holds none.
func (w *TaskWorkflow) HasJoinedApproval(pull *TaskPull, receipt string) bool {
	return pull != nil && slices.Contains(w.pullFacts(pull).joinedReceipts, receipt)
}

// JoinedDeliveryOwed reports whether the receipt's joined delivery is approved
// on the protected pull request but has not landed.
func (w *TaskWorkflow) JoinedDeliveryOwed(pull *TaskPull, receipt *report.Receipt) bool {
	return pull != nil && pull.Protected && receipt != nil &&
		w.HasJoinedApproval(pull, receipt.ID) && !slices.Contains(w.pullFacts(pull).landedReceipts, receipt.ID)
}

func (w *TaskWorkflow) readLegacyTaskPulls(ctx context.Context, q store.Queryer) error {
	return readTaskRows(ctx, q, w.Issue, `
		with subjects as (
			select distinct lower(repo) as repo, number
			from pull_request_heads where issue_key = $1 and attribution_complete
		)
		select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
		       coalesce(`+store.ProtectedPullRequestMerge+`, false),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.issue_key is distinct from h.issue_key
		                     then j.delivered_merge end, ''),
		       coalesce(case when `+store.RepositoryDefaultBranch+` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
		                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
		       (`+taskPullRepositoryProof+`) is true,
		       array(select carried.receipt_id::text from workflow_task_carried_heads carried
		             where carried.issue_key = h.issue_key and carried.repository = lower(h.repo) and carried.pull_request = h.number
		               and carried.base_ref = h.base_ref and carried.head_sha = h.head_sha
		               and (h.state = 'merged' or h.state = 'open' and `+store.RepositoryDefaultBranch+` = h.base_ref and carried.base_sha = r.base_sha))
		from subjects s cross join lateral (
			select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
			order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1
		) h`+taskPullRepositoryJoins+`
		left join merge_window_repositories r on r.repo = lower(h.repo)
		left join repository_default_branches b on b.repo = lower(h.repo)
		`+store.PullRequestMergeTargetJoin+`
		where h.issue_key = $1 and h.attribution_complete order by h.repo, h.number`, func(row pgx.Rows) error {
		var p TaskPull
		var facts taskPullState
		var confirmed bool
		if err := row.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &confirmed, &facts.carriedReceipts); err != nil {
			return err
		}
		p.Protected = p.Protected && confirmed && commitid.Valid(p.Head) && !commitid.Zero(p.Head)
		w.addPull(p, facts)
		return nil
	})
}

// UndeliveredMerge is a selected task that owes a merge and has none. Why names the run whose start
// commit Dispatch does not hold, where that is what counts its work as changed, and is otherwise
// empty.
type UndeliveredMerge struct {
	Task string
	Why  string
}

// UndeliveredPositionalMerges reports the selected positional tasks that owe a merge and have none.
// A task the Legion daemon's published decision does not merge on its own owes none; a plan without
// that decision comes from an older daemon. Any other task's work is delivered by a protected merge
// of a pull attributed to the issue whose head is the commit the task's newest run passed, or the
// commit the newest run of a task that needs it passed. Work that changed nothing needs no merge
// only when the task has runs, every one of them observed a start commit equal to its end commit,
// no pull its runs name and no pull attributed to the issue at one of their commits lacks a
// protected merge, and the work of every task it needs is delivered. A run's report never stands in
// for that history.
func (w *TaskWorkflow) UndeliveredPositionalMerges() []UndeliveredMerge {
	if w.Plan == nil || w.Plan.TaskForm() {
		return nil
	}
	tasks := make(map[string]PlanTask, len(w.Plan.Tasks))
	runs := make(map[string][]StepRead, len(w.Plan.Tasks))
	for _, task := range w.Plan.Tasks {
		tasks[task.ID] = task
		var roles []string
		for _, word := range task.Steps {
			for _, name := range JoinedSteps(word) {
				role, _, _ := strings.Cut(name, ":")
				roles = append(roles, role)
			}
		}
		for _, step := range w.positionalSteps {
			if step.Generation == w.Plan.Generation && step.Task == task.ID && step.Kind == StepKindStep &&
				step.madeByDaemonSession() && step.Place >= 1 && step.Place <= len(roles) && step.Role == roles[step.Place-1] {
				runs[task.ID] = append(runs[task.ID], step)
			}
		}
	}
	passed := func(id string) (string, bool) {
		own := runs[id]
		if len(own) == 0 || !own[len(own)-1].MadeByDaemon() {
			return "", false
		}
		return AcceptedCommit(own[len(own)-1].Step)
	}
	merged := func(head string) bool {
		return slices.ContainsFunc(w.PullRequests, func(pull TaskPull) bool { return pull.Protected && strings.EqualFold(pull.Head, head) })
	}
	verdicts := make(map[string]bool, len(w.Plan.Tasks))
	var delivered func(id string) bool
	delivered = func(id string) bool {
		if verdict, held := verdicts[id]; held {
			return verdict
		}
		verdicts[id] = false
		verdict := unchangedTree(runs[id]) && !w.outstandingPull(runs[id]) &&
			!slices.ContainsFunc(taskNeeds(tasks[id]), func(need string) bool { return !delivered(need) })
		if head, done := passed(id); !verdict && done {
			verdict = merged(head) || slices.ContainsFunc(w.Plan.Tasks, func(other PlanTask) bool {
				needing, done := passed(other.ID)
				return done && slices.Contains(taskNeeds(other), id) && merged(needing)
			})
		}
		verdicts[id] = verdict
		return verdict
	}
	var missing []UndeliveredMerge
	for _, task := range w.Plan.Tasks {
		if task.MergesSeparately != nil && !*task.MergesSeparately || delivered(task.ID) {
			continue
		}
		owed := UndeliveredMerge{Task: task.ID}
		if at := slices.IndexFunc(runs[task.ID], func(run StepRead) bool { return !knownCommit(run.StartCommit) }); at >= 0 {
			run := runs[task.ID][at]
			owed.Why = fmt.Sprintf("Dispatch holds no start commit for %s's %s step %d, so its work counts as changed.",
				task.ID, run.Role, run.Place)
		}
		missing = append(missing, owed)
	}
	return missing
}

func (w *TaskWorkflow) outstandingPull(runs []StepRead) bool {
	return slices.ContainsFunc(runs, func(run StepRead) bool {
		if run.PullRequest != nil {
			if pull := w.Pull(run.PullRequest.Repo, run.PullRequest.Number); pull == nil || !pull.Protected {
				return true
			}
		}
		return slices.ContainsFunc(w.PullRequests, func(pull TaskPull) bool {
			return !pull.Protected && (strings.EqualFold(pull.Head, run.StartCommit) || strings.EqualFold(pull.Head, run.EndCommit))
		})
	})
}

func unchangedTree(runs []StepRead) bool {
	return len(runs) > 0 && !slices.ContainsFunc(runs, func(run StepRead) bool {
		return !knownCommit(run.StartCommit) || !knownCommit(run.EndCommit) || !strings.EqualFold(run.StartCommit, run.EndCommit)
	})
}

func knownCommit(id string) bool { return commitid.Valid(id) && !commitid.Zero(id) }

// LegacyMergedPull is the pull assigned before import. Head is empty until the merge is verified.
type LegacyMergedPull struct {
	Claim      string `json:"claim"`
	Launch     int64  `json:"launch"`
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Branch     string `json:"branch"`
	Head       string `json:"head"`
}

// ReadLegacyMergedPulls reads the assigned pulls of the session's still-current imported implementer launches.
func (w *TaskWorkflow) ReadLegacyMergedPulls(ctx context.Context, q store.Queryer, session string) ([]LegacyMergedPull, error) {
	var pulls []LegacyMergedPull
	for i := range w.Attempts {
		a := &w.Attempts[i]
		launch := a.LatestLaunch()
		if !a.Current || a.Definition.Role != "implementer" || launch == nil || launch.Retired ||
			launch.Session != session || launch.Agent == "" || launch.Placement == nil {
			continue
		}
		p := launch.Placement
		if p.PullRequest <= 0 || p.Repository == "" || p.PlaceKey == "" {
			continue
		}
		var imported bool
		err := q.QueryRow(ctx, `select exists (
			select from workflow_task_imports i where i.issue_key = $1 and i.plan_id::text = $2
			and i.contents->'attempts' @> jsonb_build_array(jsonb_build_object(
				'id', $3::text, 'launches', jsonb_build_array(jsonb_build_object(
					'number', $4::bigint, 'session', $5::text, 'agent_key', $6::text, 'placement', $7::jsonb))))
		)`,
			w.Issue, a.PlanID, a.ID, launch.Number, session, launch.Agent, p).Scan(&imported)
		if err != nil {
			return nil, err
		}
		if !imported {
			continue
		}
		pull, err := ReadTaskPullHead(ctx, q, p.Repository, p.PullRequest)
		if err != nil {
			return nil, err
		}
		assigned := LegacyMergedPull{Claim: launch.Agent, Launch: launch.Number, Repository: p.Repository,
			Number: p.PullRequest, Branch: p.PlaceKey}
		if pull.Issue == w.Issue && pull.Branch == p.PlaceKey && pull.State == "merged" &&
			pull.AttributionComplete && !pull.Ambiguous && pull.InRepository != nil && *pull.InRepository &&
			commitid.Valid(pull.Head) {
			assigned.Head = pull.Head
		}
		pulls = append(pulls, assigned)
	}
	return pulls, nil
}
