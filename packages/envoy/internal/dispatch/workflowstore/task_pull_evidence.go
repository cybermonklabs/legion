package workflowstore

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//carry:part task_pull_head.go

//carry:part task_opening_reference.go

func (w *TaskWorkflow) readTaskPulls(ctx context.Context, q store.Queryer) error {
	if !w.Plan.TaskForm() {
		return w.readLegacyTaskPulls(ctx, q)
	}
	if err := w.readTaskLaunchPulls(ctx, q); err != nil {
		return err
	}
	var repositories []string
	var numbers []int
	var issueRepositories []string
	var issueNumbers []int
	var repositoryIDs, pullIDs []int64
	var reported []bool
	addSubject := func(pull report.ResultPullRequest, result bool) {
		repositories = append(repositories, strings.ToLower(pull.Repository))
		numbers = append(numbers, pull.Number)
		repositoryIDs = append(repositoryIDs, pull.RepositoryID)
		pullIDs = append(pullIDs, pull.PullID)
		reported = append(reported, result)
	}
	opening := w.taskOpeningReference()
	if pull := opening.PullRequest(); pull != nil && w.checkOnlyDefaultPlan() {
		addSubject(*pull, false)
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		if p := attempt.PreparedPlacement; p != nil {
			issueRepositories = append(issueRepositories, strings.ToLower(p.Repository))
			issueNumbers = append(issueNumbers, p.PullRequest)
		}
		slot := w.Slot(attempt.TaskKey)
		selected := selectedAttempt(slot, attempt)
		if attempt.BoundPull != nil {
			subject := *attempt.BoundPull
			subject.Repository = attempt.Definition.Repository
			addSubject(subject, false)
		}
		if slot != nil && !slot.Cancelled && w.TaskForAttempt(attempt).ProducesWork() {
			if pull := ResultPullRequest(attempt); pull != nil {
				subject := *pull
				state := w.byAttempt[attempt.ID]
				if state.pullRepositoryID != 0 && state.pullRequestID != 0 {
					subject.RepositoryID, subject.PullID = state.pullRepositoryID, state.pullRequestID
				} else if w.legacyReceipt(attempt) && subject.RepositoryID == 0 && subject.PullID == 0 {
					subject.RepositoryID, subject.PullID = launchAnchor(attempt)
				}
				// A released task keeps its result (TaskResultAttempt), and the CI of that result
				// still settles (SettleProducerCI), so its pull request is read as the selected
				// attempt's is.
				if !selected && w.TaskResultAttempt(slot) != attempt {
					fix, _ := w.ciRepairRound(slot, attempt)
					if slot.ClosedAt != nil || fix == "" || subject.RepositoryID <= 0 || subject.PullID <= 0 {
						continue
					}
				}
				addSubject(subject, true)
				continue
			}
		}
		if !selected || slot.ClosedAt != nil {
			continue
		}
		launch := attempt.LatestLaunch()
		if launch != nil && !launch.Retired && launch.Placement != nil && launch.Placement.PullRequest > 0 {
			p := launch.Placement
			addSubject(report.ResultPullRequest{Repository: p.Repository, Number: p.PullRequest,
				RepositoryID: p.RepositoryID, PullID: p.PullID}, false)
			reference := opening.PullRequest()
			if reference == nil && p.RepositoryID == 0 && p.PullID == 0 {
				reference = w.OpeningGitHubReference.PullRequest()
			}
			if reference != nil && reference.Number == p.PullRequest &&
				strings.EqualFold(reference.Repository, p.Repository) {
				addSubject(*reference, false)
			}
		}
	}
	for _, task := range w.Plan.Tasks {
		if task.Role == "merger" && task.Repository != "" && task.PullRequest > 0 {
			issueRepositories = append(issueRepositories, strings.ToLower(task.Repository))
			issueNumbers = append(issueNumbers, task.PullRequest)
		}
	}
	rows, err := q.Query(ctx, taskPullEvidenceQuery, w.Issue, repositories, numbers, issueRepositories, issueNumbers,
		repositoryIDs, pullIDs, reported)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p TaskPull
		var facts taskPullState
		var readiness *taskPullWindowReadiness
		var conflictInvalidatedAt *time.Time
		var configured, baseCurrent, rulesRefCurrent, latestIdentity bool
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.BaseCommit, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &facts.unownedJoin,
			&p.HeadRepository, &p.OriginalAuthor, &p.OriginalBranch, &facts.applicabilityBranch, &facts.applicabilityRepository,
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			&facts.carriedReceipts, &facts.joinedReceipts, &facts.landedReceipts, &facts.keptReceipts, &facts.provedReceipts,
			&readiness, &conflictInvalidatedAt, &configured, &baseCurrent, &rulesRefCurrent, &latestIdentity,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &facts.mergedAt, &facts.latest, &facts.namedObservationOnly); err != nil {
=======
			&facts.carriedReceipts, &facts.joinedReceipts, &facts.landedReceipts,
			&readiness, &conflictInvalidatedAt, &configured, &baseCurrent, &policyCurrent, &latestIdentity,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &facts.latest, &p.MergedAt); err != nil {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			return err
		}
		if facts.namedObservationOnly {
			w.addPull(p, facts)
			continue
		}
		sameReadinessSubject := facts.latest && configured && readiness != nil &&
			readiness.Head == p.Head && readiness.BaseRef == p.Base && !readiness.ReadAt.IsZero() &&
			facts.repositoryID > 0 && facts.pullRequestID > 0 &&
			readiness.RepositoryID == facts.repositoryID && readiness.PullID == facts.pullRequestID
		p.GitHubReadiness = readiness.forPull(p, configured, sameReadinessSubject, baseCurrent, rulesRefCurrent)
		facts.currentConflict = sameReadinessSubject && latestIdentity && baseCurrent &&
			(conflictInvalidatedAt == nil || readiness.ReadAt.After(*conflictInvalidatedAt)) && readiness.Conflict == "CONFLICTING"
		if sameReadinessSubject && rulesRefCurrent &&
			readiness.Rules != nil && readiness.Rules.Checks.Read {
			facts.reviewCheckPolicy = readiness
		}
		w.addPull(p, facts)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	return w.readOtherPullObservations(ctx, q)
}

