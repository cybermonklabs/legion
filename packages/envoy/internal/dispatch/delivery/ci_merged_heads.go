package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The kept CI runs of a merged pull request's final head (ci_merged_head_runs): the listener's CI
// record of a head leaves its bucket 7 days after its last write, so Dispatch keeps the runs it
// held. The intake writes them when the merge arrives (handlePullRequestEnvelope) and folds the
// record in again at each later settlement of the merged head (handleChecksEnvelope), which
// carries a run that ended, or was rerun, after the merge.

const (
	mergedHeadSourceMerge      = "merge"
	mergedHeadSourceSettlement = "settlement"
)

// The intake's lines for a merged head whose runs it could not keep: a hand-back (deliver), and an
// overflowed record (keepMergedHeadCI).
const (
	mergedHeadHandBackLine = "dispatch delivery: the CI runs of a merged pull request's final head were not kept; handing the envelope back"
	mergedHeadOverflowLine = "dispatch delivery: the CI record of a merged pull request's final head overflowed, so Dispatch keeps none of its runs"
)

// errMergedHeadCINotKept marks a merge or a settlement of a merged head whose runs the intake could
// not keep: the read of the record or of the head row failed, or the write did. Nothing else keeps
// them once the record expires, so deliver hands such an envelope back for redelivery rather than
// acknowledge it, as it hands back one whose head row was not stored.
var errMergedHeadCINotKept = errors.New("the CI runs of a merged pull request's final head were not kept")

// mergedHeadQuerier is what a read of a head's kept runs runs on: the pool, or the transaction
// that writes them.
type mergedHeadQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// newMergedHeadRecords is the reader a merged head's runs are kept from, on natsClient, the
// intake's own, and none where there is no client. It reads every key of the head under any case of
// the repository's name, folded (cistore.WithSettlerLookup), as the check states settler does,
// since the listener keys a record by the name as each webhook spells it.
func newMergedHeadRecords(natsClient *bus.Client) CIRecords {
	if natsClient == nil {
		return nil
	}
	return cistore.NewClientReader(natsClient, cistore.WithSettlerLookup())
}

// keepMergedHeadCI keeps the runs the listener's record holds of pull request number of repo at
// sha (RecordMergedHeadCI) where Dispatch holds the pull request merged there, and does nothing
// otherwise: the head row is read first, so a head that is not a merged final head costs no read of
// NATS. An intake with no CI record reader (a process with no NATS), a head with no record and a
// bucket NATS does not hold keep nothing: none is a read a redelivery mends, as only `envoy-infra
// buckets` makes the bucket. An overflowed record keeps nothing either, since it holds no whole run
// list, and is logged at WARN. Any other failure is errMergedHeadCINotKept's.
func (in *Intake) keepMergedHeadCI(ctx context.Context, repo string, number int, sha, source string) error {
	if in.mergedHeadRecords == nil {
		return nil
	}
	merged, err := mergedHeadHeld(ctx, in.pool, repo, number, sha)
	if err != nil {
		return fmt.Errorf("%w: read whether %s#%d merged at %s: %w", errMergedHeadCINotKept, repo, number, sha, err)
	}
	if !merged {
		return nil
	}
	owner, name, err := refs.SplitGitHubRepo(repo)
	if err != nil {
		return err
	}
	record, held, err := in.mergedHeadRecords.Head(ctx, owner, name, strconv.Itoa(number), sha)
	var overflow *cistore.OverflowError
	switch {
	case errors.As(err, &overflow):
		in.tuning.log.Warn(mergedHeadOverflowLine, "repo", repo, "number", number, "sha", sha)
		return nil
	case bus.BucketMissing(err):
		return nil
	case err != nil:
		return fmt.Errorf("%w: read the CI record of %s#%d at %s: %w", errMergedHeadCINotKept, repo, number, sha, err)
	case !held:
		return nil
	}
	if err := RecordMergedHeadCI(ctx, in.pool, repo, number, sha, record, source); err != nil {
		return fmt.Errorf("%w: %w", errMergedHeadCINotKept, err)
	}
	return nil
}

