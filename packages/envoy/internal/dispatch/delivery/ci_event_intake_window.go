package delivery

import (
	"context"
	"encoding/json"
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
// setting spells it, empty for none; the deployment's approval check, Name "" for none; and the
// verdict App's id (DISPATCH_VERDICT_APP_ID).
type CIWindow struct {
	Repos         []string
	ApprovalCheck mergewindow.ApprovalCheck
	VerdictAppID  string
}

// ciWindowFailed is the ERROR line of a head whose window view the CI intake could not record. The
// batch stands: the window's reconcile reads the head again (WindowReconcile.readChecks).
const ciWindowFailed = "dispatch ci intake: the merge window's view of a head was not recorded; the window's reconcile reads it again"

// recordWindow records the window's view of each head of a window repository whose record results,
// a committed batch's, changed (RecordHead), reading the committed record. A head it could not
// record is logged at ERROR and counted, and the batch stands.
func (c *CIIntake) recordWindow(ctx context.Context, results []cievents.Result) {
	if len(c.window.Repos) == 0 {
		return
	}
	type head struct{ repo, sha string }
	var heads []head
	for _, result := range results {
		for _, applied := range result.Applied {
			repo, window := windowRepoOf(c.window.Repos, applied.Repo)
			if changed := (head{repo, applied.SHA}); applied.Changed && window && applied.SHA != "" && !slices.Contains(heads, changed) {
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
// Where w's approval check is configured and the view's newest run of its name is not the one the
// held view holds, by id, status and conclusion, or the held view holds none, the write also asks
// one direct read of the pull request (askWindowApprovalCheckRead), whose own guards ask at most
// once for each run id. A head the record holds no row of records nothing.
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
	record, err := reader.Read(ctx, repo, sha)
	if err != nil || !record.Known {
		return err
	}
	in, err := windowViewInput(ctx, pool, repo, w.VerdictAppID)
	if err != nil {
		return err
	}
	var errs []error
	for _, number := range numbers {
		in.Place = windowPlace(repo, number, sha)
		if err := w.recordPull(ctx, pool, repo, number, sha, cievents.WindowView(record, in)); err != nil {
			errs = append(errs, fmt.Errorf("record the window's view of %s#%d at %s: %w", repo, number, sha, err))
		}
		if err := journalWindowCheckRuns(ctx, pool, repo, number, sha, record); err != nil {
			errs = append(errs, fmt.Errorf("journal the check runs of %s#%d at %s: %w", repo, number, sha, err))
		}
	}
	return errors.Join(errs...)
}

// recordPull writes view, the view of pull request number's head sha, with the approval check's ask
// where RecordHead says.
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
				_, err := askWindowApprovalCheckRead(ctx, tx, repo, number, sha, w.ApprovalCheck.Name, run)
				return err
			}
		}
	}
	_, err := recordWindowObservation(ctx, pool, repo, number, sha, view, ask)
	return err
}

// heldWindowRun is the run named name that the held view of pull request number of repo at sha
// keeps, and whether it keeps one.
func heldWindowRun(ctx context.Context, q store.Queryer, repo string, number int, sha, name string) (cievents.RunRef, bool, error) {
	var raw []byte
	err := q.QueryRow(ctx, `
		select coalesce(settlement->'check_runs', '[]'::jsonb) from pull_request_window_checks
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