// readOtherPullObservations reads the issue's attributed occurrences of its pulls that
// readTaskPulls does not keep: a spelling of a pull's name without ids beside its latest one, or
// another name with the immutable IDs of an accepted report. namedDeliveryPull, DeliveryPull and
// PullRequestsForClose read them, so two spellings stay ambiguous and a renamed pull still delivers.
func (w *TaskWorkflow) readOtherPullObservations(ctx context.Context, q store.Queryer) error {
	var seenRepos, namedRepos, heldNames []string
	var seenNumbers, namedNumbers, heldNumbers []int
	var heldRepositories, heldPulls []int64
	hold := func(repository string, number int, repositoryID, pullID int64) {
		if repositoryID > 0 && pullID > 0 {
			heldNames, heldNumbers = append(heldNames, strings.ToLower(repository)), append(heldNumbers, number)
			heldRepositories, heldPulls = append(heldRepositories, repositoryID), append(heldPulls, pullID)
		}
	}
	for i := range w.PullRequests {
		pull := &w.PullRequests[i]
		seenRepos, seenNumbers = append(seenRepos, pull.Repository), append(seenNumbers, pull.Number)
		namedRepos, namedNumbers = append(namedRepos, strings.ToLower(pull.Repository)), append(namedNumbers, pull.Number)
		facts := w.pullFacts(pull)
		hold(pull.Repository, pull.Number, facts.repositoryID, facts.pullRequestID)
	}
	for _, pull := range w.namedPullObservations {
		seenRepos, seenNumbers = append(seenRepos, pull.Repository), append(seenNumbers, pull.Number)
	}
	for i := range w.Attempts {
		attempt := &w.Attempts[i]
		state := w.byAttempt[attempt.ID]
		if reported := ResultPullRequest(attempt); reported != nil {
			namedRepos, namedNumbers = append(namedRepos, strings.ToLower(reported.Repository)), append(namedNumbers, reported.Number)
			if state.pullRepositoryID == 0 && state.pullRequestID == 0 {
				hold(reported.Repository, reported.Number, reported.RepositoryID, reported.PullID)
			} else {
				hold(reported.Repository, reported.Number, state.pullRepositoryID, state.pullRequestID)
			}
		} else {
			hold("", 0, state.pullRepositoryID, state.pullRequestID)
		}
	}
	if len(namedRepos) == 0 && len(heldRepositories) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, taskPullOtherObservationsQuery, w.Issue, seenRepos, seenNumbers,
		namedRepos, namedNumbers, heldRepositories, heldPulls, heldNames, heldNumbers)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var p TaskPull
		var facts taskPullState
		if err := rows.Scan(&p.Repository, &p.Number, &p.Head, &p.Merge, &p.State, &p.Base, &p.Protected,
			&facts.joinedMerge, &facts.pendingJoiner, &facts.unownedJoin, &facts.joinedReceipts, &facts.landedReceipts,
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &facts.mergedAt); err != nil {
=======
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &p.MergedAt); err != nil {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
			return err
		}
		p.RepositoryID, p.PullID = facts.repositoryID, facts.pullRequestID
		// The query leaves out every current (repo, number), so this key names only this occurrence.
		if w.pullState == nil {
			w.pullState = make(map[taskPullID]taskPullState)
		}
		w.pullState[taskPullID{p.Repository, p.Number}] = facts
		w.otherPullObservations = append(w.otherPullObservations, p)
	}
	return rows.Err()
}

