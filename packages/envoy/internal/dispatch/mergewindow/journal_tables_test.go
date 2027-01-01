package mergewindow_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheWindowKeepsTheRunThatTheReleaseBeforePosted(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h, w := x.h, x.w
	h.Pass()
	first := w.require(t, "initial run", create(x.p, "success", freeTitle(1)))[0]
	publicationSQL(t, h, `create temp table posted on commit drop as
			select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed from merge_window_verdicts;
		delete from check_run_verdicts;
		insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed) table posted`)
	h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ($1, $2, 'Merge order', 42, 'failure', 'another check', '', $3)`, mergewindowtest.Repo, x.p, h.Clock.Now())
	app := func(check string) (run, app int64) {
		t.Helper()
		if err := h.Store.Pool.QueryRow(t.Context(), `select check_run_id, app_id from check_run_verdicts where repo = $1 and head_sha = $2 and check_name = $3`,
			mergewindowtest.Repo, x.p, check).Scan(&run, &app); err != nil {
			t.Fatal(err)
		}
		return run, app
	}
	if run, id := app("merge-window"); run != first.ID || id != 0 {
		t.Fatalf("the release before left run %d of App %d, want run %d of no named App", run, id, first.ID)
	}
	h.Evaluator = replica(h.Evaluator)
	h.Pass()
	w.require(t, "the same facts")

	h.Issue("ACME-1", "ACME", 3, "M")
	h.Pass()
	changed := w.since()
	if len(changed) != 1 || changed[0].Method != http.MethodPatch || changed[0].ID != first.ID {
		t.Fatalf("changed facts wrote %+v, want one change of run %d", changed, first.ID)
	}
	if run, id := app("merge-window"); run != first.ID || id != 1 {
		t.Errorf("the change left run %d of App %d, want run %d of the server's App 1", run, id, first.ID)
	}
	if run, _ := app("Merge order"); run != 42 {
		t.Errorf("the window left run %d of the other check, want its run 42", run)
	}
}

func TestTheWindowPrunesItsRowsOfClosedHeadsInBothJournals(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	x := newPair(t)
	h := x.h
	now := h.Clock.Now()
	for _, row := range []struct {
		head, check string
		at          time.Time
	}{
		{"old", "merge-window", now.Add(-8 * 24 * time.Hour)},
		{"young", "merge-window", now.Add(-6 * 24 * time.Hour)},
		{"old", "Merge order", now.Add(-8 * 24 * time.Hour)},
	} {
		h.Exec(`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ($1, $2, $3, 1, 'success', '', '', $4)`, mergewindowtest.Repo, row.head, row.check, row.at)
		h.Exec(`insert into check_run_post_attempts (installation, attempted_at, repo, head_sha, check_name, unresolved, creates_run, observe_after)
			values ('installation:9', $4, $1, $2, $3, true, true, 'infinity')`, mergewindowtest.Repo, row.head, row.check, row.at)
	}
	h.Pass()
	for _, kept := range []struct{ name, query, want string }{
		{"check_run_verdicts", `select string_agg(head_sha || ' ' || check_name, ', ' order by head_sha) from check_run_verdicts where head_sha in ('old', 'young')`, "old Merge order, young merge-window"},
		{"check_run_post_attempts", `select string_agg(head_sha || ' ' || check_name, ', ' order by head_sha) from check_run_post_attempts where head_sha in ('old', 'young')`, "old Merge order, young merge-window"},
		{"merge_window_verdicts", `select string_agg(head_sha, ', ') from merge_window_verdicts where head_sha in ('old', 'young')`, "young"},
		{"merge_window_post_attempts", `select string_agg(head_sha, ', ') from merge_window_post_attempts where head_sha in ('old', 'young')`, "young"},
	} {
		var got string
		if err := h.Store.Pool.QueryRow(t.Context(), kept.query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != kept.want {
			t.Errorf("after the pass %s holds %q, want %q", kept.name, got, kept.want)
		}
	}
}

// The journal's own lock, which its triggers take, comes after the budget's in every transaction.
// The other order would let a reservation and a write wait for each other.
func TestAReservationTakesTheBudgetsLockBeforeTheJournals(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	database := storetest.Open(t)
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `delete from check_run_verdicts where false`); err != nil {
		t.Fatal(err)
	}
	reserved := make(chan error, 1)
	go func() {
		_, _, err := mergewindow.ReserveCheckWrite(testwait.Context(t), database.Pool, "installation:1")
		reserved <- err
	}()
	storetest.WaitForLockWaiters(t, holder, 1)
	var budget bool
	if err := holder.QueryRow(t.Context(), `select exists (select from pg_locks l join pg_locks w using (pid)
		where l.locktype = 'advisory' and l.granted and l.classid::bigint = x'4d575254'::bigint and l.objsubid = 2
			and w.locktype = 'advisory' and not w.granted)`).Scan(&budget); err != nil {
		t.Fatal(err)
	}
	if !budget {
		t.Error("the reservation waits for the journal and does not hold the budget's lock")
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-reserved; err != nil {
		t.Fatal(err)
	}
}
