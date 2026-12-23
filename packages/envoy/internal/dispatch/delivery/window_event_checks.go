package delivery

// The merge window's checks of a head: one view per pull request head (cievents.WindowChecks),
// taken from Dispatch's CI record of the head (cievents.WindowView). The CI intake writes it after
// each batch that changed the head's record (CIWindow.RecordHead), and the reconcile when it reads
// the head (WindowReconcile.readChecks). Both take the view from the committed record, which
// orders its states by the stream epoch and sequence of its newest row.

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

// windowOlderChecksView is the cause of the checks of a head whose row holds a view an older build
// took from the listener's record (one whose source is not cievents.WindowSourceLane): the window
// reads it as no view, so no name passes on that record, until a view of Dispatch's record
// replaces it.
const windowOlderChecksView = "checks view written by an older build"

// readWindowView is the window's view of repo's head sha, as the setting spells repo: Dispatch's
// CI record of the head read through reader (windowView). known is false, and the view empty,
// where the record holds no row of the head.
func readWindowView(ctx context.Context, reader cievents.Reader, repo, sha, verdictAppID string) (cievents.WindowChecks, bool, error) {
	head, err := reader.Read(ctx, repo, sha)
	if err != nil || !head.Known {
		return cievents.WindowChecks{}, false, err
	}
	return windowView(head, verdictAppID), true, nil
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

// windowHeldView is the stream position of the held event projection.
type windowHeldView struct {
	Generation uint64 `json:"generation"`
	StreamEpoch int64 `json:"stream_epoch"`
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

// recordWindowObservation writes in, the view of a head's checks, into the head's row, in one
// transaction under the row's lock, and clears the head's checks from unread: the record was read.
// A view from an older epoch or sequence does not apply. At the same position a
// view can change, for example when the lane records a gap without changing a run.
// Where then is given, it runs in the same transaction after the checks
// row is written, before the commit (commitWindowObservation).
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
		insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, failed)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, commitWindowObservation(ctx, tx, then)
	}
	var raw []byte
	var unread bool
	if err := tx.QueryRow(ctx, `
		select settlement, unread from pull_request_event_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &unread); err != nil {
		return false, err
	}
	var held windowHeldView
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
	}
	if in.StreamEpoch < held.StreamEpoch || in.StreamEpoch == held.StreamEpoch && in.Generation < held.Generation {
		return false, nil
	}
	replace := in.StreamEpoch > held.StreamEpoch || in.Generation > held.Generation
	if !replace {
		var view cievents.WindowChecks
		if err := json.Unmarshal(raw, &view); err != nil {
			return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
		}
		again, err := json.Marshal(view)
		if err != nil {
			return false, err
		}
		replace = string(again) != string(encoded)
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
