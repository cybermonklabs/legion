package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func retainedSearchIssue(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('RETAIN', 'Retained search', 'carol')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, created_by, rank)
		values ('RETAIN-1', 'RETAIN', 1, 'Astrolabe survey', '{"kind":"user","id":"carol"}', 'U')`)
}

func retainedSearchBegin(t *testing.T, database *Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func retainedSearchWaitPID(t *testing.T, database *Store, holder, waiter int32, ended <-chan error) {
	t.Helper()
	testwait.Eventually(t, "the refresh to wait behind the held transaction", func() bool {
		select {
		case err := <-ended:
			t.Fatalf("the refresh ended before its serialization hold: %v", err)
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `select $1 = any(pg_blocking_pids($2))`, holder, waiter).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
}

func TestRetainedCoverageRefreshRequiresPresentIssueWithoutPlaceholder(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, `create function reject_absent_coverage_insert() returns trigger language plpgsql as $$
		begin
			if not exists (select from issues where key = new.key) then
				raise exception 'absent issue placeholder';
			end if;
			return new;
		end $$`)
	changeRow(t, database, `create trigger absent_coverage_insert before insert on search_coverage_issues
		for each row execute function reject_absent_coverage_insert()`)
	changeRow(t, database, `select search_coverage_issue_refresh('MISSING-1')`)
	var rows, deltas int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from search_coverage_issues),
		(select count(*) from search_coverage_deltas where kind = 'issue')`).Scan(&rows, &deltas); err != nil || rows != 0 || deltas != 0 {
		t.Fatalf("missing refresh leaves rows=%d deltas=%d (%v), want 0, 0", rows, deltas, err)
	}
	retainedSearchIssue(t, database)
	var project string
	var hasText bool
	if err := database.Pool.QueryRow(t.Context(), `select project_key, has_text from search_coverage_issues where key = 'RETAIN-1'`).Scan(&project, &hasText); err != nil || project != "RETAIN" || !hasText {
		t.Fatalf("live refresh project=%q has_text=%t (%v)", project, hasText, err)
	}
	changeRow(t, database, `drop trigger absent_coverage_insert on search_coverage_issues`)
	if _, err := database.Pool.Exec(t.Context(), `insert into search_coverage_issues
		(key, has_text, matched, model, dead, waited_since, inputs)
		values ('MISSING-1', false, false, '', false, now(), '')`); !ReadSQLState(err).Is("23503") {
		t.Fatalf("new coverage with unknown live parent: %v, want 23503", err)
	}
}

func TestRetainedCoverageRefreshResnapshotsAfterConcurrentInputCommit(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedSearchIssue(t, database)
	first := retainedSearchBegin(t, database)
	second := retainedSearchBegin(t, database)
	var holder, waiter int32
	if err := first.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if err := second.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&waiter); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(t.Context(), `update issues set title = 'Committed resnapshot title' where key = 'RETAIN-1'`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := second.Exec(t.Context(), `select search_coverage_issue_refresh('RETAIN-1')`)
		ended <- err
	}()
	retainedSearchWaitPID(t, database, holder, waiter, ended)
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the refresh after the input commit", ended); err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var current bool
	if err := database.Pool.QueryRow(t.Context(), `select right(inputs, length('Committed resnapshot title')) = 'Committed resnapshot title'
		from search_coverage_issues where key = 'RETAIN-1'`).Scan(&current); err != nil || !current {
		t.Fatalf("post-wait input snapshot current=%t (%v)", current, err)
	}
}

