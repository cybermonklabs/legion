package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	repositoryBranchStaleAfter       = 24 * time.Hour
	repositoryBranchOwedAfter        = time.Hour
	repositoryBranchHiddenRetryAfter = time.Hour
	repositoryBranchRetryAfter       = 2 * WindowReconcileInterval
	repositoryBranchReadsLimit       = 45 * time.Second
	repositoryBranchReadLimit        = 25 * time.Second
	repositoryBranchWriteLimit       = 15 * time.Second
	repositoryBranchDelayLimit       = 5 * time.Second
	repositoryCorrectionsLimit       = 30 * time.Second
	repositoryBranchCloseWait        = 2 * repositoryBranchOwedAfter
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
	)
	select repositories.repo from repositories
	cross join lateral (
		select exists (
			select from (select key, default_repo from projects union select project_key, repo from issues) n(project, repo)
			where lower(n.repo) = repositories.repo and not exists (select from project_repository_ids r
				where r.project = n.project and r.repo = repositories.repo)) as missing
	) id
	left join repository_default_branches b using (repo)
	left join repository_default_branch_read_retries retry using (repo)
	where (b.read_at is null or b.read_at <= statement_timestamp() - $1::interval or id.missing
			or b.read_owed_at is not null and greatest(b.read_at, retry.retry_at) <= statement_timestamp() - $3::interval)
		and (retry.retry_at is null or retry.retry_at <= statement_timestamp())
		and ($2::text = '' or repositories.repo = $2)
	order by coalesce(retry.retry_at, case when not id.missing then b.read_at end) nulls first, repositories.repo`

func refreshRepositoryBranches(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string) error {
	return refreshRepositoryBranchesOn(ctx, pool, broker, client, repository, repositoryBranchReads)
}

func refreshRepositoryBranchesOn(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string,
	schedule repositoryBranchSchedule,
) error {
	ctx = store.WithBackgroundPass(ctx)
	reads, cancel := context.WithTimeout(ctx, repositoryBranchReadsLimit)
	defer cancel()
	return refreshRepositoryBranchesIn(ctx, reads, pool, broker, client, repository, schedule)
}

func refreshRepositoryBranchesIn(ctx, reads context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string,
	schedule repositoryBranchSchedule,
) error {
	failed := readRepositoryBranches(ctx, githubrate.WithCaller(reads, "repository_branches"), pool, broker, client, repository, schedule)
	corrections, cancel := context.WithTimeout(ctx, repositoryCorrectionsLimit)
	defer cancel()
	return errors.Join(failed, correctOwedRepositories(corrections, pool, broker, repository))
}

func readRepositoryBranches(ctx, reads context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repository string,
	schedule repositoryBranchSchedule,
) error {
	listedAt := time.Now()
	due, err := queryRepositories(reads, pool, repositoryBranchesQuery, schedule.staleAfter, repository, schedule.owedAfter)
	if err != nil {
		return fmt.Errorf("list the repositories whose default branch is due a read: %w", err)
	}
	var failures []error
	for i, repo := range due {
		if err := reads.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		claim, claimed, err := claimRepositoryRead(reads, pool, repo, listedAt, time.Now())
		if err != nil {
			failures = append(failures, err)
		}
		if !claimed {
			continue
		}
		retry, err := recordRepositoryFromGitHub(reads, pool, broker, client, repo)
		if err != nil && !cannotSeeRepository(err) {
			failures = append(failures, err)
		}
		switch {
		case err != nil && ctx.Err() == nil && (i == 0 || reads.Err() == nil):
			err = delayRepositoryRead(ctx, pool, repo, retry)
		case err != nil:
			err = releaseRepositoryRead(ctx, pool, repo, claim)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func correctOwedRepositories(ctx context.Context, pool *store.Pool, broker *events.Broker, repository string) error {
	if broker == nil {
		return nil
	}
	owed, err := queryRepositories(ctx, pool, `select repo from repository_default_branches
		where corrections_after is not null and ($1::text = '' or repo = $1) order by random()`, repository)
	if err != nil {
		return fmt.Errorf("list the repositories that owe corrections: %w", err)
	}
	var failures []error
	for _, repo := range owed {
		if ctx.Err() != nil {
			break
		}
		failures = append(failures, correctFinalizedPullRequests(ctx, pool, broker, repo))
	}
	return errors.Join(failures...)
}

func queryRepositories(ctx context.Context, pool *store.Pool, query string, args ...any) ([]string, error) {
	rows, err := pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

type repositoryRetry struct {
	at                   time.Time
	writeFailed, refused bool
	answer               githubapp.RepositoryAnswer
}

func recordRepositoryFromGitHub(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) (repositoryRetry, error) {
	readAt := time.Now()
	retry := repositoryRetry{at: readAt.Add(repositoryBranchRetryAfter)}
	readCtx, cancelRead := context.WithTimeout(ctx, repositoryBranchReadLimit)
	answer, err := readRepository(readCtx, client, repo)
	cancelRead()
	if err != nil {
		if cannotSeeRepository(err) {
			retry.at, retry.refused = readAt.Add(repositoryBranchHiddenRetryAfter), true
		}
		return retry, fmt.Errorf("read the default branch of %s: %w", repo, err)
	}
	if answer.DefaultBranch == "" {
		return retry, fmt.Errorf("read the default branch of %s: GitHub returned none", repo)
	}
	retry.writeFailed, retry.answer = true, answer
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
		insert into repository_default_branch_read_retries (repo, retry_at, write_failed, github_refused) values (lower($1), $2, $3, $4)
		on conflict (repo) do update set retry_at = excluded.retry_at, write_failed = excluded.write_failed,
			github_refused = excluded.github_refused`,
		repo, retry.at, retry.writeFailed, retry.refused); err != nil {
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
		select b.repo, ` + store.RepositoryDefaultBranchReadAt + ` as read_at, ` + mergeTime + ` - $3::interval as read_after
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

// A BranchWait is a merge into its repository's recorded default branch that came more than an hour
// after the branch's last read: the merge of Pull, or of the pull request it merged through.
// EndsAt is when a close stops waiting for the read and counts the merge on the stored record.
type BranchWait struct {
	Pull             PullRequestKey
	MergedAt, EndsAt time.Time
	Ended            bool
}

const joinedMergeTime = `coalesce(jh.merged_at, jh.closed_at, jh.event_at)`

// MergesAwaitingBranchRead answers, of pulls, each one merged into its repository's recorded default
// branch more than an hour after the branch's last read, by its own merge or that of the pull request
// it merged through. Such a merge was judged against a branch that may have changed since; a read
// that begins after an hour before the merge settles it (oweMergedRead, ReadBranchForClose).
func MergesAwaitingBranchRead(ctx context.Context, q store.Queryer, pulls []PullRequestKey) ([]BranchWait, error) {
	if len(pulls) == 0 {
		return nil, nil
	}
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	for i, pull := range pulls {
		repos[i], numbers[i] = pull.Repo, pull.Number
	}
	rows, err := q.Query(ctx, `
		select n.repo, n.number, merged.merged_at, merged.merged_at + $4::interval, merged.merged_at + $4::interval <= statement_timestamp()
		from unnest($1::text[], $2::int[]) n(repo, number)
		join pull_request_heads h on h.number = n.number and lower(h.repo) = lower(n.repo)
		`+store.PullRequestDefaultBranchJoins+`
		`+store.PullRequestMergeTargetJoin+`
		left join pull_request_heads jh on jh.repo = j.repo and jh.number = j.number
		cross join lateral (select greatest(`+mergeTime+`, `+joinedMergeTime+`)) merged(merged_at)
		where b.repo is not null and h.base_ref = `+store.RepositoryDefaultBranch+`
			and `+store.RepositoryDefaultBranchReadAt+` < merged.merged_at - $3::interval
		order by n.repo collate "C", n.number`, repos, numbers, repositoryBranchOwedAfter, repositoryBranchCloseWait)
	if err != nil {
		return nil, fmt.Errorf("read the merges whose default branch Dispatch has not read since: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BranchWait, error) {
		var wait BranchWait
		err := row.Scan(&wait.Pull.Repo, &wait.Pull.Number, &wait.MergedAt, &wait.EndsAt, &wait.Ended)
		return wait, err
	})
}

// DefaultBranches answers the recorded default branch of each of repos, by its lower-case name, ""
// where none is recorded: the branch that store.RepositoryDefaultBranch names.
func DefaultBranches(ctx context.Context, q store.Queryer, repos []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		select h.repo, coalesce(`+store.RepositoryDefaultBranch+`, '')
		from (select distinct lower(name) from unnest($1::text[]) name) h(repo)
		`+store.PullRequestDefaultBranchJoins, repos)
	if err != nil {
		return nil, fmt.Errorf("read the default branches of %v: %w", repos, err)
	}
	branches := map[string]string{}
	var repo, branch string
	if _, err := pgx.ForEachRow(rows, []any{&repo, &branch}, func() error {
		branches[repo] = branch
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the default branches of %v: %w", repos, err)
	}
	return branches, nil
}

type repositoryClaim struct {
	at    time.Time
	prior *time.Time
}

func claimRepositoryRead(ctx context.Context, pool *store.Pool, repo string, readBefore, retryBefore time.Time,
) (claim repositoryClaim, claimed bool, err error) {
	claim.at = time.Now().Add(repositoryBranchRetryAfter)
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err == nil {
		defer rollbackOnItsOwnContext(ctx, tx)
		err = tx.QueryRow(ctx, `
			with prior as (select retry_at from repository_default_branch_read_retries where repo = lower($1))
			insert into repository_default_branch_read_retries (repo, retry_at)
			select lower($1), $2::timestamptz
			where not exists (select from repository_default_branches where repo = lower($1) and read_at > $3)
			on conflict (repo) do update set retry_at = excluded.retry_at
				where repository_default_branch_read_retries.retry_at <= $4
			returning (select retry_at from prior)`, repo, claim.at, readBefore, retryBefore).Scan(&claim.prior)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return claim, false, nil
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return claim, false, fmt.Errorf("claim the read of the default branch of %s: %w", repo, err)
	}
	return claim, true, nil
}

func releaseRepositoryRead(ctx context.Context, pool *store.Pool, repo string, claim repositoryClaim) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), repositoryBranchDelayLimit)
	defer cancel()
	if _, err := duty.ExecFenced(ctx, pool, `
		with released as (
			delete from repository_default_branch_read_retries where repo = lower($1) and retry_at = $2 and $3::timestamptz is null
		)
		update repository_default_branch_read_retries set retry_at = $3
		where repo = lower($1) and retry_at = $2 and $3::timestamptz is not null`, repo, claim.at, claim.prior); err != nil {
		return fmt.Errorf("release the read of the default branch of %s: %w", repo, err)
	}
	return nil
}

// ReadBranchForClose reads repo's default branch from GitHub for a verified close that counts a merge
// into it, made at mergedAt, that waits for a read (MergesAwaitingBranchRead). It owes the repository
// that read, as the merge's head write does, and makes it only where the branch pass's owed read is
// due: once the repository's last read is an hour old and an hour has passed since the retry time of
// its last failed read, which is about 70 minutes after a failed read and 2 hours after one that
// GitHub refused. It claims the read first (claimRepositoryRead), so a pass or another close that
// runs meanwhile does not read too. A caller that has already ended reads nothing. Once it begins,
// the read runs to its own end, bounded as the pass's reads are, whether or not the caller stays, and
// a failed read delays the next one as the pass's does: a caller that gives up during a slow answer
// and asks again gets no second read within the hour. After a good read it makes the corrections that
// the repository owes (correctOwedRepositories) within the time that the pass gives them. Its writes
// are made aside from the caller's request (store.AsideFromRequest), so they take none of the
// request's steps and mark none of its writes stored. now is GitHub's answer where it read GitHub and
// nil where it did not, and err is the failure of that read or of its writes.
func ReadBranchForClose(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string,
	mergedAt time.Time,
) (now *RepositoryNow, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	detached := context.WithoutCancel(store.AsideFromRequest(ctx))
	pass, cancel := context.WithTimeout(store.WithBackgroundPass(githubrate.WithCaller(detached, "repository_branches")), repositoryBranchReadsLimit)
	defer cancel()
	if _, err := duty.ExecFenced(pass, pool, `
		update repository_default_branches set read_owed_at = $2
		where repo = lower($1) and (read_owed_at is null or read_owed_at < $2)`,
		repo, mergedAt.Add(-repositoryBranchOwedAfter)); err != nil {
		return nil, fmt.Errorf("owe %s a read of its default branch: %w", repo, err)
	}
	due := time.Now().Add(-repositoryBranchOwedAfter)
	_, claimed, err := claimRepositoryRead(pass, pool, repo, due, due)
	if err != nil || !claimed {
		return nil, err
	}
	retry, err := recordRepositoryFromGitHub(pass, pool, broker, client, repo)
	now = &RepositoryNow{Answer: retry.answer, Read: repositoryReadOf(retry.answer, err)}
	if err != nil {
		return now, errors.Join(err, delayRepositoryRead(detached, pool, repo, retry))
	}
	corrections, cancelCorrections := context.WithTimeout(store.WithBackgroundPass(detached), repositoryCorrectionsLimit)
	defer cancelCorrections()
	return now, correctOwedRepositories(corrections, pool, broker, strings.ToLower(repo))
}

// A RepositoryNow is GitHub's answer to one read of a repository: the answer, where Read is
// RepositoryReadable, and how the read went, as readBranch classes it.
type RepositoryNow struct {
	Answer githubapp.RepositoryAnswer
	Read   RepositoryRead
}

func repositoryReadOf(answer githubapp.RepositoryAnswer, err error) RepositoryRead {
	switch {
	case answer.DefaultBranch != "":
		return RepositoryReadable
	case errors.Is(err, githubapp.ErrNoAppKey):
		return RepositoryNoReader
	case RepositoryUnreadable(err):
		return RepositoryUnseen
	}
	return RepositoryReadFailed
}

// A BranchReadState is what Dispatch keeps of a repository's last read of its default branch:
// whether GitHub refused the repository (404 or 403) at the last failed read, and when the next
// owed read may begin.
type BranchReadState struct {
	Refused    bool
	NextReadAt time.Time
}

// BranchReadStates answers the BranchReadState of each of repos that has a recorded default branch,
// by its lower-case name.
func BranchReadStates(ctx context.Context, q store.Queryer, repos []string) (map[string]BranchReadState, error) {
	rows, err := q.Query(ctx, `
		select b.repo, coalesce(retry.github_refused, false), greatest(b.read_at, retry.retry_at) + $2::interval
		from repository_default_branches b left join repository_default_branch_read_retries retry using (repo)
		where b.repo = any(array(select lower(name) from unnest($1::text[]) name))`, repos, repositoryBranchOwedAfter)
	if err != nil {
		return nil, fmt.Errorf("read the last default branch reads of %v: %w", repos, err)
	}
	states := map[string]BranchReadState{}
	var repo string
	var state BranchReadState
	if _, err := pgx.ForEachRow(rows, []any{&repo, &state.Refused, &state.NextReadAt}, func() error {
		states[repo] = state
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the last default branch reads of %v: %w", repos, err)
	}
	return states, nil
}

// recordProjectRepositoryIDs records GitHub's id of repo, from a GitHub answer that names repo, for each project
// that names repo as its default repository or as an issue's own. A recorded id never changes, so
// a rename keeps it and a repository that later reuses the name is not the project's.
func recordProjectRepositoryIDs(ctx context.Context, pool *store.Pool, repo string, id int64) error {
	ctx, cancel := context.WithTimeout(store.WithSystemWork(ctx), repositoryBranchWriteLimit)
	defer cancel()
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin recording the GitHub id of %s: %w", repo, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	_, err = tx.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project) order by n.project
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
// fails, it stores no wait and leaves the one of an earlier pass, so the next branch pass tries the
// repository again unless that wait still runs.
func RecordProjectRepository(ctx context.Context, pool *store.Pool, broker *events.Broker, client *githubapp.Client, repo string) error {
	_, err := recordRepositoryFromGitHub(githubrate.WithCaller(ctx, "repository_branches"), pool, broker, client, repo)
	return err
}

const repositoryBranchLockKey = `hashtextextended('dispatch.repository-default-branch:' || lower($1), 0)`

// LockRepositoryHeadWrites takes, in tx, the lock of each of repositories that a write of a pull
// request's head shares and the write of the repository's default branch holds alone, to tx's end.
// The default branch's write then takes owner locks, so a transaction that takes this lock and owner
// locks takes this lock first, and before LockPullRequestHead's.
func LockRepositoryHeadWrites(ctx context.Context, tx pgx.Tx, repositories []string) error {
	names := make([]string, len(repositories))
	for index, repository := range repositories {
		names[index] = strings.ToLower(repository)
	}
	return store.LockAdvisoriesShared(ctx, tx, repositoryBranchLockKey, names)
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
		update repository_default_branch_read_retries
		set retry_at = case when write_failed then retry_at else least(retry_at, statement_timestamp()) end, github_refused = false
		where repo = lower($1) and exists (select from written)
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
	return inRepositoryBranchWrite(ctx, pool, broker, repo, func(ctx context.Context, tx pgx.Tx, most int) ([]model.Event, error) {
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
		if changed {
			if err := OweOpenTaskPullIssues(ctx, tx, repo, branch, ""); err != nil {
				return nil, err
			}
		}
		if broker == nil || !changed && !windowChanged {
			return nil, nil
		}
		if _, err := tx.Exec(ctx, `update repository_default_branches set corrections_after = 0 where repo = lower($1)`, repo); err != nil {
			return nil, err
		}
		corrected, _, err := correctFinalizedBatch(ctx, tx, broker, repo, most)
		return corrected, err
	})
}

func inRepositoryBranchWrite(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string,
	write func(ctx context.Context, tx pgx.Tx, most int) ([]model.Event, error),
) error {
	lock := store.AdvisoryLock{Key: repositoryBranchLockKey, Arg: strings.ToLower(repo)}
	var written []model.Event
	if err := pool.InBackground(ctx, store.BackgroundStep{
		Name: "repository-branch", Subject: lock.Arg, Hold: repositoryBranchWriteLimit,
		Options: pgx.TxOptions{IsoLevel: pgx.ReadCommitted},
		Opening: func(ctx context.Context, tx pgx.Tx, most int) (err error) {
			if err := duty.CheckFence(ctx, tx); err != nil {
				return err
			}
			if err := store.LockAdvisory(ctx, tx, lock); err != nil {
				return err
			}
			written, err = write(ctx, tx, most)
			return err
		},
		Work: func(context.Context, pgx.Tx) error { return nil },
	}); err != nil {
		return err
	}
	broker.Publish(written...)
	return nil
}

func correctFinalizedPullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, repo string) error {
	ctx, cancel := context.WithTimeout(ctx, repositoryBranchWriteLimit)
	defer cancel()
	for batches, owed := 0, true; owed; batches++ {
		if err := inRepositoryBranchWrite(ctx, pool, broker, repo, func(ctx context.Context, tx pgx.Tx, most int) (corrected []model.Event, err error) {
			corrected, owed, err = correctFinalizedBatch(ctx, tx, broker, repo, most)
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

func correctFinalizedBatch(ctx context.Context, tx pgx.Tx, broker *events.Broker, repo string, most int) (corrected []model.Event, more bool, err error) {
	limit := repositoryBranchCorrectionBatch
	if most > 0 {
		limit = min(limit, most)
	}
	var after, until int
	err = tx.QueryRow(ctx, nextCorrections, repo, limit).Scan(&after, &until, &more)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("take the next finished pull requests that a default branch corrects: %w", err)
	}
	corrected, err = appendFinalizedEvents(ctx, tx, broker, finalizedCorrections, repo, after, until)
	return corrected, more, err
}
