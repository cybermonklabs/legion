package workflowstore

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskPullHead holds the current recorded head and whether its repository was verified at that revision.
type TaskPullHead struct {
	Repository, Head, Branch, Issue, Author string
	State                                   string
	EventAt, FactsAt                        *time.Time
	InRepository                            *bool
	AttributionComplete, Ambiguous          bool
	LegacyOwnRepositoryObservation          bool
	// RepositoryID and PullRequestID are GitHub's ids of the pull request, 0 where none is stored.
	RepositoryID, PullRequestID int64
}

// Identified reports whether the head holds GitHub's ids of its pull request (R34).
func (h TaskPullHead) Identified() bool {
	return h.RepositoryID > 0 && h.PullRequestID > 0
}

// TaskPullBinding answers the issue and the task a pull request is bound to, and pgx.ErrNoRows where it has no binding.
func TaskPullBinding(ctx context.Context, q store.Queryer, repository string, number int) (issue, task string, err error) {
	err = q.QueryRow(ctx, `select issue_key, task_key from workflow_task_pull_requests where repo = $1 and number = $2`,
		repository, number).Scan(&issue, &task)
	return issue, task, err
}

// InsertTaskPullBinding keeps a verified pull identity for a task under the pull and issue locks.
func InsertTaskPullBinding(ctx context.Context, tx pgx.Tx, issue, task, repo string, number int, head TaskPullHead) (bool, error) {
	tag, err := tx.Exec(ctx, `
		insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_author, original_branch, original_repository_id, original_pull_request_id)
		values ($1, $2, $3, $4, nullif($5::text, ''), $6, $7, $8) on conflict (repo, number) do nothing`,
		strings.ToLower(repo), number, issue, task, head.Author, head.Branch, head.RepositoryID, head.PullRequestID)
	return tag.RowsAffected() == 1, err
}

func TaskBoundPullIdentity(ctx context.Context, q store.Queryer, issue, task, repository string, number int) (ReportPullIdentity, error) {
	var identity ReportPullIdentity
	err := q.QueryRow(ctx, `select coalesce(original_repository_id, 0), coalesce(original_pull_request_id, 0)
		from workflow_task_pull_requests where repo = $1 and number = $2 and issue_key = $3 and task_key = $4`,
		strings.ToLower(repository), number, issue, task).Scan(&identity.RepositoryID, &identity.PullID)
	return identity, err
}

// readTaskLaunchPulls gives the executing daemon the current name of the pull
// identified by the task's binding, or by its previous verified report.
func (w *TaskWorkflow) readTaskLaunchPulls(ctx context.Context, q store.Queryer) error {
	var attempts []string
	for i := range w.Attempts {
		a := &w.Attempts[i]
		task, slot := a.Definition, w.Slot(a.TaskKey)
		if task.PullRequest > 0 && a.PreparedPlacement == nil && (task.Role == "implementer" || task.Type == "implementation") &&
			selectedAttempt(slot, a) && slot.ClosedAt == nil {
			attempts = append(attempts, a.ID)
		}
	}
	if len(attempts) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, taskLaunchPullsQuery, w.Issue, attempts)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var attempt string
		var pull report.ResultPullRequest
		if err := rows.Scan(&attempt, &pull.Number, &pull.RepositoryID, &pull.PullID, &pull.Repository); err != nil {
			return err
		}
		w.Attempt(attempt).BoundPull = &pull
	}
	return rows.Err()
}

const taskLaunchPullsQuery = `
	select a.id::text, assigned.number, coalesce(held.repository_id, 0), coalesce(held.pull_id, 0),
	       case when lower(current.repo) = assigned.repo or current.issue_key = a.issue_key and current.attribution_complete
	            then current.repo else '' end
	from workflow_task_attempts a
	cross join lateral (values (lower(a.task->>'repository'), (a.task->>'pull_request')::integer)) assigned(repo, number)
	left join workflow_task_pull_requests b on b.issue_key = a.issue_key and b.task_key = a.task_key
		and b.repo = assigned.repo and b.number = assigned.number
	left join lateral (
		select r.pull_repository_id as repository_id, r.pull_request_id as pull_id
		from workflow_run_reports r join workflow_run_launches l using (issue_key, run_id, launch)
		where r.issue_key = a.issue_key and r.run_id = a.previous_attempt and r.state in ('accepted', 'applied', 'historical')
		  and (lower(coalesce(r.result_pull_request->>'repository', l.placement->>'repository')) = assigned.repo
		       or (l.placement->>'repository_id' = r.pull_repository_id::text
		           and l.placement->>'pull_id' = r.pull_request_id::text
		           and (l.placement->>'pull_request')::integer = assigned.number
		           and exists (select from workflow_task_attempts previous
		                       where previous.issue_key = a.issue_key and previous.id = r.run_id
		                         and previous.task_key = a.task_key
		                         and lower(previous.task->>'repository') = assigned.repo
		                         and (previous.task->>'pull_request')::integer = assigned.number)))
		  and coalesce(r.result_pull_request->>'number', l.placement->>'pull_request')::integer = assigned.number
		  and r.pull_identity_checked and r.pull_repository_id > 0 and r.pull_request_id > 0
		order by r.seq desc limit 1
	) prior on b.original_repository_id is null and b.original_pull_request_id is null
	cross join lateral (values (coalesce(b.original_repository_id, prior.repository_id),
	                            coalesce(b.original_pull_request_id, prior.pull_id))) held(repository_id, pull_id)
	left join lateral (
		select p.repo, p.issue_key, p.attribution_complete from pull_request_heads p
		where p.number = assigned.number and p.pull_repository_id = held.repository_id and p.pull_request_id = held.pull_id
		order by ` + store.BoundPullObservationOrder + ` limit 1
	) current on true
	where a.issue_key = $1 and a.id = any ($2::text[]::uuid[])
	  and (held.repository_id > 0 or held.pull_id > 0)`