func TestRetainedCoverageRefreshBesideDeleteCleansStateAndCommittedDeltas(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedSearchIssue(t, database)
	first := retainedSearchBegin(t, database)
	second := retainedSearchBegin(t, database)
	var holder, waiter int32
	if err := first.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if err := second.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&waiter); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Exec(t.Context(), `select search_coverage_issue_refresh('RETAIN-1')`); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := second.Exec(t.Context(), `delete from issues where key = 'RETAIN-1'`)
		ended <- err
	}()
	retainedSearchWaitPID(t, database, holder, waiter, ended)
	if _, err := first.Exec(t.Context(), `select search_coverage_issue_refresh('RETAIN-1')`); err != nil {
		t.Fatal(err)
	}
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the issue deletion after the refresh commit", ended); err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var rows, balance int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from search_coverage_issues where key = 'RETAIN-1'),
		coalesce((select sum(items) from search_coverage_deltas where kind = 'issue'), 0)`).Scan(&rows, &balance); err != nil || rows != 0 || balance != 0 {
		t.Fatalf("committed cleanup rows=%d delta balance=%d (%v), want 0, 0", rows, balance, err)
	}
}

func retainedSearchVisible(t *testing.T, database *Store, person, projects string, open bool, id string) int {
	t.Helper()
	var count int
	err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `select set_config('dispatch.viewer_person', $1, true),
			set_config('dispatch.viewer_sees', $2, true), set_config('dispatch.viewer_open', $3, true)`, person, projects, fmt.Sprint(open)); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select count(*) from search_term_queue where coalesce(item_id::text, issue_key, artifact_id::text) = $1`, id).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestRetainedSearchQueueDeletedSourceKeepsReaderAndCopiedTargets(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedSearchIssue(t, database)
	changeRow(t, database, `insert into projects (key, name, default_assignee) values ('COPY', 'Copied source', 'carol')`)
	const id = "74000000-0000-4000-8000-000000000001"
	changeRow(t, database, `insert into comments (id, issue_key, author, body, reader_person, copied_project_keys, copied_owner_required, copied_parties)
		values ($1, 'RETAIN-1', '{"kind":"user","id":"carol"}', 'Retained vernier words', 'carol', '{COPY}', true, '{person:carol}')`, id)
	changeRow(t, database, `delete from search_term_queue`)
	changeRow(t, database, `delete from comments where id = $1`, id)
	var rows int
	var project, reader string
	var targets, parties []string
	var ownerRequired bool
	if err := database.Pool.QueryRow(t.Context(), `select project_key, reader_person, target_project_keys, target_owner_required, target_parties
		from search_term_queue where kind = 'comment' and item_id = $1`, id).Scan(&project, &reader, &targets, &ownerRequired, &parties); err != nil || project != "RETAIN" || reader != "carol" || !ownerRequired || !slices.Equal(targets, []string{"COPY"}) || !slices.Equal(parties, []string{"person:carol"}) {
		t.Fatalf("deleted source protection project=%q reader=%q targets=%v owner-required=%t parties=%v (%v)", project, reader, targets, ownerRequired, parties, err)
	}
	for _, row := range []struct {
		person, projects string
		open             bool
		want             int
	}{
		{"carol", "COPY,RETAIN", false, 1},
		{"carol", "RETAIN", false, 0},
		{"dave", "COPY,RETAIN", true, 0},
		{"dave", "COPY,RETAIN", false, 0},
	} {
		if got := retainedSearchVisible(t, database, row.person, row.projects, row.open, id); got != row.want {
			t.Errorf("person=%s projects=%s full=%t reads %d deletion rows, want %d", row.person, row.projects, row.open, got, row.want)
		}
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_term_queue_sources where item_id = $1`, id).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("independent deleted source records=%d (%v), want 1", rows, err)
	}
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "search_term_queue")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `alter table search_term_queue disable trigger zz_row_security_stamp`)
	changeRow(t, database, `update search_term_queue set project_key = 'COPY', reader_person = null, target_project_keys = '{}' where item_id = $1`, id)
	var differences int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_term_queue t cross join lateral (`+metadata.ExpectedKeys+`) k
		where t.item_id = $1 and (t.project_key, t.reader_person, t.target_project_keys)
		is distinct from (k.key_project_key, k.key_reader_person, k.key_target_project_keys)`, id).Scan(&differences); err != nil || differences != 1 {
		t.Fatalf("independent captured provenance detects %d altered outputs (%v), want 1", differences, err)
	}
}

func TestRetainedSearchQueueProjectlessDeletionKeepsActualOwnerParties(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	const id = "74000000-0000-4000-8000-000000000002"
	changeRow(t, database, `insert into messages (id, author, target, body)
		values ($1, '{"kind":"user","id":"carol"}', 'person:dave', 'Owner retained words')`, id)
	changeRow(t, database, `delete from search_term_queue`)
	changeRow(t, database, `delete from messages where id = $1`, id)
	var owner string
	var parties []string
	if err := database.Pool.QueryRow(t.Context(), `select owner, parties from search_term_queue where item_id = $1`, id).Scan(&owner, &parties); err != nil || owner != "person:carol" || !slices.Equal(parties, []string{"person:carol", "person:dave"}) {
		t.Fatalf("projectless retained owner=%q parties=%v (%v)", owner, parties, err)
	}
	for _, row := range []struct {
		person string
		want   int
	}{{"carol", 1}, {"dave", 1}, {"other", 0}} {
		if got := retainedSearchVisible(t, database, row.person, "", false, id); got != row.want {
			t.Errorf("person %s reads %d owner deletion rows, want %d", row.person, got, row.want)
		}
	}
}

