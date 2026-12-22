package delivery

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	fillActivePulls = iota
	fillActiveCommits
	fillRecentMerges
	fillComplete
)

// Leave room above the guard's 17 discovery sends without exceeding its
// 32-call ceiling. Every send still takes the shared gateway's allowance.
const resultsHistoryCohort = 24

const resultsHistoryFillLock = "dispatch:results-history-fill"

// ResultsHistoryProgress reports this run's completed keys and its durable position.
// Commit is the cursor only during the distinct-result-commit pass.
type ResultsHistoryProgress struct {
	Phase     string
	Repo      string
	Number    int
	Commit    string
	Since     time.Time
	Completed int
	Exhausted bool
}

type resultsHistoryCursor struct {
	phase  int
	repo   string
	number int
	commit string
	since  time.Time
}

func (c resultsHistoryCursor) progress(completed int) ResultsHistoryProgress {
	return ResultsHistoryProgress{
		Phase: [...]string{"active-pulls", "active-commits", "recent-merges", "complete"}[c.phase],
		Repo: c.repo, Number: c.number, Commit: c.commit, Since: c.since,
		Completed: completed, Exhausted: c.phase == fillComplete,
	}
}

// FillResultsHistory writes missing non-CI evidence in resumable passes. It never
// waits for another budget window. Since fixes the recent-merge lower bound on
// the first invocation; later invocations use the stored bound.
func FillResultsHistory(ctx context.Context, pool *store.Pool, client *githubapp.Client, broker *events.Broker, attributor *Attributor, since time.Time, limit int, readBound time.Duration) (ResultsHistoryProgress, error) {
	if client == nil || limit <= 0 || since.IsZero() || readBound <= 0 {
		return ResultsHistoryProgress{}, errors.New("results history fill needs a GitHub App, merge lower bound, positive key limit and positive read deadline")
	}
	if attributor == nil {
		attributor = NewAttributor().WithCommitHistories(NewCommitHistories())
	}
	writer := historyEvidenceWriter{pool: pool, client: client, broker: broker, attributor: attributor, readBound: readBound}
	fill := resultsHistoryFill{
		pool: pool, pull: writer.pull, prime: writer.primeDiscovery,
		discover: writer.discover, prepare: writer.prepareCommit,
	}
	return fill.run(poolguard.WithTransactionTracking(ctx), since, limit)
}

type resultsHistoryFill struct {
	pool     *store.Pool
	pull     func(context.Context, string, int) error
	prime    func(context.Context, string) error
	discover func(context.Context, historyCommit) error
	prepare  func(context.Context, historyCommit) error
}

func (f resultsHistoryFill) run(ctx context.Context, since time.Time, limit int) (ResultsHistoryProgress, error) {
	ctx = githubrate.WithResultsRepair(githubrate.WithCaller(ctx, githubrate.ResultsHistoryFillCaller))
	// Hold a session lock, not a transaction or a writer-pool connection, while
	// calling GitHub. A stopped command releases ownership with its connection.
	conn, err := f.pool.Listener(ctx)
	if err != nil {
		return ResultsHistoryProgress{}, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = conn.Close(cleanup)
	}()
	var held bool
	if err := conn.QueryRow(ctx, `select pg_try_advisory_lock(hashtextextended($1, 0))`, resultsHistoryFillLock).Scan(&held); err != nil {
		return ResultsHistoryProgress{}, err
	}
	if !held {
		return ResultsHistoryProgress{}, errors.New("another results history fill is running")
	}
	if _, err := conn.Exec(ctx, `insert into results_history_fill (singleton, since) values (true, $1) on conflict do nothing`, since); err != nil {
		return ResultsHistoryProgress{}, fmt.Errorf("start the history fill: %w", err)
	}
	var cursor resultsHistoryCursor
	if err := conn.QueryRow(ctx, `select phase, repo, number, commit_sha, since from results_history_fill where singleton`).Scan(&cursor.phase, &cursor.repo, &cursor.number, &cursor.commit, &cursor.since); err != nil {
		return ResultsHistoryProgress{}, fmt.Errorf("read history fill cursor: %w", err)
	}
	completed := 0
	save := func(next resultsHistoryCursor) error {
		_, err := conn.Exec(ctx, `update results_history_fill set phase = $1, repo = $2, number = $3, commit_sha = $4 where singleton`, next.phase, next.repo, next.number, next.commit)
		if err != nil {
			return fmt.Errorf("save history fill cursor: %w", err)
		}
		cursor = next
		return nil
	}
	for cursor.phase != fillComplete {
		next := cursor
		page := max(1, min(limit-completed, resultsHistoryCohort))
		if cursor.phase == fillActiveCommits {
			commits, err := f.commits(ctx, cursor, page)
			if err != nil {
				return cursor.progress(completed), err
			}
			if len(commits) > 0 {
				if completed == limit {
					break
				}
				outcomes := f.discoverCohort(ctx, commits)
				for i, commit := range commits {
					err := outcomes[i]
					if err == nil {
						err = f.prepare(ctx, commit)
					}
					if err != nil {
						return cursor.progress(completed), fmt.Errorf("fill %s at %s: %w", commit.repo, commit.sha, err)
					}
					next.repo, next.commit = commit.repo, commit.sha
					if err := save(next); err != nil {
						return cursor.progress(completed), err
					}
					completed++
				}
				continue
			}
		} else {
			var rows pgx.Rows
			var err error
			if cursor.phase == fillRecentMerges {
				rows, err = conn.Query(ctx, historyFillRecentMerges, cursor.repo, cursor.number, cursor.since, page)
			} else {
				rows, err = conn.Query(ctx, historyFillActivePulls, cursor.repo, cursor.number, page)
			}
			if err != nil {
				return cursor.progress(completed), fmt.Errorf("read history fill targets: %w", err)
			}
			pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (historyPull, error) {
				var pull historyPull
				err := row.Scan(&pull.repo, &pull.number)
				return pull, err
			})
			if err != nil {
				return cursor.progress(completed), fmt.Errorf("read history fill targets: %w", err)
			}
			if len(pulls) > 0 {
				if completed == limit {
					break
				}
				for _, pull := range pulls {
					if err := f.pull(ctx, pull.repo, pull.number); err != nil {
						return cursor.progress(completed), fmt.Errorf("fill %s#%d: %w", pull.repo, pull.number, err)
					}
					next.repo, next.number = pull.repo, pull.number
					if err := save(next); err != nil {
						return cursor.progress(completed), err
					}
					completed++
				}
				continue
			}
		}
		if err := save(resultsHistoryCursor{phase: cursor.phase + 1, since: cursor.since}); err != nil {
			return cursor.progress(completed), err
		}
	}
	return cursor.progress(completed), nil
}

