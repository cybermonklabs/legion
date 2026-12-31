package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const (
	repositoryBranchStaleAfter       = 24 * time.Hour
	repositoryBranchOwedAfter        = time.Hour
	repositoryBranchHiddenRetryAfter = time.Hour
	repositoryBranchRetryAfter       = 2 * WindowReconcileInterval
	repositoryBranchPassLimit        = 45 * time.Second
	repositoryBranchReadLimit        = 25 * time.Second
	repositoryBranchWriteLimit       = 15 * time.Second
	repositoryBranchDelayLimit       = 5 * time.Second
)

type repositoryBranchSchedule struct {
	staleAfter, owedAfter time.Duration
}

var repositoryBranchReads = repositoryBranchSchedule{staleAfter: repositoryBranchStaleAfter, owedAfter: repositoryBranchOwedAfter}

const repositoryBranchCorrectionBatch = 500

const repositoryBranchesQuery = `
	with repositories as (
		select lower(default_repo) as repo from projects where default_repo is not null
		union
		select lower(repo) from issues where repo is not null
		union
		select lower(repo) from pull_request_heads where issue_key is not null and attribution_complete
		union
		select lower(repo) from delivery_pull_requests where issue_key is not null
	)
	select repositories.repo, read.due from repositories
	cross join lateral (
		select exists (
			select from (select key, default_repo from projects union select project_key, repo from issues) n(project, repo)
			where lower(n.repo) = repositories.repo and not exists (select from project_repository_ids r
				where r.project = n.project and r.repo = repositories.repo)) as missing
	) id
	left join repository_default_branches b using (repo)
	left join repository_default_branch_read_retries retry using (repo)
	cross join lateral (
		select (b.read_at is null or b.read_at <= statement_timestamp() - $1::interval or id.missing
				or b.read_owed_at is not null and greatest(b.read_at, retry.retry_at) <= statement_timestamp() - $3::interval)
			and (retry.retry_at is null or retry.retry_at <= statement_timestamp()) as due
	) read
	where (read.due or b.corrections_after is not null)
		and ($2::text = '' or repositories.repo = $2)
	order by read.due desc, coalesce(retry.retry_at, case when not id.missing then b.read_at end) nulls first, repositories.repo`

func refreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	return refreshRepositoryBranchesOn(ctx, pool, broker, client, repository, repositoryBranchReads)
}

func refreshRepositoryBranchesOn(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string,
	schedule repositoryBranchSchedule,
) error {
	pass, cancel := context.WithTimeout(ctx, repositoryBranchPassLimit)
	defer cancel()
	return refreshRepositoryBranchesIn(ctx, pass, pool, broker, client, repository, schedule)
}