// readOpenPullsForClose includes open pulls attributed to the issue before any task names them.
// It also keeps current open pulls from task evidence, including ones with pending attribution.
func (w *TaskWorkflow) readOpenPullsForClose(ctx context.Context, q store.Queryer) error {
	var repositories []string
	var numbers []int
	for pull := range w.pullObservations() {
		if pull.State == "open" {
			repositories = append(repositories, pull.Repository)
			numbers = append(numbers, pull.Number)
		}
	}
	rows, err := q.Query(ctx, openPullsForCloseQuery, w.Issue, repositories, numbers)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		pull := TaskPull{State: "open"}
		if err := rows.Scan(&pull.Repository, &pull.Number); err != nil {
			return err
		}
		w.closeOpenPulls = append(w.closeOpenPulls, pull)
	}
	return rows.Err()
}

// Choose the latest observation of each name before checking its owner or state. A current
// attributed merge can retire an open observation under another name only for the same GitHub pull.
const openPullsForCloseQuery = `
	with projected as (
		select * from unnest($2::text[], $3::integer[]) p(repo, number)
	), subjects as (
		select lower(repo) as repo, number from pull_request_heads
		where issue_key = $1 and attribution_complete
		union
		select lower(repo), number from projected
	), latest as (
		select h.*, (h.issue_key = $1 and h.attribution_complete) is true as attributed
		from subjects s cross join lateral (
			select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
			order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1
		) h
	)
	select h.repo, h.number from latest h
	where h.state = 'open'
	  and (h.attributed or exists (select from projected p where p.repo = h.repo and p.number = h.number))
	  and not exists (
		select from latest m
		where m.attributed and m.state = 'merged' and m.merge_commit_sha <> ''
		  and h.pull_repository_id > 0 and h.pull_request_id > 0
		  and m.pull_repository_id = h.pull_repository_id and m.pull_request_id = h.pull_request_id)
	order by h.repo, h.number`

//carry:part task_pull_readiness.go

const taskPullUnownedJoin = `proof.own and exists (
	select from pull_request_heads terminal
	where terminal.repo = j.repo and terminal.number = j.number and j.delivered_merge <> ''
	  and terminal.issue_key is null and terminal.attribution_complete
	  and terminal.pull_repository_id = h.pull_repository_id
	  and terminal.pull_request_id > 0 and terminal.pull_request_id <> h.pull_request_id
	  and not exists (
	      select from pull_request_heads observed
	      where observed.number = terminal.number and observed.pull_repository_id = terminal.pull_repository_id
	        and observed.pull_request_id = terminal.pull_request_id and observed.issue_key is not null))`

const taskPullApprovalHeldAtMerge = `h.state = 'merged' and exists (
	select from jsonb_to_recordset(c.joined_approvals)
	  as a(verification uuid[], confirmed_at timestamptz, ended_at timestamptz, observed_merge text)
	where joined_approval_holds_at(a.confirmed_at, a.ended_at, h.merged_at, a.observed_merge = h.merge_commit_sha)
	  and not exists (select from check_result_retractions retracted
	    where retracted.result_id = any(a.verification) and retracted.created_at < h.merged_at))`