func (f resultsHistoryFill) discoverCohort(ctx context.Context, commits []historyCommit) []error {
	outcomes := make([]error, len(commits))
	for start := 0; start < len(commits); {
		end := start + 1
		for end < len(commits) && commits[end].repo == commits[start].repo {
			end++
		}
		var cohort sync.WaitGroup
		primed := false
		for i := start; i < end; i++ {
			commit := commits[i]
			if commit.covered {
				continue
			}
			if !primed {
				// Cold installation token POSTs are serial. Only the distinct
				// commit-to-pulls reads use the cohort's parallelism.
				if err := f.prime(ctx, commit.repo); err != nil {
					outcomes[i] = err
					return outcomes
				}
				primed = true
			}
			cohort.Go(func() {
				read, err := poolguard.ForConcurrentRead(ctx)
				if err == nil {
					err = f.discover(read, commit)
				}
				outcomes[i] = err
			})
		}
		cohort.Wait()
		for _, err := range outcomes[start:end] {
			if err != nil {
				return outcomes
			}
		}
		start = end
	}
	return outcomes
}

// "Open" is a lifecycle category, not a literal issue status. The completed
// status is closed even on old rows without a recorded closed_at timestamp.
const fillActiveIssues = `select key from issues where closed_at is null and status <> 'done'`

const historyFillActiveLinks = `
	select l.issue_key, p.part[3]::int as number, lower(p.part[1] || '/' || p.part[2]) as repo
	from subjects s join issue_external_links l on l.issue_key = s.key
	cross join lateral (select regexp_match(l.url, '` + pullRequestURLPattern + `') as part) p
	where p.part is not null and p.part[2] not in ('.', '..')`

const historyFillActivePulls = `
	with subjects as (` + fillActiveIssues + `), targets as (
		select lower(h.repo) as repo, h.number from subjects s
		join pull_request_heads h on h.issue_key = s.key where h.state <> 'closed'
		union
		select repo, number from (` + historyFillActiveLinks + `) links
	)
	select repo, number from targets
	where (repo, number) > ($1, $2)
	order by repo, number limit $3`

const historyFillRecentMerges = `
	select lower(repo) as repo, number from pull_request_heads
	where state = 'merged' and coalesce(merged_at, event_at, checked_at) >= $3
		and (lower(repo), number) > ($1, $2)
	group by lower(repo), number order by 1, 2 limit $4`

type historyPull struct {
	repo   string
	number int
}

type historyCommit struct {
	repo, sha     string
	covered       bool
	defaultBranch bool
	legacyChecks  []historyCheck
}

const historyFillDurableDiscovery = `d.answered and d.answered_whole_at is not null and d.results_recorded_at is not null`

// Older result rows did not store their comparison phase. The check version
// they proved identifies the stored words; the current check may have changed.
const historyFillLegacyChecks = `jsonb_agg(distinct jsonb_build_object(
	'artifact', r.check_artifact_id::text, 'block', r.check_block_id, 'version', r.check_version
)) filter (where r.comparison_phase is null)`

var historyFillCommitQuery = `
	with recursive subjects as (` + fillActiveIssues + `), ` + refs.IssueRepoTerms + `,
	links as (` + historyFillActiveLinks + `), targets as (
		select lower(coalesce(r.commit_repo, ` + refs.IssueRepoResolved + `)) as repo,
			lower(r.commit_sha) as sha,
			bool_or(r.comparison_phase = 'default_branch') as default_branch,
			` + historyFillLegacyChecks + ` as legacy_checks
		from subjects s join issues i on i.key = s.key
		` + refs.IssueRepoJoin + `
		join check_results r on r.check_issue_key = i.key
		where (r.commit_repo is null or lower(r.commit_repo) = lower(` + refs.IssueRepoResolved + `)
			or exists (select 1 from links l where l.issue_key = i.key and l.repo = lower(r.commit_repo)))
		group by 1, 2
	)
	select t.repo, t.sha, coalesce(t.default_branch, false), t.legacy_checks,
		coalesce(` + historyFillDurableDiscovery + `, false)
	from targets t left join commit_pull_reads d on (d.repo, d.sha) = (t.repo, t.sha)
	where (t.repo, t.sha) > ($1, $2)
	order by t.repo, t.sha limit $3`

func (f resultsHistoryFill) commits(ctx context.Context, cursor resultsHistoryCursor, limit int) ([]historyCommit, error) {
	rows, err := f.pool.Query(ctx, historyFillCommitQuery, cursor.repo, cursor.commit, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (historyCommit, error) {
		var commit historyCommit
		err := row.Scan(&commit.repo, &commit.sha, &commit.defaultBranch, &commit.legacyChecks, &commit.covered)
		return commit, err
	})
}
