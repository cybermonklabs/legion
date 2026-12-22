package delivery

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TaskCIHead is a current branch subject, not the head of a pull request.
type TaskCIHead struct {
	Repo, Branch, SHA string
}

func TaskCIHeads(ctx context.Context, q store.Queryer, issue string) ([]TaskCIHead, error) {
	rows, err := q.Query(ctx, `select repo, branch, head_sha from check_states_task_branch_heads
		where issue_key = $1 and head_sha <> '' order by repo collate "C", branch collate "C"`, issue)
	if err != nil {
		return nil, fmt.Errorf("read task branch heads of %s: %w", issue, err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[TaskCIHead])
}

// TaskCIVersion fences a recovery read against a push that lands during it.
type TaskCIVersion struct {
	Head string
	At   *time.Time
}

// TaskCIRecovery reads the projection before asking GitHub, including deletions.
// Branches whose own pull request already supplies CI need no recovery.
func TaskCIRecovery(ctx context.Context, q store.Queryer, issue, repo string) (map[string]TaskCIVersion, map[string]bool, error) {
	rows, err := q.Query(ctx, `select branch, head_sha, pushed_at from check_states_task_branch_heads
		where issue_key = $1 and repo = lower($2)
		union all
		select head_ref, '', null from pull_request_heads
		where lower(repo) = lower($2) and state = 'open'
		  and (head_ref = 'legion/' || $1 or head_ref like 'legion/' || $1 || '.%')`, issue, repo)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	held, covered := map[string]TaskCIVersion{}, map[string]bool{}
	for rows.Next() {
		var branch string
		var version TaskCIVersion
		if err := rows.Scan(&branch, &version.Head, &version.At); err != nil {
			return nil, nil, err
		}
		if version.At == nil {
			covered[branch] = true
		} else {
			held[branch] = version
		}
	}
	return held, covered, rows.Err()
}

// KeepRecoveredTaskCIHead records a ref proved by the latest GitHub activity.
// A recovery that raced a push must not replace it, even at the same clock.
func KeepRecoveredTaskCIHead(ctx context.Context, q *store.Pool, issue, repo, branch, head string, at time.Time, prior TaskCIVersion) error {
	_, err := q.Exec(ctx, `with written as (
		insert into check_states_task_branch_heads (issue_key, repo, branch, head_sha, pushed_at)
		values ($1, lower($2), $3, $4, $5)
		on conflict (issue_key, repo, branch) do update
		set head_sha = excluded.head_sha, pushed_at = excluded.pushed_at
		where check_states_task_branch_heads.head_sha = $6
		  and check_states_task_branch_heads.pushed_at = $7
		  and excluded.pushed_at >= check_states_task_branch_heads.pushed_at
		  and excluded.head_sha <> check_states_task_branch_heads.head_sha
		returning issue_key
	) select check_states_owe(issue_key) from written`, issue, repo, branch, head, at, prior.Head, prior.At)
	return err
}

func (in *Intake) keepTaskCIPush(ctx context.Context, branch string, payload map[string]string) error {
	issue, ok := contracts.TaskBranchIssue(branch)
	head := payload["after"]
	pushedAt, err := time.Parse(time.RFC3339, payload["pushed_at"])
	if !ok || !commitid.Valid(head) || err != nil {
		return nil
	}
	repo, err := refs.IssueRepository(ctx, in.pool, issue)
	if err != nil {
		return err
	}
	if repo == nil || !strings.EqualFold(*repo, payload["repo"]) {
		return nil
	}
	if commitid.Zero(head) {
		head = ""
	}
	_, err = in.pool.Exec(ctx, `with written as (
		insert into check_states_task_branch_heads (issue_key, repo, branch, head_sha, pushed_at)
		values ($1, lower($2), $3, $4, $5)
		on conflict (issue_key, repo, branch) do update
		set head_sha = excluded.head_sha, pushed_at = excluded.pushed_at
		where excluded.pushed_at > check_states_task_branch_heads.pushed_at
		   or (excluded.pushed_at = check_states_task_branch_heads.pushed_at
		       and check_states_task_branch_heads.head_sha <> ''
		       and check_states_task_branch_heads.head_sha = $6
		       and check_states_task_branch_heads.head_sha <> excluded.head_sha)
		returning issue_key
	) select check_states_owe(issue_key) from written`, issue, *repo, branch, head, pushedAt, payload["before"])
	if err != nil {
		return fmt.Errorf("record the push of %s on %s: %w", branch, *repo, err)
	}
	return nil
}

func markTaskCIHeadsOwed(ctx context.Context, q *store.Pool) error {
	_, err := q.Exec(ctx, `select check_states_owe(issue_key) from (
		select distinct issue_key from check_states_task_branch_heads where head_sha <> ''
	) current_task_branches`)
	return err
}
