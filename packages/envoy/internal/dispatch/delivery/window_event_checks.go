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

func readWindowEvidences(ctx context.Context, q store.Queryer, refs []cievents.HeadRef) ([]json.RawMessage, error) {
	repos, shas := make([]string, len(refs)), make([]string, len(refs))
	for i, ref := range refs {
		repos[i], shas[i] = ref.Repo, ref.SHA
	}
	rows, err := q.Query(ctx, `select to_jsonb(e) from unnest($1::text[], $2::text[]) with ordinality as h (repo, sha, n)
		cross join lateral ci_window_evidence_stamp(h.repo, h.sha) e order by h.n`, repos, shas)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}

type windowRead struct {
	head cievents.Head
	view cievents.WindowChecks
}

func readWindowRecord(ctx context.Context, pool *store.Pool, reader cievents.Reader, repo, sha, verdictAppID string) (cievents.Head, cievents.WindowChecks, error) {
	records, err := readWindowRecords(ctx, pool, reader, []cievents.HeadRef{{Repo: repo, SHA: sha}}, verdictAppID)
	if err != nil {
		return cievents.Head{}, cievents.WindowChecks{}, err
	}
	return records[0].head, records[0].view, nil
}

func readWindowRecords(ctx context.Context, pool *store.Pool, reader cievents.Reader, refs []cievents.HeadRef, verdictAppID string) ([]windowRead, error) {
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	evidence, err := readWindowEvidences(ctx, tx, refs)
	if err != nil {
		return nil, err
	}
	heads, err := readHeadsBy(ctx, tx, reader, refs)
	if err != nil {
		return nil, err
	}
	records := make([]windowRead, len(refs))
	for i, head := range heads {
		records[i].head = head
		if head.Known {
			records[i].view = windowView(head, verdictAppID)
			records[i].view.Evidence = evidence[i]
		}
	}
	return records, tx.Commit(ctx)
}

func readHeadsBy(ctx context.Context, tx pgx.Tx, reader cievents.Reader, refs []cievents.HeadRef) ([]cievents.Head, error) {
	switch reader.(type) {
	case cievents.StoreReader, *cievents.StoreReader:
		return cievents.ReadHeads(ctx, tx, refs)
	}
	heads := make([]cievents.Head, len(refs))
	for i, ref := range refs {
		var err error
		if heads[i], err = reader.Read(ctx, ref.Repo, ref.SHA); err != nil {
			return nil, err
		}
	}
	return heads, nil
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

type windowObserved struct {
	changed bool
	refused bool
	thenErr error
}

func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cievents.WindowChecks, then func(pgx.Tx) error) (bool, error) {
	tx, err := duty.BeginFenced(ctx, pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	observed, err := writeWindowObservation(ctx, tx, repo, number, head, in, then)
	if err != nil {
		return false, err
	}
	return observed.changed, errors.Join(observed.thenErr, tx.Commit(ctx))
}

func writeWindowObservation(ctx context.Context, tx pgx.Tx, repo string, number int, head string, in cievents.WindowChecks, then func(pgx.Tx) error) (windowObserved, error) {
	if head == "" {
		return windowObserved{}, errors.New("window checks observation names no head")
	}
	encoded, err := json.Marshal(in)
	if err != nil {
		return windowObserved{}, err
	}
	failed, _, _, _ := windowCheckLists(in)
	stamp := mergewindow.CheckReads{}.Add(windowPullRequestCheckRuns(in), windowEventStatuses(in), windowObservedAt(ctx))
	keepDelayedRead := func() (windowObserved, error) {
		if _, observed := ctx.Value(windowReadAtKey{}).(time.Time); !observed {
			return windowObserved{refused: true}, nil
		}
		advanced, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp)
		return windowObserved{changed: advanced, refused: true}, err
	}
	tag, err := tx.Exec(ctx, `
		insert into pull_request_event_window_checks (repo, number, head_sha, settlement, failed_checks)
		select $1, $2, $3, $4, $5 where ci_window_evidence_current($1, $3, $4)
		on conflict (repo, number, head_sha) do nothing`, repo, number, head, encoded, failed)
	if err != nil {
		return windowObserved{}, err
	}
	if tag.RowsAffected() == 1 {
		if _, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp); err != nil {
			return windowObserved{}, err
		}
		thenErr, err := afterWindowObservation(ctx, tx, then)
		return windowObserved{changed: true, thenErr: thenErr}, err
	}
	var replace, unread bool
	if err := tx.QueryRow(ctx, `
		select settlement is distinct from $4::jsonb, unread from pull_request_event_window_checks
		where repo = $1 and number = $2 and head_sha = $3 for update`, repo, number, head, encoded).Scan(&replace, &unread); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return keepDelayedRead()
		}
		return windowObserved{}, err
	}
	var current bool
	if err := tx.QueryRow(ctx, `select ci_window_evidence_current($1, $2, $3)`, repo, head, encoded).Scan(&current); err != nil {
		return windowObserved{}, fmt.Errorf("check freshness of %s#%d at %s: %w", repo, number, head, err)
	}
	if !current {
		return keepDelayedRead()
	}
	advanced, err := recordWindowFirstCheckRead(ctx, tx, repo, number, head, stamp)
	if err != nil {
		return windowObserved{}, err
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
		return windowObserved{}, err
	}
	thenErr, err := afterWindowObservation(ctx, tx, then)
	return windowObserved{changed: replace || unread || advanced, thenErr: thenErr}, err
}
