//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
)

const (
	checkRunJournalMirrorVersion       = 20270101063133
	dropMergeWindowPostAttemptsVersion = 20270102030001
)

const windowVerdictsInBoth = `
	with old as (
		select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed from merge_window_verdicts
	), kept as (
		select repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed
		from check_run_verdicts where check_name = 'merge-window'
	) select count(*) filter (where old is null or kept is null or old is distinct from kept) from old full join kept using (repo, head_sha)`

const windowAttemptsInBoth = `
	with old as (
		select id, regexp_replace(installation, '^mirrored:', '') installation, attempted_at, repo, head_sha, unresolved,
			creates_run, received_run_id, observe_after, success_held_until from merge_window_post_attempts
	), kept as (
		select id, regexp_replace(installation, '^mirrored:', '') installation, attempted_at, repo, head_sha, unresolved,
			creates_run, received_run_id, observe_after, success_held_until
		from check_run_post_attempts where check_name = 'merge-window'
	) select count(*) filter (where old is null or kept is null or old is distinct from kept) from old full join kept using (id)`

func journalText(t *testing.T, store *Store, query string, args ...any) string {
	t.Helper()
	var text string
	if err := store.Pool.QueryRow(t.Context(), `select (`+query+`)::text`, args...).Scan(&text); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return text
}

func requireJournalsEqual(t *testing.T, store *Store, after string) {
	t.Helper()
	if apart := journalText(t, store, windowVerdictsInBoth); apart != "0" {
		t.Errorf("after %s, %s verdicts differ between the two pairs", after, apart)
	}
	if apart := journalText(t, store, windowAttemptsInBoth); apart != "0" {
		t.Errorf("after %s, %s attempts differ between the two pairs", after, apart)
	}
}

func oldJournal(t *testing.T) *Store {
	t.Helper()
	store := openMigratedTestStore(t, checkRunJournalMirrorVersion-1)
	execScript(t, context.Background(), store, "a journal of the release before", `
		insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at, confirmed) values
			('o/q', 'passes', 11, 'success', 'Ready', 'a', '2027-01-01T00:00:00Z', true),
			('o/q', 'fails', 12, 'failure', 'Held', 'b', '2027-01-01T00:01:00Z', false),
			('o/q', 'unread', 13, 'action_required', 'Not judged', '', '2027-01-01T00:02:00Z', true),
			('o/other', 'passes', 14, 'success', 'Ready', 'c', '2027-01-01T00:03:00Z', true);
		insert into merge_window_post_attempts
			(installation, attempted_at, repo, head_sha, unresolved, creates_run, received_run_id, observe_after, success_held_until) values
			('installation:1', '2027-01-01T00:00:00Z', 'o/q', 'passes', false, true, 0, null, null),
			('installation:1', '2027-01-01T00:01:00Z', 'o/q', 'fails', true, true, 12, null, null),
			('installation:1', '2027-01-01T00:02:00Z', 'o/q', 'unanswered', true, true, 0, '2027-01-01T00:05:00Z', '2027-01-01T00:05:00Z'),
			('broker:checks', '2027-01-01T00:03:00Z', '', '', false, false, 0, null, null),
			('installation:1', '2027-01-01T00:04:00Z', 'o/q', 'gone', true, true, 0, 'infinity', null);
		delete from merge_window_post_attempts where head_sha = 'gone';
		insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at, app_id)
			values ('o/q', 'passes', 'Merge order', 21, 'success', 'First', '', '2027-01-01T00:00:00Z', 7)`)
	return store
}

func TestTheCheckRunJournalMigrationKeepsEachRowAndItsNumber(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	before := journalText(t, store, `select string_agg(id || ' ' || head_sha, ', ' order by id) from merge_window_post_attempts`)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	requireJournalsEqual(t, store, "the copy")
	if kept := journalText(t, store, `select string_agg(id || ' ' || head_sha, ', ' order by id) from check_run_post_attempts`); kept != before || !strings.HasPrefix(before, "1 passes, ") {
		t.Errorf("the attempts are %q after the copy, want %q, since GitHub holds each number", kept, before)
	}
	if verdicts := journalText(t, store, `select string_agg(concat_ws(' ', repo, head_sha, check_name, app_id), ', ' order by check_run_id) from check_run_verdicts`); verdicts !=
		"o/q passes merge-window 0, o/q fails merge-window 0, o/q unread merge-window 0, o/other passes merge-window 0, o/q passes Merge order 7" {
		t.Errorf("check_run_verdicts holds %s", verdicts)
	}
	for _, table := range []string{"merge_window_post_attempts", "check_run_post_attempts", "merge_window_post_attempts"} {
		execFixture(t, t.Context(), store, "a new attempt", `insert into `+table+` (installation, attempted_at) values ('installation:1', now())`)
	}
	if ids := journalText(t, store, `select string_agg(id::text, ' ' order by id) from (select id from merge_window_post_attempts union select id from check_run_post_attempts) u where id > 4`); ids != "6 7 8" {
		t.Errorf("the new attempts are %s, want 6 7 8: one sequence, above the deleted attempt 5, whose number GitHub may hold", ids)
	}
}

func TestTheCheckRunJournalMigrationRefusesARowItDidNotCopy(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	execFixture(t, t.Context(), store, "a window verdict that the old journal lacks", `
		insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
		values ('o/q', 'stray', 'merge-window', 99, 'success', '', '', now())`)
	err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion))
	if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), "differ in 1 rows") {
		t.Fatalf("the migration over a surplus row answered %v, want a refusal that counts it", err)
	}
	if rows := journalText(t, store, `select count(*) from check_run_verdicts`); rows != "2" {
		t.Errorf("check_run_verdicts holds %s rows after the refusal, want the 2 before it", rows)
	}
}

