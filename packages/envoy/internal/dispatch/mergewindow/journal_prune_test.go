package mergewindow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// PruneJournal deletes every journal row older than the journal's 30 days, of any repository,
// decided or not, and every Dispatch change no evaluator journalled within a day; younger rows
// stay. A prune of the judged repository's decided rows alone keeps the undecided row and the
// row of a repository the window no longer reads.
func TestMergeWindowJournalPruneDeletesOldRowsOfEveryRepository(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	ctx := t.Context()
	now := time.Now()
	old, young := now.Add(-31*24*time.Hour), now.Add(-29*24*time.Hour)
	for number, row := range []struct {
		repo    string
		at      time.Time
		decided bool
	}{
		{"acme/widgets", old, true},
		{"acme/widgets", old, false},
		{"acme/gone", old, false},
		{"acme/widgets", young, false},
		{"acme/gone", young, true},
	} {
		var decided *time.Time
		if row.decided {
			decided = &now
		}
		if _, err := database.Pool.Exec(ctx, `insert into merge_window_events (repo, number, head, kind, source, event_at, decided_at, verdict)
			values ($1, $4, 'h', 'push', 'github', $2, $3, case when $3::timestamptz is null then '' else 'free' end)`, row.repo, row.at, decided, number); err != nil {
			t.Fatal(err)
		}
	}
	for _, at := range []time.Time{now.Add(-25 * time.Hour), now.Add(-23 * time.Hour)} {
		if _, err := database.Pool.Exec(ctx, `insert into merge_window_dispatch_changes (issue, kind, source_id, changed_at) values ('ACME-1', 'result', '1', $1)`, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := mergewindow.PruneJournal(ctx, database.Pool, now); err != nil {
		t.Fatalf("prune the journal: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `select repo || ' ' || (decided_at is not null)::text from merge_window_events order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"acme/gone true", "acme/widgets false"}; !slices.Equal(kept, want) {
		t.Errorf("the journal after the prune holds %v; want the two rows younger than 30 days, %v", kept, want)
	}
	var changes int
	if err := database.Pool.QueryRow(ctx, `select count(*) from merge_window_dispatch_changes`).Scan(&changes); err != nil {
		t.Fatal(err)
	}
	if changes != 1 {
		t.Errorf("the Dispatch changes after the prune are %d; want the one younger than a day", changes)
	}
}