func refreshRepositoryBranchesIn(ctx, pass context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string,
	schedule repositoryBranchSchedule,
) error {
	pass = githubrate.WithCaller(pass, "repository_branches")
	rows, err := pool.Query(pass, repositoryBranchesQuery, schedule.staleAfter, repository, schedule.owedAfter)
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	repositories, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct {
		Repo    string
		ReadDue bool
	}])
	if err != nil {
		return fmt.Errorf("list the repositories Dispatch resolves: %w", err)
	}
	var failures []error
	for i, due := range repositories {
		if err := pass.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if due.ReadDue {
			retry, err := recordRepositoryFromGitHub(pass, pool, broker, client, due.Repo)
			if err != nil && !cannotSeeRepository(err) {
				failures = append(failures, err)
			}
			if err != nil && ctx.Err() == nil && (i == 0 || pass.Err() == nil) {
				if err := delayRepositoryRead(ctx, pool, due.Repo, retry); err != nil {
					failures = append(failures, err)
				}
			}
		}
		if err := correctFinalizedPullRequests(pass, pool, broker, due.Repo); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

type repositoryRetry struct {
	at          time.Time
	writeFailed bool
}

func recordRepositoryFromGitHub(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) (repositoryRetry, error) {
	readAt := time.Now()
	retry := repositoryRetry{at: readAt.Add(repositoryBranchRetryAfter)}
	readCtx, cancelRead := context.WithTimeout(ctx, repositoryBranchReadLimit)
	answer, err := readRepository(readCtx, client, repo)
	cancelRead()
	if err != nil {
		if cannotSeeRepository(err) {
			retry.at = readAt.Add(repositoryBranchHiddenRetryAfter)
		}
		return retry, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if answer.DefaultBranch == "" {
		return retry, fmt.Errorf("read the default branch of %s: GitHub returned none", repo)
	}
	retry.writeFailed = true
	if err := errors.Join(recordRepositoryBranch(ctx, pool, broker, repo, answer.DefaultBranch, readAt),
		recordProjectRepositoryIDs(ctx, pool, repo, answer.ID)); err != nil {
		return retry, err
	}
	return retry, endRepositoryWait(ctx, pool, repo)
}

func endRepositoryWait(ctx context.Context, pool *store.Pool, repo string) error {
	if _, err := duty.ExecFenced(ctx, pool, `delete from repository_default_branch_read_retries where repo = lower($1)`, repo); err != nil {
		return fmt.Errorf("end the wait of %s: %w", repo, err)
	}
	return nil
}

func delayRepositoryRead(ctx context.Context, pool *store.Pool, repo string, retry repositoryRetry) error {
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchDelayLimit)
	defer cancel()
	if _, err := duty.ExecFenced(ctx, pool, `
		insert into repository_default_branch_read_retries (repo, retry_at, write_failed) values (lower($1), $2, $3)
		on conflict (repo) do update set retry_at = excluded.retry_at, write_failed = excluded.write_failed`,
		repo, retry.at, retry.writeFailed); err != nil {
		return fmt.Errorf("delay the next default branch read of %s: %w", repo, err)
	}
	return nil
}

func (in *Intake) oweDefaultBranchRead(ctx context.Context, payload string) error {
	var run struct {
		Repo       string `json:"repo"`
		HeadBranch string `json:"head_branch"`
	}
	if err := json.Unmarshal([]byte(payload), &run); err != nil {
		return fmt.Errorf("%w: %w", errMalformedPayload, err)
	}
	if run.Repo == "" || run.HeadBranch == "" {
		return nil
	}
	return oweRepositoryRead(ctx, in.pool, run.Repo, run.HeadBranch, in.readTime())
}

func oweRepositoryRead(ctx context.Context, pool *store.Pool, repo, branch string, at time.Time) error {
	if _, err := duty.ExecFenced(ctx, pool, `
		update repository_default_branches set read_owed_at = $3
		where repo = lower($1) and default_branch <> $2 and (read_owed_at is null or read_owed_at < $3)`,
		repo, branch, at); err != nil {
		return fmt.Errorf("owe %s a read of its default branch: %w", repo, err)
	}
	return nil
}

const mergeTime = `coalesce(h.merged_at, h.closed_at, h.event_at)`

const oweMergedReadQuery = `
	update repository_default_branches owing set read_owed_at = merged.read_after
	from (
		select b.repo, greatest(b.read_at, r.read_at) as read_at, ` + mergeTime + ` - $3::interval as read_after
		from pull_request_heads h ` + store.PullRequestDefaultBranchJoins + `
		where h.repo = $1 and h.number = $2 and h.state = 'merged' and h.merge_commit_sha <> ''
			and h.base_ref = ` + store.RepositoryDefaultBranch + `
	) merged
	where owing.repo = merged.repo and merged.read_at < merged.read_after
		and (owing.read_owed_at is null or owing.read_owed_at < merged.read_after)`

func oweMergedRead(ctx context.Context, tx pgx.Tx, repo string, number int) error {
	if _, err := tx.Exec(ctx, oweMergedReadQuery, repo, number, repositoryBranchOwedAfter); err != nil {
		return fmt.Errorf("owe %s a read of its default branch for the merge of #%d: %w", repo, number, err)
	}
	return nil
}

// MergesAwaitingBranchRead names, as repository#number, each of the given pull requests merged into
// its repository's recorded default branch more than an hour after the branch's last read, by its
// own merge or that of the pull request it merged through. Such a merge was judged against a branch
// that may have changed since; the read that the merge owes the repository (oweMergedRead) settles it.
func MergesAwaitingBranchRead(ctx context.Context, q store.Queryer, repos []string, numbers []int) ([]string, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select n.repo || '#' || n.number
		from unnest($1::text[], $2::int[]) n(repo, number)
		join pull_request_heads h on h.number = n.number and lower(h.repo) = lower(n.repo)
		`+store.PullRequestDefaultBranchJoins+`
		`+store.PullRequestMergeTargetJoin+`
		where b.repo is not null and h.base_ref = `+store.RepositoryDefaultBranch+`
			and greatest(b.read_at, r.read_at) < greatest(`+mergeTime+`, j.merged_at) - $3::interval
		order by h.repo collate "C", h.number`, repos, numbers, repositoryBranchOwedAfter)
	if err != nil {
		return nil, fmt.Errorf("read the merges whose default branch Dispatch has not read since: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// recordProjectRepositoryIDs records GitHub's id of repo, from its repository read, for each project
// that names repo as its default repository or as an issue's own. A recorded id never changes, so
// a rename keeps it and a repository that later reuses the name is not the project's.
func recordProjectRepositoryIDs(ctx context.Context, pool *store.Pool, repo string, id int64) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin recording the GitHub id of %s: %w", repo, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	_, err = tx.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project)
		on conflict (project, repo) do update set repository_id = excluded.repository_id, recorded_at = excluded.recorded_at
		where project_repository_ids.repository_id is null and excluded.repository_id is not null`, repo, id)
	if err != nil {
		return fmt.Errorf("record the GitHub id of %s for the projects that name it: %w", repo, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the GitHub id of %s for the projects that name it: %w", repo, err)
	}
	return nil
}

// RecordProjectRepository reads repo from GitHub as the branch pass does, when a project's write
// names it as the default repository: it records the repository's default branch and, for each
// project that names repo, GitHub's id of it, so a project's id is recorded at its setup. Where it
// fails, it stores no wait, so the next branch pass tries the repository again.
func RecordProjectRepository(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) error {
	_, err := recordRepositoryFromGitHub(githubrate.WithCaller(ctx, "repository_branches"), pool, broker, client, repo)
	return err
}

// LockRepositoryHeadWrites takes, in tx, the lock of each of repositories that a write of a pull
// request's head shares and the write of the repository's default branch holds alone, to tx's end.
// The default branch's write then takes owner locks, so a transaction that takes this lock and owner
// locks takes this lock first, and before LockPullRequestHead's.
func LockRepositoryHeadWrites(ctx context.Context, tx pgx.Tx, repositories []string) error {
	_, err := advisorystore.LockRepositoryHeadWrites(repositories).Exec(ctx, tx)
	return err
}

const recordRepositoryBranchQuery = `
	with prior as (
		select b.repo is null as first_answer, ` + store.RepositoryDefaultBranch + ` as effective
		from (values (lower($1))) h(repo) ` + store.PullRequestDefaultBranchJoins + `
	), written as (
		insert into repository_default_branches (repo, default_branch, read_at)
		values (lower($1), $2, $3)
		on conflict (repo) do update set default_branch = excluded.default_branch, read_at = excluded.read_at,
			read_owed_at = case when repository_default_branches.read_owed_at >= excluded.read_at then repository_default_branches.read_owed_at end
		where repository_default_branches.read_at < excluded.read_at
		returning repo, default_branch, read_at
	), ended_wait as (
		update repository_default_branch_read_retries set retry_at = least(retry_at, statement_timestamp())
		where repo = lower($1) and not write_failed and exists (select from written)
	)
	select coalesce((
		select prior.first_answer or prior.effective is distinct from ` + store.RepositoryDefaultBranch + `
		from prior cross join written b left join merge_window_repositories r using (repo)
	), false)`

func recordRepositoryBranch(ctx context.Context, pool *store.Pool, broker *events.Broker, repo, branch string, readAt time.Time) error {
	if branch == "" {
		return nil
	}
	if err := writeRepositoryBranch(ctx, pool, broker, repo, branch, readAt, nil); err != nil {
		return fmt.Errorf("record the default branch of %s: %w", repo, err)
	}
	return nil
}

func writeRepositoryBranch(ctx context.Context, pool *store.Pool, broker *events.Broker, repo, branch string, readAt time.Time,
	writeWindow func(context.Context, pgx.Tx) (bool, error),
) error {
	// The branch decides which merges deliver, for issues that a request which learns it does not see, too.
	ctx, cancel := context.WithTimeout(store.WithSystemWork(ctx), repositoryBranchWriteLimit)
	defer cancel()
	return inRepositoryBranchWrite(ctx, pool, broker, repo, func(tx pgx.Tx) ([]model.Event, error) {
		var changed, windowChanged bool
		if err := tx.QueryRow(ctx, recordRepositoryBranchQuery, repo, branch, readAt).Scan(&changed); err != nil {
			return nil, err
		}
		if writeWindow != nil {
			var err error
			if windowChanged, err = writeWindow(ctx, tx); err != nil {
				return nil, err
			}
		}
		if broker == nil || !changed && !windowChanged {
			return nil, nil
		}
		if _, err := tx.Exec(ctx, `update repository_default_branches set corrections_after = 0 where repo = lower($1)`, repo); err != nil {
			return nil, err
		}
		corrected, _, err := correctFinalizedBatch(ctx, tx, broker, repo)
		return corrected, err
	})
}

func inRepositoryBranchWrite(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string, write func(pgx.Tx) ([]model.Event, error)) error {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := advisorystore.LockRepositoryDefaultBranch(repo).Exec(ctx, tx); err != nil {
		return err
	}
	written, err := write(tx)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range written {
		broker.Publish(event)
	}
	return nil
}

func correctFinalizedPullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string) error {
	if broker == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchWriteLimit)
	defer cancel()
	var owed bool
	if err := pool.QueryRow(ctx, `select exists (select from repository_default_branches
		where repo = lower($1) and corrections_after is not null)`, repo).Scan(&owed); err != nil {
		return fmt.Errorf("read whether %s owes corrections: %w", repo, err)
	}
	for batches := 0; owed; batches++ {
		if err := inRepositoryBranchWrite(ctx, pool, broker, repo, func(tx pgx.Tx) (corrected []model.Event, err error) {
			corrected, owed, err = correctFinalizedBatch(ctx, tx, broker, repo)
			return corrected, err
		}); err != nil {
			if batches > 0 && ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("correct the finished pull requests of %s: %w", repo, err)
		}
	}
	return nil
}

const nextCorrections = `
	with batch as (
		select b.corrections_after as after, h.number
		from repository_default_branches b
		left join lateral (
			select h.number from pull_request_heads h
			where lower(h.repo) = b.repo and h.number > b.corrections_after
				and ` + creditedFinishedPullRequest + `
			order by h.number limit $2
		) h on true
		where b.repo = lower($1) and b.corrections_after is not null
	), place as (
		select min(after) as after, max(number) as until, count(number) = $2 as more from batch having count(*) > 0
	), stored as (
		update repository_default_branches set corrections_after = case when place.more then place.until end
		from place where repo = lower($1)
	)
	select after, coalesce(until, after), more from place`

func correctFinalizedBatch(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string) (corrected []model.Event, more bool, err error) {
	var after, until int
	err = tx.QueryRow(ctx, nextCorrections, repo, repositoryBranchCorrectionBatch).Scan(&after, &until, &more)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("take the next finished pull requests that a default branch corrects: %w", err)
	}
	corrected, err = appendFinalizedEvents(ctx, tx, broker, finalizedCorrections, repo, after, until)
	return corrected, more, err
}