// ReadTaskPullHead reads the original pull's current head and its repository evidence together.
func ReadTaskPullHead(ctx context.Context, q store.Queryer, repository string, number int) (TaskPullHead, error) {
	return scanTaskPullHead(q.QueryRow(ctx, taskPullHeadFields+`,
		exists (select from pull_request_heads other
			where lower(other.repo) = $1 and other.number = $2 and other.repo <> h.repo)`+taskPullHeadIdentityFields+`
		where lower(h.repo) = $1 and h.number = $2
		order by h.event_at desc nulls last, h.checked_at desc nulls last, h.repo collate "C" limit 1`,
		strings.ToLower(repository), number))
}

// ReadTaskPullHeadByID finds the newest observation of the original pull across repository names.
func ReadTaskPullHeadByID(ctx context.Context, q store.Queryer, repository string, number int, repositoryID, pullID int64) (TaskPullHead, error) {
	if repositoryID <= 0 || pullID <= 0 {
		return TaskPullHead{}, nil
	}
	return readIdentifiedTaskPullHead(ctx, q, report.ResultPullRequest{
		Repository: repository, Number: number, RepositoryID: repositoryID, PullID: pullID,
	}, true)
}

// ReadTaskPullHeadForPull uses immutable pull IDs when the binding records them.
func ReadTaskPullHeadForPull(ctx context.Context, q store.Queryer, pull report.ResultPullRequest) (TaskPullHead, error) {
	if pull.RepositoryID == 0 && pull.PullID == 0 {
		return ReadTaskPullHead(ctx, q, pull.Repository, pull.Number)
	}
	if pull.RepositoryID <= 0 || pull.PullID <= 0 {
		return TaskPullHead{}, nil
	}
	return readIdentifiedTaskPullHead(ctx, q, pull, false)
}

func readIdentifiedTaskPullHead(ctx context.Context, q store.Queryer, pull report.ResultPullRequest, checkAliases bool) (TaskPullHead, error) {
	ambiguous := `false`
	if checkAliases {
		ambiguous = `exists (select from pull_request_heads other
			where other.number = s.number and other.pull_repository_id = s.repository_id and other.pull_request_id = s.pull_id
			  and other.repo <> h.repo and other.event_at is not distinct from h.event_at
			  and (other.head_sha, other.state, other.base_ref) is distinct from (h.head_sha, h.state, h.base_ref))`
	}
	return scanTaskPullHead(q.QueryRow(ctx, taskPullHeadFields+`, `+ambiguous+taskPullHeadIdentityFields+`
		cross join (select $1::integer as number, $2::bigint as repository_id, $3::bigint as pull_id, $4::text as repo) s
		where h.number = s.number and h.pull_repository_id = s.repository_id and h.pull_request_id = s.pull_id
		  and not (`+taskPullSupersededByIncomplete+`)
		order by h.event_at desc nulls last,
			((`+store.PullRequestRepositoryProof+`) is false) desc,
			h.checked_at desc nulls last, (h.base_ref <> '') desc, h.repo collate "C" limit 1`,
		pull.Number, pull.RepositoryID, pull.PullID, strings.ToLower(pull.Repository)))
}

var taskPullSupersededByIncomplete = `exists (
	select from pull_request_heads n
	where lower(n.repo) = s.repo and n.number = s.number
	  and (` + commitReadMarked("n") + ` or (
	    (nullif(n.pull_repository_id, 0) is null or nullif(n.pull_request_id, 0) is null)
	    and (nullif(n.pull_repository_id, 0) is null or n.pull_repository_id = s.repository_id)
	    and (nullif(n.pull_request_id, 0) is null or n.pull_request_id = s.pull_id)
	  ))
	  and (coalesce(n.event_at, '-infinity'), coalesce(n.checked_at, '-infinity')) >
	      (coalesce(h.event_at, '-infinity'), coalesce(h.checked_at, '-infinity'))
)`

const taskPullHeadFields = `
		select h.repo, h.head_sha, h.head_ref, coalesce(h.issue_key, ''), h.event_at, h.facts_at, ` + store.PullRequestRepositoryProof + `,
		       coalesce(h.pull_request_author, ''), h.state, h.attribution_complete,
		       coalesce(lower(h.verified_head_repository) = lower(h.repo)
		         and h.verified_repository_head_sha = h.head_sha and h.verified_repository_event_at = h.event_at
		         and h.verified_repository_pull_repository_id is null and h.verified_repository_pull_request_id is null, false)`

var taskPullHeadIdentityFields = `,
		       case when ` + commitReadMarked("h") + ` then 0 else coalesce(h.pull_repository_id, 0) end,
		       case when ` + commitReadMarked("h") + ` then 0 else coalesce(h.pull_request_id, 0) end
		from pull_request_heads h` + store.PullRequestRepositoryProofJoins

func scanTaskPullHead(row pgx.Row) (TaskPullHead, error) {
	var current TaskPullHead
	err := row.Scan(&current.Repository, &current.Head, &current.Branch, &current.Issue,
		&current.EventAt, &current.FactsAt, &current.InRepository, &current.Author, &current.State, &current.AttributionComplete,
		&current.LegacyOwnRepositoryObservation, &current.Ambiguous,
		&current.RepositoryID, &current.PullRequestID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return current, err
}
