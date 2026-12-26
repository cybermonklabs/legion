package deliverystore

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var lockMergedHeadCI = store.NewStatement("delivery.lockMergedHeadCI", `select pg_advisory_xact_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`, store.Lock)
var mergedHeadHeld = store.NewStatement("delivery.mergedHeadHeld", `
	select exists (
	  select 1 from pull_request_heads
	  where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'merged'
	)`, store.Read)
var mergedHeadRuns = store.NewStatement("delivery.mergedHeadRuns", `
	select check_key, name, check_run_id, status, conclusion, url, app_id, observed_at
	from ci_merged_head_runs where lower(repo) = lower($1) and head_sha = $2`, store.Read)
var recordMergedHeadRuns = store.NewStatement("delivery.recordMergedHeadRuns", `
	insert into ci_merged_head_runs
	  (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source)
	select $1, $2, r.check_key, r.name, r.check_run_id, r.status, r.conclusion, r.url, r.app_id, r.observed_at, $3, $4
	from unnest($5::text[], $6::text[], $7::bigint[], $8::text[], $9::text[], $10::text[], $11::text[], $12::text[])
	  as r(check_key, name, check_run_id, status, conclusion, url, app_id, observed_at)
	on conflict (lower(repo), head_sha, check_key) do update set
	  name = excluded.name, check_run_id = excluded.check_run_id, status = excluded.status,
	  conclusion = excluded.conclusion, url = excluded.url, app_id = excluded.app_id,
	  observed_at = excluded.observed_at, pull_request = excluded.pull_request, source = excluded.source,
	  written_at = excluded.written_at`, store.Write)

// LockMergedHeadCI serializes writes of the retained runs of a merged head.
func LockMergedHeadCI(ctx context.Context, tx pgx.Tx, repo, sha string) error {
	return lockMergedHeadCI.ExecLockWait(ctx, tx, repo, sha)
}

// MergedHeadHeld reports whether a pull request is merged at the requested final head.
func MergedHeadHeld(ctx context.Context, db any, repo string, number int, sha string) (bool, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) (bool, error) {
		var merged bool
		err := mergedHeadHeld.QueryRow(ctx, tx, repo, number, sha).Scan(&merged)
		return merged, err
	})
}

// MergedHeadRuns reads all retained checks for a repository and final head.
func MergedHeadRuns(ctx context.Context, db any, repo, sha string) ([]deliverydata.MergedHeadRun, error) {
	return WithTx(ctx, db, func(tx pgx.Tx) ([]deliverydata.MergedHeadRun, error) {
		rows, err := mergedHeadRuns.Query(ctx, tx, repo, sha)
		if err != nil {
			return nil, fmt.Errorf("read the kept CI runs of %s at %s: %w", repo, sha, err)
		}
		var scanErr error
		runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (deliverydata.MergedHeadRun, error) {
			var run deliverydata.MergedHeadRun
			err := row.Scan(&run.Key, &run.Name, &run.CheckRunID, &run.Status, &run.Conclusion, &run.URL, &run.AppID, &run.ObservedAt)
			if err != nil {
				scanErr = fmt.Errorf("read a kept CI run of %s at %s: %w", repo, sha, err)
				return deliverydata.MergedHeadRun{}, scanErr
			}
			return run, nil
		})
		if scanErr != nil {
			return nil, scanErr
		}
		if err != nil {
			return nil, fmt.Errorf("read the kept CI runs of %s at %s: %w", repo, sha, err)
		}
		return runs, nil
	})
}

// RecordMergedHeadRuns upserts the changed checks in the caller's merged-head transaction.
func RecordMergedHeadRuns(ctx context.Context, tx pgx.Tx, repo string, number int, sha, source string, runs deliverydata.MergedHeadRunsWrite) error {
	_, err := recordMergedHeadRuns.Exec(ctx, tx, repo, sha, number, source,
		runs.Keys, runs.Names, runs.IDs, runs.Statuses, runs.Conclusions, runs.URLs, runs.AppIDs, runs.Observed)
	return err
}
