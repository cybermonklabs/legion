package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func windowView(head cievents.Head, verdictAppID string) cievents.WindowChecks {
	view := cievents.WindowView(head, verdictAppID)
	for _, set := range []map[string]string{view.Passed, view.Failed, view.Running, view.NotPassed} {
		maps.DeleteFunc(set, func(name, _ string) bool { return mergewindow.IsMergeOutputCheck(name) })
	}
	view.AppRuns = slices.DeleteFunc(view.AppRuns, func(run cievents.RunRef) bool {
		if run.Name == checknames.MergeBotCheck && run.AppID != mergewindow.MergeBotApp {
			_, unread := head.Touched(run.Name)
			return unread
		}
		return mergewindow.IsMergeOutputCheck(run.Name)
	})
	return view
}

func readWindowEvidence(ctx context.Context, q store.Queryer, repo, sha string) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := q.QueryRow(ctx, `select to_jsonb(e) from ci_window_evidence_stamp($1, $2) e`, repo, sha).Scan(&evidence)
	return evidence, err
}

// readWindowRecord answers the record of sha and the window's view of it. The view is stored and read again later, so it holds what the
// record says once the lane serves: windowPullRequestsQuery takes no stored view while it does not.
func readWindowRecord(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha, verdictAppID string) (cievents.Head, cievents.WindowChecks, error) {
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	evidence, err := readWindowEvidence(ctx, tx, repo, sha)
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	switch reader.(type) {
	case cievents.StoreReader, *cievents.StoreReader:
		reader = cievents.StoreReader{Queryer: tx}
	}
	head, err := reader.Read(ctx, repo, sha)
	if err != nil || !head.Known {
		return head, cievents.WindowChecks{}, err
	}
	view := windowView(head.AsServed(), verdictAppID)
	view.Evidence = evidence
	return head, view, tx.Commit(ctx)
}

func windowCheckLists(view cievents.WindowChecks) (failed, passed, running, strict []string) {
	failed = slices.Sorted(maps.Keys(view.Failed))
	if failed == nil {
		failed = []string{}
	}
	passed, running = slices.Sorted(maps.Keys(view.Passed)), slices.Sorted(maps.Keys(view.Running))
	for _, name := range passed {
		if view.Passed[name] == "success" {
			strict = append(strict, name)
		}
	}
	return failed, passed, running, strict
}

func windowPullRequestCheckRuns(view cievents.WindowChecks) []mergewindow.CheckRun {
	var runs []mergewindow.CheckRun
	for _, ref := range view.AppRuns {
		if _, unread := view.NotPassed[ref.Name]; unread {
			continue
		}
		conclusion := ref.Conclusion
		if ref.Status != string(cievidence.RunCompleted) {
			conclusion = ""
		}
		class := cievidence.Conclusion(conclusion).Class()
		runs = append(runs, mergewindow.CheckRun{Name: ref.Name, Conclusion: conclusion, App: ref.AppID,
			Failed:  class == cievidence.ClassFail || class == cievidence.ClassCancelled,
			Running: ref.Status == "queued" || ref.Status == "in_progress"})
	}
	return runs
}

func windowEventStatuses(view cievents.WindowChecks) []mergewindow.CommitStatus {
	var statuses []mergewindow.CommitStatus
	for _, status := range view.Statuses {
		if _, unread := view.NotPassed[status.Context]; !unread {
			statuses = append(statuses, mergewindow.CommitStatus{Context: status.Context, State: status.State})
		}
	}
	return statuses
}

func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cievents.WindowChecks, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	failed, _, _, _ := windowCheckLists(in)
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	stamp := mergewindow.CheckReads{}.Add(windowPullRequestCheckRuns(in), windowEventStatuses(in), windowObservedAt(ctx))
	keepDelayedRead := func() (bool, error) {
		if _, observed := ctx.Value(windowReadAtKey{}).(time.Time); !observed {
			return false, nil
		}
		advanced, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp)
		if err != nil {
			return false, err
		}
		return advanced, tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, $2, $3, $4, $5 where ci_window_evidence_current($1, $3, $4)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, failed)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		if _, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp); err != nil {
			return false, err
		}
		return true, commitWindowObservation(ctx, tx, then)
	}
	var replace, unread bool
	if err := tx.QueryRow(ctx, `
		select settlement is distinct from $4::jsonb, unread from pull_request_event_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head, encoded).Scan(&replace, &unread); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return keepDelayedRead()
		}
		return false, err
	}
	var current bool
	if err := tx.QueryRow(ctx, `select ci_window_evidence_current($1, $2, $3)`, repo, head, encoded).Scan(&current); err != nil {
		return false, fmt.Errorf("check freshness of %s#%d at %s: %w", repo, number, head, err)
	}
	if !current {
		return keepDelayedRead()
	}
	advanced, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp)
	if err != nil {
		return false, err
	}
	switch {
	case replace:
		_, err = tx.Exec(ctx, `
			update pull_request_event_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
			where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, encoded, failed)
	case unread:
		_, err = tx.Exec(ctx, `
			update pull_request_event_window_checks set unread = false, updated_at = now()
			where repo = $1 and number = $2 and head_sha = $3`, repo, number, head)
	}
	if err != nil {
		return false, err
	}
	return replace || unread || advanced, commitWindowObservation(ctx, tx, then)
}

func commitWindowObservation(ctx context.Context, tx pgx.Tx, then func(pgx.Tx) error) error {
	if then == nil {
		return tx.Commit(ctx)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if thenErr := then(savepoint); thenErr != nil {
		if err := savepoint.Rollback(ctx); err != nil {
			return errors.Join(thenErr, err)
		}
		return errors.Join(thenErr, tx.Commit(ctx))
	}
	if err := savepoint.Commit(ctx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
