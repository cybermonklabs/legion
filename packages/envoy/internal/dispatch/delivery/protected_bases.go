package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const configuredRepositories = `
	select key as project, lower(default_repo) as repo from projects where default_repo is not null
	union all
	select project_key, lower(repo) from issues where repo is not null`

// ProjectConfiguresRepository does not grant configuration authority through a pull request link.
func ProjectConfiguresRepository(ctx context.Context, q store.Queryer, project, repo string, visibleProjects []string) (bool, error) {
	var configured bool
	err := q.QueryRow(ctx, `select coalesce(
		bool_or($1='' or c.project=$1) and bool_and(c.project=any($3)), false)
		from (`+configuredRepositories+`) c where c.repo=lower($2)`, project, repo, visibleProjects).Scan(&configured)
	return configured, err
}

// PutProtectedBases replaces the explicit refs and promotes matching prior merges.
// Publish the returned events only after committing tx.
func PutProtectedBases(ctx context.Context, tx pgx.Tx, broker *events.Broker, refresh CloseBasisRefresh, repo string, bases []string) ([]string, []model.Event, error) {
	repo = strings.ToLower(repo)
	if err := lockProtectionPromotion(ctx, tx, repo, bases); err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `delete from repository_protected_bases
		where repo = $1 and source = 'explicit' and not (base_ref = any($2))`, repo, bases); err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `insert into repository_protected_bases (repo, base_ref, source)
		select $1, ref, 'explicit' from unnest($2::text[]) ref on conflict do nothing`, repo, bases); err != nil {
		return nil, nil, err
	}
	rows, err := tx.Query(ctx, `select distinct base_ref from repository_protected_bases where repo = $1 order by base_ref`, repo)
	if err != nil {
		return nil, nil, err
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, nil, err
	}
	written, err := reconcileProtection(ctx, tx, broker, refresh, repo, bases)
	return refs, written, err
}

