package delivery

import (
	"bytes"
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

// CIWindow is what the CI intake records the merge window's view of a head by, after the batches
// that changed it committed (RecordHead): the window's repositories (DISPATCH_MERGE_WINDOW_REPOS), each as the
// setting spells it, empty for none; the deployment's approval check, Name "" for none; and the
// verdict App's id (DISPATCH_VERDICT_APP_ID). Projections times the check states each batch marks
// owed, nil for none.
type CIWindow struct {
	Repos         []string
	ApprovalCheck mergewindow.ApprovalCheck
	VerdictAppID  string
	ReadClock     func() time.Time
	Projections   *ProjectionTimer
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
	_, errs := w.recordHeads(ctx, pool, reader, []cievents.HeadRef{{Repo: repo, SHA: sha}})
	return errs[0]
}

func (w CIWindow) recordHeads(ctx context.Context, pool *store.Pool, reader cievents.Reader, heads []cievents.HeadRef) (moved []bool, errs []error) {
	moved, errs = make([]bool, len(heads)), make([]error, len(heads))
	pulls, err := openPullsAt(ctx, pool, heads)
	if err != nil {
		return moved, failEach(errs, err)
	}
	var at []int
	var refs []cievents.HeadRef
	for i, ref := range heads {
		if len(pulls[i]) > 0 {
			at, refs = append(at, i), append(refs, ref)
		}
	}
	if len(refs) == 0 {
		return moved, errs
	}
	records, err := readWindowRecords(ctx, pool, reader, refs, w.VerdictAppID)
	switch {
	case err != nil && len(heads) > 1:
		for i, ref := range heads {
			one, oneErrs := w.recordHeads(ctx, pool, reader, []cievents.HeadRef{ref})
			moved[i], errs[i] = one[0], oneErrs[0]
		}
		return moved, errs
	case err != nil:
		return moved, failEach(errs, err)
	}
	readClock := w.ReadClock
	if readClock == nil {
		readClock = time.Now
	}
	ctx = withWindowReadAt(ctx, readClock())
	for n, i := range at {
		if !records[n].head.Known {
			continue
		}
		var refused bool
		errs[i] = w.recordPulls(context.WithValue(ctx, windowRefusedKey{}, &refused), pool, refs[n], pulls[i], records[n])
		if errs[i] == nil && refused {
			var evidence json.RawMessage
			evidence, errs[i] = readWindowEvidence(ctx, pool, refs[n].Repo, refs[n].SHA)
			moved[i] = errs[i] == nil && !bytes.Equal(evidence, records[n].view.Evidence)
		}
	}
	return moved, errs
}

func failEach(errs []error, err error) []error {
	for i := range errs {
		errs[i] = err
	}
	return errs
}

func openPullsAt(ctx context.Context, pool *store.Pool, heads []cievents.HeadRef) ([][]int, error) {
	repos, shas := make([]string, len(heads)), make([]string, len(heads))
	for i, ref := range heads {
		repos[i], shas[i] = ref.Repo, ref.SHA
	}
	rows, err := pool.Query(ctx, `
		select h.n, p.number from unnest($1::text[], $2::text[]) with ordinality as h (repo, sha, n)
		join pull_request_heads p on lower(p.repo) = lower(h.repo) and p.head_sha = h.sha and p.state = 'open'
		order by h.n, p.number`, repos, shas)
	if err != nil {
		return nil, fmt.Errorf("read the open pull requests of %d heads: %w", len(heads), err)
	}
	pulls := make([][]int, len(heads))
	var n, number int
	if _, err := pgx.ForEachRow(rows, []any{&n, &number}, func() error {
		pulls[n-1] = append(pulls[n-1], number)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the open pull requests of %d heads: %w", len(heads), err)
	}
	return pulls, nil
}

func (w CIWindow) recordPulls(ctx context.Context, pool *store.Pool, ref cievents.HeadRef, numbers []int, read windowRead) error {
	var errs []error
	for _, number := range numbers {
		if err := w.recordPull(ctx, pool, ref.Repo, number, ref.SHA, read.view); err != nil {
			errs = append(errs, fmt.Errorf("record the window's view of %s#%d at %s: %w", ref.Repo, number, ref.SHA, err))
		}
		if err := journalWindowCheckRuns(ctx, pool, ref.Repo, number, ref.SHA, read.head); err != nil {
			errs = append(errs, fmt.Errorf("journal the check runs of %s#%d at %s: %w", ref.Repo, number, ref.SHA, err))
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
