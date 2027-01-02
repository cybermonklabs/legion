package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CIWindow is what the CI intake records the merge window's view of a head by, after each batch
// it commits (RecordHead): the window's repositories (DISPATCH_MERGE_WINDOW_REPOS), each as the
// setting spells it, empty for none; and the verdict App's id (DISPATCH_VERDICT_APP_ID).
// Projections times the check states each batch marks owed, nil for none.
type CIWindow struct {
	Repos        []string
	VerdictAppID string
	Projections  *ProjectionTimer
}

const ciWindowFailed = "dispatch ci intake: the merge window's view of a head was not recorded; the window's reconcile reads it again"

func (c *CIIntake) recordWindow(ctx context.Context, results []cievents.Result) {
	if len(c.window.Repos) == 0 {
		return
	}
	type head struct{ repo, sha string }
	var heads []head
	for _, result := range results {
		for _, applied := range result.Applied {
			repo, window := windowRepoOf(c.window.Repos, applied.Repo)
			if changed := (head{repo, applied.SHA}); applied.EvidenceChanged() && window && applied.SHA != "" && !slices.Contains(heads, changed) {
				heads = append(heads, changed)
			}
		}
	}
	reader := cievents.StoreReader{Queryer: c.pool}
	for _, changed := range heads {
		if err := c.window.RecordHead(ctx, c.pool, reader, changed.repo, changed.sha); err != nil && ctx.Err() == nil {
			c.windowFailures.Inc()
			c.tuning.log.Error(ciWindowFailed, "repo", changed.repo, "sha", changed.sha, "error", err)
		}
	}
}

// The facts of a repository's pull requests are kept after they close, so the lookup starts from the open ones. OFFSET 0 makes the
// planner take each one's facts by their key.
const wakeForTestMergeCommit = `select pg_notify($3, '') where exists (
	select from pull_request_heads h
	cross join lateral (
		select github_readiness from pull_request_window_facts where repo = $1 and number = h.number offset 0) facts
	where lower(h.repo) = lower($1) and h.state = 'open' and facts.github_readiness->>'merge_commit' = $2)`

// RecordHead takes up a change of the CI record at sha, a commit of repo, which is a repository of
// w.Repos as w spells it. For each open pull request whose current head is sha
// (pull_request_heads), it records the window's view of the record that reader holds
// (readWindowView) in a transaction of its own (recordWindowObservation), and journals the head's
// check runs (journalWindowCheckRuns). Where sha is GitHub's test merge commit of an open pull request, it
// only wakes the window, which reads the checks there when it decides.
func (w CIWindow) RecordHead(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha string) error {
	if _, err := pool.Exec(ctx, wakeForTestMergeCommit, repo, sha, mergewindow.MergeWindowChannel); err != nil {
		return fmt.Errorf("wake the window for the test merge commit %s of %s: %w", sha, repo, err)
	}
	rows, err := pool.Query(ctx, `
		select number from pull_request_heads where lower(repo) = lower($1) and head_sha = $2 and state = 'open' order by number`, repo, sha)
	if err != nil {
		return fmt.Errorf("read the open pull requests of %s at %s: %w", repo, sha, err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil || len(numbers) == 0 {
		return err
	}
	record, view, err := readWindowRecord(ctx, pool, reader, repo, sha, w.VerdictAppID)
	if err != nil || !record.Known {
		return err
	}
	ctx = withWindowReadAt(ctx, windowObservedAt(ctx))
	var errs []error
	for _, number := range numbers {
		if _, err := recordWindowObservation(ctx, pool, repo, number, sha, view, func(tx pgx.Tx) error {
			return recordHeadChecks(ctx, tx, repo, number, sha, record)
		}); err != nil {
			errs = append(errs, fmt.Errorf("record the window's view of %s#%d at %s: %w", repo, number, sha, err))
		}
		if err := journalWindowCheckRuns(ctx, pool, repo, number, sha, record); err != nil {
			errs = append(errs, fmt.Errorf("journal the check runs of %s#%d at %s: %w", repo, number, sha, err))
		}
	}
	return errors.Join(errs...)
}