func TestRetainedSearchQueueRejectsUnknownParentAndCountsLegacyIncomplete(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	// A full member reads a row of unknown protection while no project is hidden from them.
	plant(t, database, "projects", map[string]any{"key": "HIDDEN", "visibility": "private", "owner": "alice"})
	if _, err := database.Pool.Exec(t.Context(), `insert into search_term_queue (kind, issue_key, old_search, project_key)
		values ('issue', 'UNKNOWN-1', to_tsvector('simple', 'unknown'), 'FORGED')`); !ReadSQLState(err).Is("23503") {
		t.Fatalf("fresh queue with unknown parent: %v, want 23503", err)
	}
	plant(t, database, "search_term_queue", map[string]any{"kind": "issue", "issue_key": "LEGACY-1", "project_key": "FORGED", "old_search": "'legacy':1"})
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "search_term_queue")
	if err != nil {
		t.Fatal(err)
	}
	var incomplete, expected int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where (`+metadata.Complete+`) is not true),
		count(*) filter (where exists (select from (`+metadata.ExpectedKeys+`) k)) from search_term_queue t where issue_key = 'LEGACY-1'`).Scan(&incomplete, &expected); err != nil || incomplete != 1 || expected != 0 {
		t.Fatalf("legacy orphan incomplete=%d expected-source=%d (%v), want 1, 0", incomplete, expected, err)
	}
	if got := retainedSearchVisible(t, database, "other", "", true, "LEGACY-1"); got != 0 {
		t.Errorf("full member reads %d unknown legacy rows before the old-writer update, want 0", got)
	}
	changeRow(t, database, `update search_term_queue set old_search = old_search where issue_key = 'LEGACY-1'`)
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_term_queue t where issue_key = 'LEGACY-1' and (`+metadata.Complete+`) is not true`).Scan(&incomplete); err != nil || incomplete != 1 {
		t.Fatalf("old writer promoted unknown legacy row: incomplete=%d (%v)", incomplete, err)
	}
	if got := retainedSearchVisible(t, database, "other", "", true, "LEGACY-1"); got != 0 {
		t.Errorf("old-writer update exposes %d unknown legacy rows to a full member, want 0", got)
	}
	var project string
	if err := database.Pool.QueryRow(t.Context(), `select project_key from search_term_queue where issue_key = 'LEGACY-1'`).Scan(&project); err != nil || project != "FORGED" {
		t.Errorf("unknown legacy update discarded earlier protection: project=%q error=%v", project, err)
	}
	plant(t, database, "search_term_queue", map[string]any{
		"kind": "issue", "issue_key": "UNFILLED-1", "old_search": "'unfilled':1",
	})
	if got := retainedSearchVisible(t, database, "other", "", true, "UNFILLED-1"); got != 0 {
		t.Errorf("full member reads %d unfilled retained queue rows, want 0", got)
	}
	var changed int
	if err := database.Pool.QueryRow(t.Context(), searchTermQueueFillStatementSQL(), "(0,0)", "(4294967295,0)").Scan(&changed); err != nil || changed != 0 {
		t.Fatalf("settled unknown legacy fill reports changed=%d (%v), want 0", changed, err)
	}
}

func TestRetainedSearchQueueDrainSnapshotAndDeletedScopeStayUnchanged(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	retainedSearchIssue(t, database)
	const id = "74000000-0000-4000-8000-000000000003"
	changeRow(t, database, `insert into messages (id, issue_key, author, body)
		values ($1, 'RETAIN-1', '{"kind":"user","id":"carol"}', 'Vernier')`, id)
	changeRow(t, database, `delete from search_term_queue`)
	writer := retainedSearchBegin(t, database)
	if _, err := writer.Exec(t.Context(), `delete from messages where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var snapshot string
	if err := database.Pool.QueryRow(t.Context(), `select pg_current_snapshot()::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var visible bool
	if err := database.Pool.QueryRow(t.Context(), `select pg_visible_in_snapshot(xid, $2::pg_snapshot) from search_term_queue where item_id = $1`, id, snapshot).Scan(&visible); err != nil || visible {
		t.Fatalf("committed deletion visible to earlier drain snapshot=%t (%v), want false", visible, err)
	}
	var applied int
	if err := database.Pool.QueryRow(t.Context(), `with drained as (
		delete from search_term_queue q where pg_visible_in_snapshot(q.xid, pg_current_snapshot()) and
		coalesce((select i.project_key from issues i where i.key = q.issue_key),
		(select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc'))) = 'RETAIN'
		returning old_search)
		select count(*) from drained where old_search @@ to_tsquery('english', 'vernier')`).Scan(&applied); err != nil || applied != 1 {
		t.Fatalf("live-scope deletion applies %d old vectors (%v), want 1", applied, err)
	}
	changeRow(t, database, `delete from issues where key = 'RETAIN-1'`)
	var selected, swept int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_term_queue q where
		coalesce((select i.project_key from issues i where i.key = q.issue_key),
		(select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc'))) = 'RETAIN'`).Scan(&selected); err != nil || selected != 0 {
		t.Fatalf("deleted-scope count resolver selects %d rows (%v), want 0", selected, err)
	}
	if err := database.Pool.QueryRow(t.Context(), `with swept as (delete from search_term_queue q where
		coalesce((select i.project_key from issues i where i.key = q.issue_key),
		(select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc'))) is null returning id)
		select count(*) from swept`).Scan(&swept); err != nil || swept != 1 {
		t.Fatalf("deleted scope sweep removes %d rows (%v), want 1", swept, err)
	}
	var sources int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_term_queue_sources`).Scan(&sources); err != nil || sources != 0 {
		t.Fatalf("drain and sweep leave %d source records (%v), want 0", sources, err)
	}
}