func lockRepositoryProtection(ctx context.Context, tx pgx.Tx, repo string) error {
	_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('repository-protected-bases:' || $1, 0))`, repo)
	return err
}

func lockProtectionPromotion(ctx context.Context, tx pgx.Tx, repo string, bases []string) error {
	const query = `with bound as (
		select b.number,b.issue_key,b.carrier_issue from work_pr_bindings b
		where b.repo=$1 and exists (select from work_pr_finalized f where f.repo=b.repo and f.number=b.number)
	)
	select issue_key from work_pr_finalized where repo=$1 and issue_key is not null
		and ((base_ref=any($2) and outcome='merged' and not protected_base) or number in (select number from bound))
	union select issue_key from bound
	union select i.key from bound b join issues i on i.key=b.carrier_issue
	union select issue_key from pull_request_heads where lower(repo)=$1 and number in (select number from bound)
		and read_via is null and issue_key is not null`
	readIssues := func(tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, query, repo, bases)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	for {
		issues, err := readIssues(tx)
		if err != nil {
			return err
		}
		save, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		owners := make([]store.Owner, 0, len(issues))
		held := make(map[string]bool, len(issues))
		for _, issue := range issues {
			owners = append(owners, store.IssueOwner(issue))
			held[issue] = true
		}
		err = store.LockOwners(ctx, save, owners...)
		if err == nil {
			err = lockRepositoryProtection(ctx, save, repo)
		}
		var current []string
		if err == nil {
			current, err = readIssues(save)
		}
		if err != nil {
			_ = save.Rollback(ctx)
			return err
		}
		complete := true
		for _, issue := range current {
			complete = complete && held[issue]
		}
		if complete {
			if err := save.Commit(ctx); err != nil {
				return err
			}
			return lockFinalizationProjects(ctx, tx, current)
		}
		if err := save.Rollback(ctx); err != nil {
			return err
		}
	}
}

func reconcileProtection(ctx context.Context, tx pgx.Tx, broker *events.Broker, refresh CloseBasisRefresh, repo string, bases []string) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `select number from work_pr_finalized f where repo=$1
		and exists (select from work_pr_bindings b where b.repo=f.repo and b.number=f.number) order by number`, repo)
	if err != nil {
		return nil, err
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return nil, err
	}
	var written []model.Event
	for _, number := range numbers {
		resolved, err := readFinalization(ctx, tx, repo, number)
		if err != nil {
			return nil, err
		}
		more, err := refresh.writeFinalization(ctx, tx, broker, repo, number, resolved)
		if err != nil {
			return nil, err
		}
		written = append(written, more...)
	}
	return refresh.promoteProtectedMerges(ctx, tx, repo, bases, written)
}

func (refresh CloseBasisRefresh) promoteProtectedMerges(ctx context.Context, tx pgx.Tx, repo string, bases []string, written []model.Event) ([]model.Event, error) {
	rows, err := tx.Query(ctx, `with promoted as (
		update work_pr_finalized set protected_base=true
		where repo=$1 and base_ref=any($2) and outcome='merged' and not protected_base
		returning issue_key
	)
	select distinct p.issue_key,i.project_key from promoted p join issues i on i.key=p.issue_key order by p.issue_key`, repo, bases)
	if err != nil {
		return nil, err
	}
	type promotion struct{ issue, project string }
	promotions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (promotion, error) {
		var p promotion
		err := row.Scan(&p.issue, &p.project)
		return p, err
	})
	if err != nil {
		return nil, err
	}
	projects := make([]string, len(promotions))
	for i, p := range promotions {
		projects[i] = p.project
	}
	if err := events.LockEngineProjects(ctx, tx, projects); err != nil {
		return nil, err
	}
	for _, p := range promotions {
		written, err = refresh.refreshReceipt(ctx, tx, &p.issue, written)
		if err != nil {
			return nil, err
		}
	}
	return written, nil
}

const ProtectedBaseReadsChannel = "dispatch_protected_base_reads"

const protectedBaseRetry = time.Minute

func queueProtectedBaseReadAfterMerge(ctx context.Context, tx pgx.Tx, repo, base string) error {
	_, err := tx.Exec(ctx, `with queued as (
		insert into repository_protected_base_reads as r (repo,retry_at)
		select $1,clock_timestamp()
		where exists (select from (`+configuredRepositories+`) c where c.repo=$1)
			and not exists (select from repository_protected_bases where repo=$1 and base_ref=$2)
			and not exists (select from merge_window_repositories where lower(repo)=$1 and default_branch <> '')
		on conflict (repo) do update set retry_at=excluded.retry_at
			where r.last_error is null and r.retry_at > excluded.retry_at
		returning repo
	)
	select pg_notify($3,'') from queued`, repo, base, ProtectedBaseReadsChannel)
	return err
}

// RunProtectedBaseReads wakes on configured repository writes and at the next
// persisted retry. There is no timer when the queue is empty.
func RunProtectedBaseReads(ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, refresh CloseBasisRefresh, wake <-chan struct{}) {
	for ctx.Err() == nil {
		now := time.Now()
		next, err := processProtectedBaseSeed(ctx, pool, client, broker, refresh, now)
		if err != nil && ctx.Err() == nil {
			slog.Warn("dispatch delivery: seed protected base", "error", err)
			due := now.Add(protectedBaseRetry)
			next = &due
		}
		if next != nil && !next.After(now) {
			continue
		}
		var timer *time.Timer
		var due <-chan time.Time
		if next != nil {
			timer = time.NewTimer(time.Until(*next))
			due = timer.C
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

const canReadProtectedBase = `($1 or exists (
	select from merge_window_repositories w where lower(w.repo)=r.repo and w.default_branch <> ''
))`

func processProtectedBaseSeed(ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, refresh CloseBasisRefresh, now time.Time) (*time.Time, error) {
	var repo string
	var claimedUntil time.Time
	err := pool.QueryRow(ctx, `with due as (
		select repo from repository_protected_base_reads r where retry_at <= $2 and `+canReadProtectedBase+`
		order by retry_at,repo limit 1 for update skip locked
	)
	update repository_protected_base_reads r set retry_at=$3,last_error=null
	from due where r.repo=due.repo returning r.repo,r.retry_at`, client != nil, now, now.Add(protectedBaseRetry)).
		Scan(&repo, &claimedUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		var next time.Time
		err := pool.QueryRow(ctx, `select retry_at from repository_protected_base_reads r
			where retry_at is not null and `+canReadProtectedBase+` order by retry_at,repo limit 1`, client != nil).Scan(&next)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return &next, err
	}
	if err != nil {
		return nil, err
	}
	branch, readErr, retry := protectedDefaultBranch(ctx, pool, client, repo)
	if readErr != nil {
		_, err = pool.Exec(ctx, `update repository_protected_base_reads set last_error=$3,
			retry_at=case when $4 then retry_at end where repo=$1 and retry_at=$2`,
			repo, claimedUntil, readErr.Error(), retry)
		return &now, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var written []model.Event
	if branch != "" {
		bases := []string{branch}
		if err := lockProtectionPromotion(ctx, tx, repo, bases); err != nil {
			return nil, err
		}
		var claimed string
		err := tx.QueryRow(ctx, `select repo from repository_protected_base_reads
			where repo=$1 and retry_at=$2 for update`, repo, claimedUntil).Scan(&claimed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		tag, err := tx.Exec(ctx, `insert into repository_protected_bases as b(repo,base_ref,source)
		select $1,$2,'github_default' where
			exists (select from (`+configuredRepositories+`) c where c.repo=$1)
			or exists (select from merge_window_repositories where lower(repo)=$1)
		on conflict (repo) where source='github_default'
			do update set base_ref=excluded.base_ref where b.base_ref <> excluded.base_ref`, claimed, branch)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() > 0 {
			written, err = reconcileProtection(ctx, tx, broker, refresh, repo, bases)
			if err != nil {
				return nil, err
			}
		}
	}
	if _, err := tx.Exec(ctx, `delete from repository_protected_base_reads where repo=$1 and retry_at=$2`, repo, claimedUntil); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return &now, nil
}

const mergeWindowDefaultBranch = `(select default_branch from merge_window_repositories
	where lower(repo)=lower($1) and default_branch <> '' order by read_at desc limit 1)`

func StoredDefaultBranch(ctx context.Context, q store.Queryer, repo string) (string, error) {
	var branch string
	err := q.QueryRow(ctx, `select coalesce(`+mergeWindowDefaultBranch+`,
		(select base_ref from repository_protected_bases where repo=lower($1) and source='github_default'), '')`, repo).Scan(&branch)
	return branch, err
}

func protectedDefaultBranch(ctx context.Context, pool *store.Pool, client *githubapp.Client, repo string) (branch string, readErr error, retry bool) {
	var configured bool
	err := pool.QueryRow(ctx, `select coalesce(`+mergeWindowDefaultBranch+`,''),
		exists (select from (`+configuredRepositories+`) c where c.repo=$1)`, repo).Scan(&branch, &configured)
	if err != nil || branch != "" || !configured {
		return branch, err, err != nil
	}
	if client == nil {
		return "", githubapp.ErrNoAppKey, true
	}
	if _, _, err := refs.SplitGitHubRepo(repo); err != nil {
		return "", err, false
	}
	readCtx, cancel := context.WithTimeout(githubrate.WithCaller(ctx, "protected_base"), protectedBaseRetry/2)
	defer cancel()
	answer, err := readRepository(readCtx, client, repo)
	if err != nil {
		return "", err, !cannotSeeRepository(err)
	}
	if !strings.EqualFold(answer.FullName, repo) {
		return "", fmt.Errorf("GitHub names %s as %s", repo, answer.FullName), false
	}
	if answer.DefaultBranch == "" {
		return "", fmt.Errorf("GitHub did not name a default branch for %s", repo), true
	}
	return answer.DefaultBranch, nil, false
}
