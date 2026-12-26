package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CIWindow is what the CI intake records the merge window's view of a head by, after each batch
// it commits (RecordHead): the window's repositories (DISPATCH_MERGE_WINDOW_REPOS), each as the
// setting spells it, empty for none; the deployment's approval check, Name "" for none; and the
// verdict App's id (DISPATCH_VERDICT_APP_ID).
// Projections shares the delivery intake's timer for writes moved to the CI intake; nil times none.
type CIWindow struct {
	Repos         []string
	ApprovalCheck mergewindow.ApprovalCheck
	VerdictAppID  string
	Projections   *ProjectionTimer
}

const ciWindowFailed = "dispatch ci intake: the merge window's view of a head was not recorded; the window's reconcile reads it again"

type ciProjectionOrigin struct {
	stored time.Time
	kind   string
}

func (origin ciProjectionOrigin) before(other ciProjectionOrigin) bool {
	return !origin.stored.IsZero() && (other.stored.IsZero() || origin.stored.Before(other.stored))
}

func (c *CIIntake) recordWindow(ctx context.Context, results []cievents.Result, origins []ciProjectionOrigin) {
	if len(c.window.Repos) == 0 {
		return
	}
	type head struct {
		repo, sha string
		origin    ciProjectionOrigin
		runs      map[int64]ciProjectionOrigin
	}
	var heads []head
	for i, result := range results {
		var origin ciProjectionOrigin
		if len(origins) > 0 {
			origin = origins[i]
		}
		for _, applied := range result.Applied {
			repo, window := windowRepoOf(c.window.Repos, applied.Repo)
			if !applied.EvidenceChanged() || !window || applied.SHA == "" {
				continue
			}
			at := slices.IndexFunc(heads, func(h head) bool { return h.repo == repo && h.sha == applied.SHA })
			if at < 0 {
				heads = append(heads, head{repo: repo, sha: applied.SHA, origin: origin})
				at = len(heads) - 1
				if len(origins) > 0 {
					heads[at].runs = map[int64]ciProjectionOrigin{}
				}
			} else if origin.before(heads[at].origin) {
				heads[at].origin = origin
			}
			if heads[at].runs != nil && applied.CheckRunID != 0 && applied.Changed {
				heads[at].runs[applied.CheckRunID] = origin
			}
		}
	}
	reader := cievents.StoreReader{Queryer: c.pool}
	for _, changed := range heads {
		if err := c.window.recordHead(ctx, c.pool, reader, changed.repo, changed.sha, &changed.origin, changed.runs); err != nil && ctx.Err() == nil {
			c.windowFailures.Inc()
			c.tuning.log.Error(ciWindowFailed, "repo", changed.repo, "sha", changed.sha, "error", err)
		}
	}
}

// RecordHead records the window's view of sha, a head of repo, a repository of w.Repos as w spells
// it, for each open pull request whose current head sha is (pull_request_heads): the view of the
// record reader holds of the head (readWindowView's), each in its own transaction from pool
// (recordWindowObservation), and the journal's rows of its check runs (journalWindowCheckRuns).
// Where w's approval check is configured and the view's newest run of its name is not the one the
// held view holds, by id, status and conclusion, or the held view holds none, the write also asks
// one direct read of the pull request (askWindowApprovalCheckRead), whose own guards ask at most
// once for each run id. A head the record holds no row of records nothing.
func (w CIWindow) RecordHead(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha string) error {
	return w.recordHead(ctx, pool, reader, repo, sha, nil, nil)
}

func (w CIWindow) recordHead(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha string, origin *ciProjectionOrigin, runs map[int64]ciProjectionOrigin) error {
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
	var errs []error
	observed := ctx
	if origin != nil {
		observed = w.Projections.forMessage(ctx, origin.kind, origin.stored)
	}
	for _, number := range numbers {
		if err := w.recordPull(observed, pool, repo, number, sha, view); err != nil {
			errs = append(errs, fmt.Errorf("record the window's view of %s#%d at %s: %w", repo, number, sha, err))
		}
		if err := journalWindowCheckRuns(ctx, pool, repo, number, sha, record, w.Projections, runs); err != nil {
			errs = append(errs, fmt.Errorf("journal the check runs of %s#%d at %s: %w", repo, number, sha, err))
		}
	}
	return errors.Join(errs...)
}

func (w CIWindow) recordPull(ctx context.Context, pool *store.Pool, repo string, number int, sha string, view cievents.WindowChecks) error {
	var ask func(pgx.Tx) error
	if w.ApprovalCheck.Name != "" {
		i := slices.IndexFunc(view.Runs, func(run cievents.RunRef) bool { return run.Name == w.ApprovalCheck.Name })
		held, found, err := heldWindowRun(ctx, pool, repo, number, sha, w.ApprovalCheck.Name)
		if err != nil {
			return err
		}
		if i >= 0 && (!found || held != view.Runs[i]) {
			run := view.Runs[i]
			ask = func(tx pgx.Tx) error {
				event, err := cievents.Serving(ctx, tx)
				if err != nil || !event {
					return err
				}
				_, err = askWindowApprovalCheckRead(ctx, tx, repo, number, sha, w.ApprovalCheck.Name, run)
				return err
			}
		}
	}
	_, err := recordWindowObservation(ctx, pool, repo, number, sha, view, ask)
	return err
}

func heldWindowRun(ctx context.Context, q store.Queryer, repo string, number int, sha, name string) (cievents.RunRef, bool, error) {
	var raw []byte
	err := q.QueryRow(ctx, `
		select coalesce(settlement->'check_runs', '[]'::jsonb) from pull_request_event_window_checks
		where repo = $1 and number = $2 and head_sha = $3`, repo, number, sha).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return cievents.RunRef{}, false, nil
	}
	if err != nil {
		return cievents.RunRef{}, false, err
	}
	var runs []cievents.RunRef
	if err := json.Unmarshal(raw, &runs); err != nil {
		return cievents.RunRef{}, false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, sha, err)
	}
	i := slices.IndexFunc(runs, func(run cievents.RunRef) bool { return run.Name == name })
	if i < 0 {
		return cievents.RunRef{}, false, nil
	}
	return runs[i], true, nil
}
