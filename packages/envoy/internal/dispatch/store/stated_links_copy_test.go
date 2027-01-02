package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// writeWithoutTriggers stores rows as they stood before the triggers that carry a write from one side to the other.
func writeWithoutTriggers(t *testing.T, database *Store, statement string) {
	t.Helper()
	if err := runScript(t.Context(), database, `begin; set local session_replication_role = replica; `+statement+`; commit`); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func seedWaitsOfBefore(t *testing.T, database *Store, issues string) {
	t.Helper()
	ctx := t.Context()
	execFixture(t, ctx, database, "the project", `insert into projects (key, name, default_assignee) values ('OLD', 'Old links', 'alice@example.com')`)
	execFixture(t, ctx, database, "the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'OLD-' || n, 'OLD', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U' || n from generate_series(1, $1::int) n`, issues)
	writeWithoutTriggers(t, database, `
		insert into issue_links (issue_key, kind, target_key, created_at)
		select waiting.key, 'blocked_by', blocker.key, '2026-03-01 10:00:00+00'::timestamptz + waiting.number * interval '1 minute'
		from issues waiting join issues blocker on blocker.number < waiting.number`)
}

func waitsDiffer(t *testing.T, database *Store) (differing int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from issue_links old
		full join (select from_id, to_id, at from stated_links where from_kind = 'issue' and kind = 'needs' and to_kind = 'issue') new
			on new.from_id = old.issue_key and new.to_id = old.target_key and new.at = old.created_at
		where old.issue_key is null or new.from_id is null`).Scan(&differing); err != nil {
		t.Fatal(err)
	}
	return differing
}

func TestTheCopyStatesEachWaitOfTheOlderTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedWaitsOfBefore(t, database, "40")
	execFixture(t, ctx, database, "a wait that a person's save stated already", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', 'OLD-3', 'needs', 'issue', 'OLD-2', '2026-03-01 10:03:00+00', '{"kind":"user","id":"alice"}', 0)`)

	copied, err := CopyStatedLinks(ctx, database.Pool, clock.Real(), "needs")
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(40*39/2 - 1); copied != want {
		t.Errorf("the copy appended %d links, want the %d that nobody stated before it", copied, want)
	}
	if differing := waitsDiffer(t, database); differing != 0 {
		t.Errorf("%d waits differ between the two tables after the copy, want none", differing)
	}
	var others int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples where kind = 'needs' and from_kind = 'issue'
			and not (who = '{"kind":"system","id":"stated-links-copy"}' and source_event = 0) and from_id || to_id <> 'OLD-3OLD-2'`).Scan(&others); err != nil {
		t.Fatal(err)
	}
	if others != 0 {
		t.Errorf("%d copied links name another writer than the copy, or an event, want none", others)
	}
	if again, err := CopyStatedLinks(ctx, database.Pool, clock.Real(), "needs"); err != nil || again != 0 {
		t.Errorf("a second run appended %d links and ended with %v, want none and no error", again, err)
	}
}

func TestTheCopyEndsWithAnErrorWhereTheTablesDiffer(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedWaitsOfBefore(t, database, "3")
	if _, err := CopyStatedLinks(t.Context(), database.Pool, clock.Real(), "needs"); err != nil {
		t.Fatal(err)
	}
	writeWithoutTriggers(t, database, `delete from issue_links where issue_key = 'OLD-3' and target_key = 'OLD-1'`)
	if _, err := CopyStatedLinks(t.Context(), database.Pool, clock.Real(), "needs"); !errors.Is(err, ErrStatedLinksDiffer) || !strings.Contains(err.Error(), "1 between issue_links and stated_links, and 0 between stated_links and graph_tuples, among them links of OLD-3") {
		t.Errorf("the copy ends with %v, want the link that only stated_links and the graph hold", err)
	}
	writeWithoutTriggers(t, database, `
		insert into issue_links (issue_key, kind, target_key) values ('OLD-3', 'blocked_by', 'OLD-1');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('issue', 'OLD-2', 'needs', 'issue', 'OLD-1', now(), '{"kind":"system","id":"a write past the trigger"}', 0, false)`)
	if _, err := CopyStatedLinks(t.Context(), database.Pool, clock.Real(), "needs"); !errors.Is(err, ErrStatedLinksDiffer) || !strings.Contains(err.Error(), "0 between issue_links and stated_links, and 1 between stated_links and graph_tuples, among them links of OLD-2") {
		t.Errorf("the copy ends with %v, want the link that the graph ended", err)
	}
}

// commitsOnSleep ends a transaction the first time that its caller waits for a lock.
type commitsOnSleep struct {
	clock.Clock
	commit func() error
	slept  int
}

func (c *commitsOnSleep) Sleep(context.Context, time.Duration) error {
	c.slept++
	if c.slept > 1 {
		return errors.New("the table is free and the comparison still waits")
	}
	return c.commit()
}

func TestTheComparisonWaitsForASaveOfTheOlderTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedWaitsOfBefore(t, database, "3")
	save, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = save.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := save.Exec(ctx, `lock table issue_links in row exclusive mode`); err != nil {
		t.Fatal(err)
	}
	waits := &commitsOnSleep{Clock: clock.Real(), commit: func() error { return save.Commit(ctx) }}
	if copied, err := CopyStatedLinks(ctx, database.Pool, waits, "needs"); err != nil || copied != 3 || waits.slept != 1 {
		t.Errorf("the copy appended %d links after %d waits and ended with %v, want 3 after one wait and no error", copied, waits.slept, err)
	}
}

func TestTheCopyBringsBackNoWaitThatASaveEndsMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := openTestStore(t)
	seedWaitsOfBefore(t, database, "3")
	save, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = save.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockOwner(ctx, save, IssueOwner("OLD-3")); err != nil {
		t.Fatal(err)
	}
	if _, err := save.Exec(ctx, `delete from issue_links where issue_key = 'OLD-3' and target_key = 'OLD-1'`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := CopyStatedLinks(ctx, database.Pool, clock.Real(), "needs")
		ended <- err
	}()
	testwait.Eventually(t, "the copy to wait for the save", func() bool {
		var waiting bool
		err := database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`)`).Scan(&waiting)
		return err == nil && waiting
	})
	if err := save.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-ended; err != nil {
		t.Fatal(err)
	}
	var stated bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from graph_tuples where from_id = 'OLD-3' and kind = 'needs' and to_id = 'OLD-1')`).Scan(&stated); err != nil {
		t.Fatal(err)
	}
	if stated {
		t.Error("the copy states a wait that a save had ended")
	}
}