func taskPullJoinedScopes(carried string) string {
	return carried + `.joined_scopes is not null and (h.state <> 'merged' or h.merged_at is null or exists (
	select from jsonb_to_recordset(` + carried + `.joined_approvals) as a(confirmed_at timestamptz)
	where a.confirmed_at < h.merged_at))`
}

// taskPullEvidenceQuery reads every stored observation of the issue's pulls. A subject's name
// reaches each spelling that carries GitHub's ids, and the latest spelling that carries none; GitHub's
// ids then reach the issue's attributed observations under another name (a rename). Each stored row
// is one observation; DeliveryPull and PullRequestsForClose decide which observations are one pull by
// their ids (pull_repository_id, pull_request_id).
var taskPullEvidenceQuery = `
	with requested as (
		select repo, number, min(nullif(repository_id, 0)) as repository_id, min(nullif(pull_id, 0)) as pull_id,
			count(distinct nullif(repository_id, 0)) > 1 or count(distinct nullif(pull_id, 0)) > 1 as conflicting,
			bool_or(reported) as reported
		from unnest($2::text[], $3::integer[], $6::bigint[], $7::bigint[], $8::boolean[]) r(repo, number, repository_id, pull_id, reported)
		group by repo, number
	), known_subjects as (
		select b.repo, b.number, b.original_author, b.original_branch, true as bound,
			coalesce(b.original_repository_id, r.repository_id) as repository_id,
			coalesce(b.original_pull_request_id, r.pull_id) as pull_id,
			coalesce(r.reported, false) as reported
		from workflow_task_pull_requests b left join requested r on r.repo = b.repo and r.number = b.number
		where b.issue_key = $1 and r.conflicting is not true
		  and (b.original_repository_id is null or r.repository_id is null or r.repository_id = b.original_repository_id)
		  and (b.original_pull_request_id is null or r.pull_id is null or r.pull_id = b.original_pull_request_id)
		union all
		select r.repo, r.number, null::text, null::text, false, r.repository_id, r.pull_id, r.reported
		from requested r
		where not r.conflicting
		  and not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
	), subjects as (
		select known_subjects.*, false as needs_issue from known_subjects
		union all
		select distinct r.repo, r.number, null::text, null::text, false, null::bigint, null::bigint, false, true
		from unnest($4::text[], $5::integer[]) r(repo, number)
		where not exists (select from requested s where s.repo = r.repo and s.number = r.number)
		  and not exists (select from workflow_task_pull_requests b where b.repo = r.repo and b.number = r.number)
	)
	select distinct on (h.repo, h.number) h.repo, h.number,
	       case when s.bound and not proof.own and not observation.named_only then '' else h.head_sha end,
	       coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
	       case when (not s.bound or proof.own)
	                 and not h.base_sha_unordered
	                 and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
	                 and h.base_sha_event_at is not distinct from h.event_at
	            then coalesce(h.base_sha, '') else '' end,
	       proof.own and coalesce(` + store.ProtectedPullRequestMerge + `, false),
	       coalesce(case when not observation.named_only and ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.issue_key is distinct from h.issue_key
	                     then j.delivered_merge end, ''),
	       coalesce(case when not observation.named_only and ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
	                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
	       ` + taskPullUnownedJoin + `,
	       case when proof.own then h.repo else '' end,
	       coalesce(s.original_author, ''), coalesce(s.original_branch, ''),
	       case when pull_request_head_in_repo(h.repo, h.number) then coalesce(h.head_ref, '') else '' end,
	       coalesce(h.read_via, h.repo),
	       array(select c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and proof.own and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (h.state = 'merged' and (not c.joined_withdrawn or c.landed_sha = h.merge_commit_sha)
	                 or h.state = 'open' and not c.joined_withdrawn and ` + store.RepositoryDefaultBranch + ` = h.base_ref and c.base_sha = ` + store.RecordedDefaultBranchTip + `
	                   and not exists (
	                     select from workflow_task_carried_heads pending
	                     where (pending.issue_key, pending.repository, pending.pull_request, pending.base_ref, pending.head_sha, pending.base_sha) =
	                           (c.issue_key, c.repository, c.pull_request, c.base_ref, c.head_sha, c.base_sha)
	                       and not pending.joined_withdrawn and pending.joined_scopes is not null
	                       and pending.joined_approvals -> -1 ->> 'confirmed_at' is null))),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (` + taskPullJoinedScopes("c") + ` or ` + taskPullApprovalHeldAtMerge + `)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and c.landed_sha = h.merge_commit_sha),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha and c.carry_kept
	               and h.state = 'open' and c.base_sha = ` + store.RecordedDefaultBranchTip + `),
	       array(select distinct proved.receipt_id::text from workflow_task_carried_heads proved
	             where proved.issue_key = $1 and proved.repository = lower(h.repo) and proved.pull_request = h.number
	               and proof.own and h.state = 'merged' and proved.base_ref = h.base_ref and proved.head_sha = h.head_sha
	               and (not proved.joined_withdrawn or proved.landed_sha = h.merge_commit_sha)
	               and (proved.base_sha = h.merge_commit_sha or proved.landed_sha = h.merge_commit_sha or exists (
	                 select from workflow_task_carried_heads approved
	                 where (approved.issue_key, approved.repository, approved.pull_request, approved.base_ref, approved.head_sha, approved.base_sha) =
	                       (proved.issue_key, proved.repository, proved.pull_request, proved.base_ref, proved.head_sha, proved.base_sha)
	                   and ` + taskPullJoinedScopes("approved") + `))),
	       w.github_readiness, w.github_readiness_invalidated_at, watched.repo is not null,
	       coalesce(w.github_readiness->>'base' = workflow_task_readiness_base_tip(
	           h.base_ref, tip.sha, tip.observed_at, r.default_branch, r.base_sha, greatest(r.read_at, r.base_moved_at)), false),
	       coalesce(w.github_readiness#>>'{rules,ref}' =
	          workflow_task_readiness_policy_ref(h.base_ref, h.head_sha, w.stack_head, w.stack_base, w.stack_base_ref), false),
	       coalesce(case when w.github_readiness->>'conflict' = 'CONFLICTING' then
	           h.repo = (select p.repo from pull_request_heads p
	                     where p.number = h.number and p.pull_repository_id = h.pull_repository_id
	                       and p.pull_request_id = h.pull_request_id
	                     order by p.event_at desc nulls last, p.checked_at desc nulls last,
	                       ((p.state, p.head_sha, p.base_ref) is distinct from (h.state, h.head_sha, h.base_ref)) desc,
	                       p.repo collate "C" limit 1)
	       end, false),
	       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end,
	       case when h.state = 'merged' then h.merged_at end,
	       h.repo = (select p.repo from pull_request_heads p where lower(p.repo) = lower(h.repo) and p.number = h.number
	                 order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1),
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	       observation.named_only
=======
	       h.merged_at
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	from subjects s cross join lateral (
		select p.* from pull_request_heads p
		where p.number = s.number and p.pull_repository_id = s.repository_id and p.pull_request_id = s.pull_id
		union all
		select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
		  and (s.repository_id is null or s.pull_id is null)
		  and (s.repository_id is null or p.pull_repository_id = s.repository_id)
		  and (s.pull_id is null or p.pull_request_id = s.pull_id)
		  and p.pull_repository_id > 0 and p.pull_request_id > 0
		union all (
		select p.* from pull_request_heads p where lower(p.repo) = s.repo and p.number = s.number
		  and s.repository_id is null and s.pull_id is null
		  and not (coalesce(p.pull_repository_id, 0) > 0 and coalesce(p.pull_request_id, 0) > 0)
		order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1)
		union all
		select p.* from pull_request_heads p
		where p.issue_key = $1 and p.attribution_complete and p.pull_repository_id > 0 and p.pull_request_id > 0
		  and (s.repository_id is null or s.pull_id is null)
		  and (s.repository_id is null or p.pull_repository_id = s.repository_id)
		  and (s.pull_id is null or p.pull_request_id = s.pull_id)
		  and exists (select from pull_request_heads n where lower(n.repo) = s.repo and n.number = s.number
		              and n.pull_repository_id = p.pull_repository_id and n.pull_request_id = p.pull_request_id)
		union all (
			select p.* from pull_request_heads p
			where s.reported and lower(p.repo) = s.repo and p.number = s.number
			  and ((s.repository_id is not null and p.pull_repository_id is distinct from s.repository_id)
			    or (s.pull_id is not null and p.pull_request_id is distinct from s.pull_id))
			  and p.attribution_complete and (p.issue_key = $1 or p.issue_key is null)
			order by p.event_at desc nulls last, p.checked_at desc nulls last, p.repo collate "C" limit 1)
	) h` + store.PullRequestRepositoryProofJoins + `
	cross join lateral (select
		(s.repository_id is not null and h.pull_repository_id is distinct from s.repository_id) or
		(s.pull_id is not null and h.pull_request_id is distinct from s.pull_id) as named_only
	) observation
	cross join lateral (select not observation.named_only and (` + store.PullRequestRepositoryProof + `) is true as own) proof
	left join merge_window_repositories r on r.repo = lower(h.repo)
	left join repository_default_branches b on b.repo = lower(h.repo)
	` + store.PullRequestMergeTargetJoin + `
	left join pull_request_window_facts w on w.repo = lower(h.repo) and w.number = h.number
	left join workflow_task_readiness_base_tips tip on tip.repo = lower(h.repo) and tip.base_ref = h.base_ref
	left join workflow_task_readiness_repositories watched on watched.repo = lower(h.repo)
	where (s.bound or h.attribution_complete and (h.issue_key = $1 or not s.needs_issue and h.issue_key is null))
	  and (lower(h.repo) = s.repo or h.attribution_complete and h.issue_key = $1)
	  and (observation.named_only or s.repository_id is null or s.pull_id is null or not (` + taskPullSupersededByIncomplete + `))
	order by h.repo, h.number, observation.named_only, (lower(h.repo) = s.repo and h.number = s.number) desc, s.bound desc`

