package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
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

// RecordHead records the window's view of sha, a head of repo, a repository of w.Repos as w spells
// it, for each open pull request whose current head sha is (pull_request_heads): the view of the
// record reader holds of the head (readWindowView's), each in its own transaction from pool
// (recordWindowObservation), and the journal's rows of its check runs (journalWindowCheckRuns).
// The transaction of each view it writes also makes that pull request's readiness read unread
// where the read is behind the view, and wakes the readiness repair (invalidateWindowReadiness),
// as a checks event of the main intake does: a required check that passes at the head is read
// again at once, not at the next readiness sweep.
func (w CIWindow) RecordHead(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha string) error {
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
		checks := windowSource{repo: repo, p: map[string]string{"kind": "checks", "number": strconv.Itoa(number), "sha": sha}}
		if _, err := recordWindowObservation(ctx, pool, repo, number, sha, view, func(tx pgx.Tx) error {
			if err := invalidateWindowReadiness(ctx, tx, checks); err != nil {
				return fmt.Errorf("mark the readiness read of %s#%d at %s unread: %w", repo, number, sha, err)
			}
			return nil
		}); err != nil {
			errs = append(errs, fmt.Errorf("record the window's view of %s#%d at %s: %w", repo, number, sha, err))
		}
		if err := journalWindowCheckRuns(ctx, pool, repo, number, sha, record); err != nil {
			errs = append(errs, fmt.Errorf("journal the check runs of %s#%d at %s: %w", repo, number, sha, err))
		}
	}
	return errors.Join(errs...)
}
