package mergewindow_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func TestMergeWindowJournalPruneKeepsTheLastLabelWriteGitHubTook(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	ctx := t.Context()
	now := time.Now()
	old, young := now.Add(-32*24*time.Hour), now.Add(-29*24*time.Hour)
	for _, row := range []struct {
		number          int
		action, outcome string
		at              time.Time
	}{
		{1, "add", "written", old},
		{1, "remove", "failed", old.Add(time.Hour)},
		{2, "add", "written", old},
		{2, "remove", "written", young},
		{3, "add", "written", old},
		{4, "add", "failed", young},
		{5, "add", "written", old},
		{5, "remove", "unknown", old.Add(time.Hour)},
		{6, "add", "unknown", old},
		{7, "add", "written", old},
		{7, "add", "unknown", old.Add(time.Hour)},
	} {
		if _, err := database.Pool.Exec(ctx, `insert into merge_window_label_writes (repo, number, head, action, written_at, outcome)
			values ('acme/widgets', $1, 'h', $2, $3, $4)`, row.number, row.action, row.at, row.outcome); err != nil {
			t.Fatal(err)
		}
	}
	if err := mergewindow.PruneJournal(ctx, database.Pool, now); err != nil {
		t.Fatalf("prune the journal: %v", err)
	}
	rows, err := database.Pool.Query(ctx, `select number::text || ' ' || action || ' ' || outcome from merge_window_label_writes order by id`)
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
	if want := []string{"1 add written", "2 remove written", "3 add written", "4 add failed", "5 add written", "6 add unknown", "7 add unknown"}; !slices.Equal(kept, want) {
		t.Errorf("the label journal after the prune holds %v; want %v", kept, want)
	}
}