// taskPullOtherObservationsQuery reads the issue's attributed pull occurrences other than the
// current ones ($2, $3) that share a lowercased name ($4, $5) or both immutable IDs ($6, $7). Only
// an occurrence whose repository is proven carries a delivering merge, its own or a joined one;
// its head and merge still count against a conflicting occurrence of the same pull.
var taskPullOtherObservationsQuery = `
	with held as (
		select * from unnest($6::bigint[], $7::bigint[], $8::text[], $9::integer[]) s(repository_id, pull_id, repo, number)
	)
	select h.repo, h.number, h.head_sha, coalesce(h.merge_commit_sha, ''), h.state, h.base_ref,
	       proof.own and coalesce(` + store.ProtectedPullRequestMerge + `, false),
	       case when proof.own then coalesce(case when ` + store.RepositoryDefaultBranch + ` = h.base_ref
	            and j.issue_key is distinct from h.issue_key then j.delivered_merge end, '') else '' end,
	       coalesce(case when ` + store.RepositoryDefaultBranch + ` = h.base_ref and j.state <> 'closed' and j.delivered_merge = ''
	                          and j.issue_key is distinct from h.issue_key then j.repo || '#' || j.number end, ''),
	       ` + taskPullUnownedJoin + `,
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and (` + taskPullJoinedScopes("c") + ` or ` + taskPullApprovalHeldAtMerge + `)),
	       array(select distinct c.receipt_id::text from workflow_task_carried_heads c
	             where c.issue_key = $1 and c.repository = lower(h.repo) and c.pull_request = h.number
	               and c.base_ref = h.base_ref and c.head_sha = h.head_sha
	               and c.landed_sha = h.merge_commit_sha),
	       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end,
	       case when h.state = 'merged' then h.merged_at end
	from pull_request_heads h` + store.PullRequestRepositoryProofJoins + `
	cross join lateral (
		select (` + store.PullRequestRepositoryProof + `) is true and not exists (
			select from held s where s.repository_id = h.pull_repository_id and s.pull_id = h.pull_request_id
			  and (` + taskPullSupersededByIncomplete + `)
		) as own
	) proof
=======
	       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end, h.merged_at
	from pull_request_heads h` + taskPullRepositoryJoins + `
	cross join lateral (select (` + taskPullRepositoryProof + `) is true as own) proof
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	` + store.PullRequestDefaultBranchJoins + `
	` + store.PullRequestMergeTargetJoin + `
	where h.issue_key = $1 and h.attribution_complete
	  and not exists (select from unnest($2::text[], $3::integer[]) seen(repo, number)
	                  where seen.repo = h.repo and seen.number = h.number)
	  and (exists (select from unnest($4::text[], $5::integer[]) named(repo, number)
	               where named.repo = lower(h.repo) and named.number = h.number)
	    or exists (select from held s where s.repository_id = h.pull_repository_id and s.pull_id = h.pull_request_id))
	order by h.repo, h.number`