func TestTheCheckRunJournalDownMigrationKeepsBothBuildsRows(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	execFixture(t, t.Context(), store, "an attempt of this release", `
		insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:2', now(), 'merge-window')`)
	down, err := migrationFiles.ReadFile("migrations/20270101063133_check_run_journal_mirror.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	execScript(t, t.Context(), store, "the way back", string(down))
	execFixture(t, t.Context(), store, "an attempt of the release before", `
		insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`)
	if rows := journalText(t, store, `select string_agg(id || ' ' || installation, ', ' order by id) from merge_window_post_attempts`); rows !=
		"1 installation:1, 2 installation:1, 3 installation:1, 4 broker:checks, 6 installation:2, 7 installation:1" {
		t.Errorf("after the way back merge_window_post_attempts holds %s", rows)
	}
	if rows := journalText(t, store, `select string_agg(check_name, ', ') from check_run_verdicts`); rows != "Merge order" {
		t.Errorf("after the way back check_run_verdicts holds the checks %s, want Merge order alone", rows)
	}
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	requireJournalsEqual(t, store, "the second copy")
}

const journalRows = `
	select string_agg(r, E'\n' order by r) from (
		select to_jsonb(v)::text r from check_run_verdicts v
		union all select (to_jsonb(a) || jsonb_build_object('installation', regexp_replace(a.installation, '^mirrored:', '')))::text from check_run_post_attempts a
	) journal`

func TestTheMergeWindowsOldJournalGoesAndEachValueStays(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	execFixture(t, t.Context(), store, "an attempt of this release", `
		insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:2', now(), 'merge-window')`)
	before := journalText(t, store, journalRows)
	if copied := journalText(t, store, `select count(*) from check_run_post_attempts where installation like 'mirrored:%'`); copied != "4" {
		t.Fatalf("%s attempts carry the name of a copy before the deletion, want the 4 of the release before", copied)
	}
	if err := store.migrate(t.Context(), migrationsThrough(t, dropMergeWindowPostAttemptsVersion)); err != nil {
		t.Fatal(err)
	}
	if after := journalText(t, store, journalRows); after != before {
		t.Errorf("after the deletion the journal holds\n%s\nwant\n%s", after, before)
	}
	if installations := journalText(t, store, `select string_agg(id || ' ' || installation, ', ' order by id) from check_run_post_attempts`); installations !=
		"1 installation:1, 2 installation:1, 3 installation:1, 4 broker:checks, 6 installation:2" {
		t.Errorf("the attempts are %s, want each under its own installation", installations)
	}
	if left := journalText(t, store, `select coalesce(string_agg(name, ', ' order by name), '') from (
		select oid::regprocedure::text name from pg_proc where pronamespace = 'public'::regnamespace
			and prosrc ~ 'merge_window_(verdicts|post_attempts)|check_run_journal_lock|mirrored:'
		union all select tgname from pg_trigger where not tgisinternal and tgrelid in ('check_run_verdicts'::regclass, 'check_run_post_attempts'::regclass)
		union all select relname from pg_class where relname ~ '^merge_window_(verdicts|post_attempts)') asks`); left != "" {
		t.Errorf("after the deletion %s still ask for the old journal", left)
	}
	execScript(t, t.Context(), store, "a post of this release", `
		insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', now(), 'merge-window');
		update check_run_verdicts set confirmed = false where head_sha = 'passes' and check_name = 'merge-window'`)
	if id := journalText(t, store, `select max(id) from check_run_post_attempts`); id != "7" {
		t.Errorf("the next attempt is number %s, want 7", id)
	}
}

func TestTheOldJournalStaysWhereItHoldsAValueThatTheNewOneLacks(t *testing.T) {
	t.Parallel()
	for _, held := range []struct{ name, table, write, refusal string }{
		{"a verdict that was not copied", "merge_window_verdicts", `insert into merge_window_verdicts values ('o/q', 'alone', 31, 'success', 'Ready', '', now(), true)`,
			"merge_window_verdicts has 5 rows: check_run_verdicts lacks 1 and differs in 0"},
		{"a verdict that differs", "merge_window_verdicts", `update merge_window_verdicts set title = 'Later' where head_sha = 'fails'`,
			"merge_window_verdicts has 4 rows: check_run_verdicts lacks 0 and differs in 1"},
		{"an attempt that was not copied", "merge_window_post_attempts", `insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`,
			"merge_window_post_attempts has 5 rows: check_run_post_attempts lacks 1 and differs in 0"},
		{"an attempt that differs", "merge_window_post_attempts", `update merge_window_post_attempts set received_run_id = 99 where id = 2`,
			"merge_window_post_attempts has 4 rows: check_run_post_attempts lacks 0 and differs in 1"},
	} {
		t.Run(held.name, func(t *testing.T) {
			store := oldJournal(t)
			if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
				t.Fatal(err)
			}
			execScript(t, t.Context(), store, held.name, `alter table `+held.table+` disable trigger user; `+held.write+`; alter table `+held.table+` enable trigger user`)
			before := journalText(t, store, `select count(*) from `+held.table)
			err := store.migrate(t.Context(), migrationsThrough(t, dropMergeWindowPostAttemptsVersion))
			if !ReadSQLState(err).Is(pgerrcode.RaiseException) || !strings.Contains(err.Error(), held.refusal) {
				t.Fatalf("the deletion answered %v, want the refusal %q", err, held.refusal)
			}
			if after := journalText(t, store, `select count(*) from `+held.table); after != before {
				t.Errorf("%s holds %s rows after the refusal, want %s", held.table, after, before)
			}
		})
	}
}
