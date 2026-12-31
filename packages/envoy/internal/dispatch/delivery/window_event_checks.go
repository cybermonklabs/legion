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
	head, err := windowSnapshotReader(tx, reader).Read(ctx, repo, sha)
	if err != nil || !head.Known {
		return head, cievents.WindowChecks{}, err
	}
	view := windowView(head, verdictAppID)
	view.Evidence = evidence
	return head, view, tx.Commit(ctx)
}

func windowSnapshotReader(tx pgx.Tx, reader cievents.Reader) cievents.Reader {
	switch reader.(type) {
	case cievents.StoreReader, *cievents.StoreReader:
		return cievents.StoreReader{Queryer: tx}
	default:
		return reader
	}
}

type windowPageChecks struct {
	view      cievents.WindowChecks
	readState json.RawMessage
}

// The evidence stamp does not track the due time of repairs or whether a pull
// request head is open. Compare the affected parts of the CI record again when
// it would ordinarily be read for the pull request.
func windowPageReadState(head string) string {
	return fmt.Sprintf(`jsonb_build_object(
		'gave_up_repairs', (select coalesce(jsonb_agg(to_jsonb(owed) order by kind, object_id, object_name, suite_id), '[]'::jsonb)
			from (select distinct kind, object_id, object_name, suite_id from ci_repair_needs
				where lower(repo) = lower($1) and head_sha = %[1]s and gave_up_at <= now()) owed),
		'status_gap_applies', exists (select from ci_commit_statuses
			where lower(repo) = lower($1) and head_sha = %[1]s and last_message_at < (select max(gap_to) from ci_event_gaps))
			and (exists (select from pull_request_heads
				where lower(repo) = lower($1) and head_sha = %[1]s and state = 'open')
				or exists (select from ci_workflow_runs where lower(repo) = lower($1) and head_sha = %[1]s
					and event = 'merge_group' and first_stored_at > now() - interval '30 days')))
	`, head)
}

func readWindowPage(ctx context.Context, pool *store.Pool, reader cievents.HeadsReader, repo string, shas []string, verdictAppID string) map[string]*windowPageChecks {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	snapshot := windowSnapshotReader(tx, reader).(cievents.HeadsReader)
	readState := `null::jsonb`
	if _, stored := snapshot.(cievents.StoreReader); stored {
		readState = windowPageReadState("heads.sha")
	}
	rows, err := tx.Query(ctx, `select heads.sha, to_jsonb(stamp), `+readState+`
		from unnest($2::text[]) as heads(sha)
		cross join lateral ci_window_evidence_stamp($1, heads.sha) stamp
		where not exists (select from ci_receipt_uncovered where repo = lower($1) and head_sha = heads.sha)`, repo, shas)
	if err != nil {
		return nil
	}
	defer rows.Close()
	type headEvidence struct{ stamp, readState json.RawMessage }
	evidence := make(map[string]headEvidence, len(shas))
	for rows.Next() {
		var sha string
		var entry headEvidence
		if err := rows.Scan(&sha, &entry.stamp, &entry.readState); err != nil {
			return nil
		}
		evidence[sha] = entry
	}
	if rows.Err() != nil {
		return nil
	}
	refs := make([]cievents.HeadRef, len(shas))
	for i, sha := range shas {
		refs[i] = cievents.HeadRef{Repo: repo, SHA: sha}
	}
	records, err := snapshot.ReadHeads(ctx, refs)
	if err != nil {
		records = make([]cievents.Head, len(shas))
		for i := range records {
			records[i].Known = true
		}
	}
	if len(records) != len(shas) {
		return nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil
	}
	views := make(map[string]*windowPageChecks, len(shas))
	for i, record := range records {
		sha := shas[i]
		if entry := evidence[sha]; record.Known && len(entry.stamp) != 0 {
			view := windowView(record, verdictAppID)
			view.Evidence = entry.stamp
			views[sha] = &windowPageChecks{view: view, readState: entry.readState}
		}
	}
	return views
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

var errWindowPageEvidenceStale = errors.New("the page's CI evidence stopped being current")

func recordWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cievents.WindowChecks, then func(pgx.Tx) error) (bool, error) {
	return writeWindowObservation(ctx, pool, repo, number, head, in, true, then)
}

func writeWindowObservation(ctx context.Context, pool *store.Pool, repo string, number int, head string, in cievents.WindowChecks, keepDelayed bool, then func(pgx.Tx) error) (bool, error) {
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
		if !keepDelayed {
			return false, errWindowPageEvidenceStale
		}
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