// HasJoinedApproval reports whether the pull request's joined delivery holds an approval for the
// receipt: a carried row of the receipt with joined scopes, also one the gate withdrew, or, once
// the pull request merged, an approval of the receipt that held at the merge (joined_approval_holds_at)
// and none of whose Verification results was retracted before the recorded merge time, also where
// the gate or a plan change ended it before Dispatch recorded the merge. Once the pull request
// merged at a known time, a carried row counts only where the gate confirmed an approval of it
// before that time. Dispatch can hear of a merge after the gate approved the pull request it still
// read as open; that approval did not hold at the merge, and no landing can verify it, so the join
// stands as one the gate never approved and the post-merge proof decides (UnheldJoinedInputs). A
// retraction in the merge's recorded interval (GitHub records a merge to the second) leaves the
// approval held: the order is not known, and landing refuses an approval with a result retracted
// before the interval's end, so the delivery stays owed. Such an approval makes the delivery owed
// (JoinedDeliveryOwed); it delivers only once the landing of the approval verifies the merge's tree
// and Verification. A nil pull request holds none.
func (w *TaskWorkflow) HasJoinedApproval(pull *TaskPull, receipt string) bool {
	return pull != nil && slices.Contains(w.pullFacts(pull).joinedReceipts, receipt)
}

