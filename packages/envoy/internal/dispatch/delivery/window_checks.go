package delivery

// The merge window's checks of a head: one view per pull request head (cievents.WindowChecks),
// taken from Dispatch's CI record of the head (cievents.WindowView). The CI intake writes it after
// each batch that changed the head's record (CIWindow.RecordHead), and the reconcile when it reads
// the head (WindowReconcile.readChecks). Both take the view from the committed record, which
// numbers its states by the stream sequence of its newest row (cievents.Head.Generation), so a
// view replaces the held one only where its generation is not lower (recordWindowObservation).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// windowLeftOut is the window's own check and the bot's, by every name: no view holds them, since
// requiring either would make readiness circular.
var windowLeftOut = []string{mergewindow.CheckRunName, mergewindow.OrderCheckRunName, mergewindow.BotCheckRunName}

// windowViewOpenCurrent is what the window tells the selection of a head it reads, which is an open
// pull request's current head: not current, so a name the record holds one suite of decides
// without its suite's facts, which the record does not hold yet.
const windowViewOpenCurrent = false

// windowOlderChecksView is the cause of the checks of a head whose row holds a view an older build
// took from the listener's record (one whose source is not cievents.WindowSourceLane): the window
// reads it as no view, so no name passes on that record, until a view of Dispatch's record
// replaces it.
const windowOlderChecksView = "checks view written by an older build"

// readWindowView is the window's view of pull request number of repo, as the setting spells repo,
// at sha: Dispatch's CI record of the head read through reader, judged by windowViewInput's input.
// known is false, and the view empty, where the record holds no row of the head.
func readWindowView(ctx context.Context, q store.Queryer, reader cievents.Reader, repo string, number int, sha, verdictAppID string) (cievents.WindowChecks, bool, error) {
	head, err := reader.Read(ctx, repo, sha)
	if err != nil || !head.Known {
		return cievents.WindowChecks{}, false, err
	}
	in, err := windowViewInput(ctx, q, repo, verdictAppID)
	if err != nil {
		return cievents.WindowChecks{}, false, err
	}
	in.Place = windowPlace(repo, number, sha)
	return cievents.WindowView(head, in), true, nil
}

// windowViewInput is what the window judges a head's record of repo by (cievents.WindowInput):
// the repository's required checks and the Apps its rules pin them to, as the window's last
// complete read of its rules recorded them (merge_window_repositories), none before that read; its
// CI checks map (cichecks.ReadHeads); verdictAppID; and the window's own checks, left out. The
// caller names the head (windowPlace).
func windowViewInput(ctx context.Context, q store.Queryer, repo, verdictAppID string) (cievents.WindowInput, error) {
	in := cievents.WindowInput{OpenCurrent: windowViewOpenCurrent, Repo: repo, VerdictAppID: verdictAppID, LeftOut: windowLeftOut}
	err := q.QueryRow(ctx, `select required_checks, coalesce(required_check_apps, '{}'::jsonb) from merge_window_repositories where repo = $1`,
		repo).Scan(&in.Required, &in.RequiredApps)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return cievents.WindowInput{}, fmt.Errorf("read the required checks of %s: %w", repo, err)
	}
	ciMaps, err := cichecks.ReadHeads(ctx, q, []string{repo})
	if err != nil {
		return cievents.WindowInput{}, err
	}
	in.Map = ciMaps[refs.RepoKey(repo)]
	return in, nil
}

// windowPlace names sha, the head of repo's pull request number, in a detail's words.
func windowPlace(repo string, number int, sha string) string {
	return fmt.Sprintf("%s, the head of %s#%d", sha, repo, number)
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

// windowHeldView is what recordWindowObservation reads of a held view: its source and generation.
type windowHeldView struct {
	Source     string `json:"source"`
	Generation uint64 `json:"generation"`
}

// recordWindowObservation writes in, the view of a head's checks, into the head's row, in one
// transaction under the row's lock, and clears the head's checks from unread: the record was read.
// It answers whether it wrote. A head with no row yet gets in. A held row is replaced where it was
// written by an older build (its source is not cievents.WindowSourceLane: that build took it from
// the listener's record, whose generations do not compare with the record's), where in's
// generation is greater, or where it is equal and in differs, as a view of the same record under
// required checks or rules read since; a lower generation, a view of an older state of the record,
// changes nothing but unread. Where then is given, it runs in the same transaction after the checks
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
		insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ($1, $2, $3, $4, $5)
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
		select settlement, unread from pull_request_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head).Scan(&raw, &unread); err != nil {
		return false, err
	}
	var held windowHeldView
	if err := json.Unmarshal(raw, &held); err != nil {
		return false, fmt.Errorf("decode the window checks of %s#%d at %s: %w", repo, number, head, err)
	}
	replace := held.Source != cievents.WindowSourceLane || in.Generation > held.Generation
	if !replace && in.Generation == held.Generation {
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
			update pull_request_window_checks set settlement = $4, failed_checks = $5, unread = false, updated_at = now()
			where repo = $1 and number = $2 and head_sha = $3`, repo, number, head, encoded, failed)
	case unread:
		_, err = tx.Exec(ctx, `
			update pull_request_window_checks set unread = false, updated_at = now()
			where repo = $1 and number = $2 and head_sha = $3`, repo, number, head)
	}
	if err != nil {
		return false, err
	}
	return replace || unread, commitWindowObservation(ctx, tx, then)
}

// commitWindowObservation commits tx, an observation's transaction, which holds the head's
// checks row locked, after then, where one is given, runs in it under a savepoint, so a row then
// locks is locked after the checks row. A then that fails is rolled back alone: the observation is
// committed as without it, and then's error answered.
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