// RecordMergedHeadCI keeps the runs of record, the listener's record of pull request number of repo
// at sha, in ci_merged_head_runs, in one transaction of its own, and keeps nothing unless
// pull_request_heads holds the pull request merged at sha under any spelling of repo. source is the
// writer, which the rows it changes record.
//
// Under an advisory lock of the head it reads the head's kept runs and folds record into them by
// the settler's rule (cistore.MergeStates), and upserts each row the fold changed and deletes none.
// So a run kept moves only to one that ranks higher, a write of what the rows hold already writes
// nothing, and two writers of one head, the merge and a settlement, or either and a backfill, keep
// what either alone would in any order. That fold is the write's idempotency: it takes no claim of
// the delivery (claimEffect), so a delivery seen again folds in the record of its time, and a
// writer with no delivery folds in the same way.
func RecordMergedHeadCI(ctx context.Context, pool *store.Pool, repo string, number int, sha string, record cistore.State, source string) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("open the write of the kept CI runs of %s#%d at %s: %w", repo, number, sha, err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('ci-merged-head:' || lower($1) || ':' || $2))`, repo, sha); err != nil {
		return fmt.Errorf("lock the kept CI runs of %s at %s: %w", repo, sha, err)
	}
	merged, err := mergedHeadHeld(ctx, tx, repo, number, sha)
	if err != nil {
		return fmt.Errorf("read whether %s#%d merged at %s: %w", repo, number, sha, err)
	}
	if !merged {
		return nil
	}
	stored, _, err := MergedHeadCI(ctx, tx, repo, sha)
	if err != nil {
		return err
	}
	incoming := cistore.State{Checks: make(map[string]cistore.Check, len(record.Checks))}
	for key, check := range record.Checks {
		incoming.Checks[key] = keptCheck(check)
	}
	folded := cistore.MergeStates(stored, incoming)
	var keys, names, statuses, conclusions, urls, appIDs, observed []string
	var ids []int64
	for key, check := range folded.Checks {
		if held, ok := stored.Checks[key]; ok && held == check {
			continue
		}
		keys, names, ids = append(keys, key), append(names, check.Name), append(ids, int64(check.CheckRunID))
		statuses, conclusions, urls = append(statuses, check.Status), append(conclusions, check.Conclusion), append(urls, check.URL)
		appIDs, observed = append(appIDs, check.AppID), append(observed, check.ObservedAt)
	}
	if len(keys) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `
		insert into ci_merged_head_runs
		  (repo, head_sha, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source)
		select $1, $2, r.check_key, r.name, r.check_run_id, r.status, r.conclusion, r.url, r.app_id, r.observed_at, $3, $4
		from unnest($5::text[], $6::text[], $7::bigint[], $8::text[], $9::text[], $10::text[], $11::text[], $12::text[])
		  as r(check_key, name, check_run_id, status, conclusion, url, app_id, observed_at)
		on conflict (lower(repo), head_sha, check_key) do update set
		  name = excluded.name, check_run_id = excluded.check_run_id, status = excluded.status,
		  conclusion = excluded.conclusion, url = excluded.url, app_id = excluded.app_id,
		  observed_at = excluded.observed_at, pull_request = excluded.pull_request, source = excluded.source,
		  written_at = excluded.written_at`,
		repo, sha, number, source, keys, names, ids, statuses, conclusions, urls, appIDs, observed); err != nil {
		return fmt.Errorf("write the kept CI runs of %s#%d at %s: %w", repo, number, sha, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the kept CI runs of %s#%d at %s: %w", repo, number, sha, err)
	}
	return nil
}

// MergedHeadCI is the runs ci_merged_head_runs keeps of repo at sha, read under any spelling of
// repo, as one State whose checks are keyed as the record keys them, and false where it keeps none.
// The State names repo, as asked, and sha; no pull request, since the runs of a commit two pull
// requests merged at are kept once.
func MergedHeadCI(ctx context.Context, q mergedHeadQuerier, repo, sha string) (cistore.State, bool, error) {
	rows, err := q.Query(ctx, `
		select check_key, name, check_run_id, status, conclusion, url, app_id, observed_at
		from ci_merged_head_runs where lower(repo) = lower($1) and head_sha = $2`, repo, sha)
	if err != nil {
		return cistore.State{}, false, fmt.Errorf("read the kept CI runs of %s at %s: %w", repo, sha, err)
	}
	defer rows.Close()
	owner, name, _ := strings.Cut(repo, "/")
	kept := cistore.State{Owner: owner, Repo: name, SHA: sha, Checks: map[string]cistore.Check{}}
	for rows.Next() {
		var key string
		var check cistore.Check
		if err := rows.Scan(&key, &check.Name, &check.CheckRunID, &check.Status, &check.Conclusion, &check.URL,
			&check.AppID, &check.ObservedAt); err != nil {
			return cistore.State{}, false, fmt.Errorf("read a kept CI run of %s at %s: %w", repo, sha, err)
		}
		kept.Checks[key] = check
	}
	if err := rows.Err(); err != nil {
		return cistore.State{}, false, fmt.Errorf("read the kept CI runs of %s at %s: %w", repo, sha, err)
	}
	return kept, len(kept.Checks) > 0, nil
}

func mergedHeadHeld(ctx context.Context, q mergedHeadQuerier, repo string, number int, sha string) (bool, error) {
	var merged bool
	err := q.QueryRow(ctx, `
		select exists (
		  select 1 from pull_request_heads
		  where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'merged'
		)`, repo, number, sha).Scan(&merged)
	return merged, err
}

// keptCheck is check as a row of ci_merged_head_runs holds it: the fields of the run, and none of
// the record's bookkeeping beside them (the merge window's mark, the run kept below it), so a check
// compares with a row read back.
func keptCheck(check cistore.Check) cistore.Check {
	return cistore.Check{Name: check.Name, CheckRunID: check.CheckRunID, URL: check.URL, Status: check.Status,
		Conclusion: check.Conclusion, ObservedAt: check.ObservedAt, AppID: check.AppID}
}