// JoinedDeliveryOwed reports whether the receipt's joined delivery is approved
// on the protected pull request but has not landed.
func (w *TaskWorkflow) JoinedDeliveryOwed(pull *TaskPull, receipt *report.Receipt) bool {
	return pull != nil && pull.Protected && receipt != nil &&
		w.HasJoinedApproval(pull, receipt.ID) && !slices.Contains(w.pullFacts(pull).landedReceipts, receipt.ID)
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
//carry:part task_legacy_pulls.go
=======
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
		               and (h.state = 'merged' or h.state = 'open' and `+store.RepositoryDefaultBranch+` = h.base_ref and carried.base_sha = r.base_sha)),
		       coalesce(h.pull_repository_id, 0), coalesce(h.pull_request_id, 0),
		       case when h.state = 'merged' then coalesce(h.merged_at, h.event_at) else h.event_at end, h.merged_at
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
			&facts.joinedMerge, &facts.pendingJoiner, &confirmed, &facts.carriedReceipts,
			&facts.repositoryID, &facts.pullRequestID, &facts.stateAt, &p.MergedAt); err != nil {
			return err
		}
		if w.Plan != nil {
			p.Protected = p.Protected && confirmed && commitid.Valid(p.Head) && !commitid.Zero(p.Head)
		}
		w.addPull(p, facts)
		return nil
	})
}

// UndeliveredPositionalMerges reports selected tasks with a pull but no merge
// at the head their current positional run passed.
func (w *TaskWorkflow) UndeliveredPositionalMerges() []string {
	if w.Plan == nil || w.Plan.TaskForm() {
		return nil
	}
	var missing []string
	for _, task := range w.Plan.Tasks {
		var roles []string
		for _, word := range task.Steps {
			for _, name := range JoinedSteps(word) {
				role, _, _ := strings.Cut(name, ":")
				roles = append(roles, role)
			}
		}
		var latest *StepRead
		for i := range w.positionalSteps {
			step := &w.positionalSteps[i]
			if step.Generation != w.Plan.Generation || step.Task != task.ID || step.Kind != StepKindStep ||
				!step.madeByDaemonSession() || step.Place < 1 || step.Place > len(roles) || step.Role != roles[step.Place-1] {
				continue
			}
			if latest != nil || step.PullRequest != nil {
				latest = step
			}
		}
		if latest == nil {
			continue
		}
		head, passed := AcceptedCommit(latest.Step)
		pull := latest.PullRequest
		if latest.MadeByDaemon() && passed && pull != nil {
			if merged := w.Pull(pull.Repo, pull.Number); merged != nil && merged.Protected && strings.EqualFold(merged.Head, head) {
				continue
			}
		}
		missing = append(missing, task.ID)
	}
	return missing
}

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
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
