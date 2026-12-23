package delivery

// The intake and reconcile project a head's checks from a committed snapshot.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowView is the window's view of head, Dispatch's CI record of a pull request's head, judged
// by the newest run of each App of each name (cievents.WindowView), without the merge window's and
// merge bot's own checks (mergewindow.IsMergeOutputCheck), which requiring would make readiness
// circular.
func windowView(head cievents.Head, verdictAppID string) cievents.WindowChecks {
	view := cievents.WindowView(head, verdictAppID)
	for _, set := range []map[string]string{view.Passed, view.Failed, view.Running, view.NotPassed} {
		maps.DeleteFunc(set, func(name, _ string) bool { return mergewindow.IsMergeOutputCheck(name) })
	}
	view.AppRuns = slices.DeleteFunc(view.AppRuns, func(run cievents.RunRef) bool { return mergewindow.IsMergeOutputCheck(run.Name) })
	return view
}

func readWindowEvidence(ctx context.Context, q store.Queryer, repo, sha string) (json.RawMessage, error) {
	var evidence json.RawMessage
	err := q.QueryRow(ctx, `select to_jsonb(e) from ci_window_evidence_stamp($1, $2) e`, repo, sha).Scan(&evidence)
	return evidence, err
}

func readWindowRecord(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha, verdictAppID string) (cievents.Head, cievents.WindowChecks, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	evidence, err := readWindowEvidence(ctx, tx, repo, sha)
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	// Store-backed reads take the same snapshot as the evidence stamp.
	switch reader.(type) {
	case cievents.StoreReader, *cievents.StoreReader:
		reader = cievents.StoreReader{Queryer: tx}
	}
	head, err := reader.Read(ctx, repo, sha)
	if err != nil || !head.Known {
		return head, cievents.WindowChecks{}, err
	}
	view := windowView(head, verdictAppID)
	view.Evidence = evidence
	return head, view, tx.Commit(ctx)
}

// windowCheckLists is what view says of each check name, as the merge window's readiness reads
// them (mergewindow.PullRequest), each sorted: failed, never nil, passed, running, and strict, the
// passed names whose detail is success, which the merge bot requires.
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

// windowPullRequestCheckRuns is each run of view's AppRuns, the newest run of each check name by
// each App, as the window's readiness reads one (mergewindow.CheckRun), in the order of name and
// then App: its App, its conclusion ("" while it has not completed), and whether that conclusion
// failed or was cancelled (cievidence.Conclusion.Class), read from the run itself and not from the
// set of its name. A required check that the base branch's rules pin to an App is judged by its
// App's run alone (mergewindow.FirstUnsuccessfulCheck), which the four lists of windowCheckLists,
// merging every producer of a name, cannot tell. A name the view reads not passed, one a gap of the
// record touches, gives no run, so no pinned check passes on a record that cannot decide it. nil
// where it gives no run.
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
			Failed: class == cievidence.ClassFail || class == cievidence.ClassCancelled})
	}
	return runs
}

// Reject a stale observation before clearing its unread marker or asking for an approval read.
func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cievents.WindowChecks, then func(pgx.Tx) error) (bool, error) {
	if head == "" {
		return false, errors.New("window checks observation names no head")
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return false, err
	}
	failed, _, _, _ := windowCheckLists(in)
	tx, err := pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	tag, err := tx.Exec(ctx, `
		insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, $2, $3, $4, $5 where ci_window_evidence_current($1, $3, $4)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, failed)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, commitWindowObservation(ctx, tx, then)
	}
	var replace, unread bool
	if err := tx.QueryRow(ctx, `
		select settlement is distinct from $4::jsonb, unread from pull_request_event_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head, encoded).Scan(&replace, &unread); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	// The insert may have waited on a concurrent projection. Judge freshness again after locking.
	var current bool
	if err := tx.QueryRow(ctx, `select ci_window_evidence_current($1, $2, $3)`, repo, head, encoded).Scan(&current); err != nil {
		return false, fmt.Errorf("check freshness of %s#%d at %s: %w", repo, number, head, err)
	}
	if !current {
		return false, nil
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
	return replace || unread, commitWindowObservation(ctx, tx, then)
}
