//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const checkRunJournalMirrorVersion = 20270101063133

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

func TestEachJournalHoldsWhatABuildWritesToTheOther(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	for _, write := range []struct{ name, sql, query, want string }{
		{"the release before posts a new verdict", `insert into merge_window_verdicts values ('o/q', 'new', 31, 'success', 'Ready', '', now(), true)`,
			`select check_run_id || ' ' || app_id from check_run_verdicts where head_sha = 'new'`, "31 0"},
		{"this release patches it", `update check_run_verdicts set title = 'Patched', app_id = 7 where head_sha = 'new' and check_name = 'merge-window'`,
			`select title from merge_window_verdicts where head_sha = 'new'`, "Patched"},
		{"the release before patches the same run", `update merge_window_verdicts set confirmed = false where head_sha = 'new'`,
			`select app_id || ' ' || confirmed from check_run_verdicts where head_sha = 'new'`, "7 false"},
		{"the release before posts another run", `insert into merge_window_verdicts values ('o/q', 'new', 32, 'action_required', 'Not judged', '', now(), true)
			on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id, conclusion = excluded.conclusion, confirmed = true`,
			`select check_run_id || ' ' || conclusion || ' ' || app_id from check_run_verdicts where head_sha = 'new'`, "32 action_required 0"},
		{"this release forgets it", `delete from check_run_verdicts where head_sha = 'new' and check_name = 'merge-window'`,
			`select count(*) from merge_window_verdicts where head_sha = 'new'`, "0"},
		{"the release before forgets a verdict", `delete from merge_window_verdicts where head_sha = 'unread'`,
			`select count(*) from check_run_verdicts where head_sha = 'unread'`, "0"},
		{"this release reserves an attempt", `insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:2', now(), 'merge-window')`,
			`select id || ' ' || installation from merge_window_post_attempts where installation like '%:2'`, "6 mirrored:installation:2"},
		{"the release before gives it a head", `update merge_window_post_attempts set repo = 'o/q', head_sha = 'two', unresolved = true, creates_run = true where id = 6`,
			`select head_sha || ' ' || unresolved || ' ' || installation from check_run_post_attempts where id = 6`, "two true installation:2"},
		{"the release before defers its observation", `update merge_window_post_attempts set observe_after = to_timestamp(100) where id = 6`,
			`select extract(epoch from observe_after)::int::text from check_run_post_attempts where id = 6`, "100"},
		{"this release makes it due", `update check_run_post_attempts set observe_after = null where id = 6`,
			`select count(observe_after) from merge_window_post_attempts where id = 6`, "0"},
		{"this release defers its observation", `update check_run_post_attempts set observe_after = to_timestamp(200) where id = 6`,
			`select extract(epoch from observe_after)::int::text from merge_window_post_attempts where id = 6`, "200"},
		{"the release before makes it due", `update merge_window_post_attempts set observe_after = null where id = 6`,
			`select count(observe_after) from check_run_post_attempts where id = 6`, "0"},
		{"this release defers it again", `update check_run_post_attempts set observe_after = to_timestamp(200) where id = 6`,
			`select extract(epoch from observe_after)::int::text from merge_window_post_attempts where id = 6`, "200"},
		{"the release before holds its head", `update merge_window_post_attempts set success_held_until = to_timestamp(300) where id = 6`,
			`select extract(epoch from success_held_until)::int || ' ' || extract(epoch from observe_after)::int from check_run_post_attempts where id = 6`, "300 200"},
		{"this release holds its head", `update check_run_post_attempts set success_held_until = to_timestamp(400) where id = 6`,
			`select extract(epoch from success_held_until)::int || ' ' || extract(epoch from observe_after)::int from merge_window_post_attempts where id = 6`, "400 200"},
		{"this release stores its receipt", `update check_run_post_attempts set received_run_id = 41 where id = 6`,
			`select received_run_id || ' ' || installation from merge_window_post_attempts where id = 6`, "41 mirrored:installation:2"},
		{"this release prunes it", `delete from check_run_post_attempts where id = 6`,
			`select count(*) from merge_window_post_attempts where id = 6`, "0"},
		{"the release before prunes an attempt", `delete from merge_window_post_attempts where id = 1`,
			`select count(*) from check_run_post_attempts where id = 1`, "0"},
		{"another check posts at the same head", `insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
			values ('o/q', 'fails', 'Merge order', 51, 'success', 'First', '', now())`,
			`select string_agg(check_run_id::text, ' ') from merge_window_verdicts where head_sha = 'fails'`, "12"},
		{"another check reserves an attempt", `insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:3', now(), 'Merge order')`,
			`select count(*) from merge_window_post_attempts where installation like '%:3'`, "0"},
		{"another check's rows go", `delete from check_run_verdicts where check_name = 'Merge order'`,
			`select string_agg(head_sha, ' ' order by head_sha) from merge_window_verdicts where repo = 'o/q'`, "fails passes"},
	} {
		execFixture(t, t.Context(), store, write.name, write.sql)
		if got := journalText(t, store, write.query); got != write.want {
			t.Errorf("%s: the other journal answers %q, want %q", write.name, got, write.want)
		}
		requireJournalsEqual(t, store, write.name)
	}
}

func TestAnAttemptCountsOnceInTheTwoJournalsTogether(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	execScript(t, t.Context(), store, "three attempts of each build", `
		insert into merge_window_post_attempts (installation, attempted_at) select 'installation:1', now() from generate_series(1, 3);
		insert into check_run_post_attempts (installation, attempted_at, check_name) select 'installation:1', now(), 'merge-window' from generate_series(1, 3)`)
	both := journalText(t, store, `select count(*) from (select id from merge_window_post_attempts where installation = 'installation:1'
		union all select id from check_run_post_attempts where installation = 'installation:1') attempts`)
	one := journalText(t, store, `select count(*) from check_run_post_attempts where installation in ('installation:1', 'mirrored:installation:1')`)
	if both != "9" || one != "9" {
		t.Errorf("the sum over both tables counts %s attempts and the sum over the new one %s, want the 9 that were made", both, one)
	}
}

func bothJournals(t *testing.T) (*Store, func(*testing.T) pgx.Tx) {
	t.Helper()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	return store, func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
}

func attemptsInTurn(condition string) string {
	return `id = any((select check_run_attempts_in_turn(array(select a.id from check_run_post_attempts a where ` + condition +
		`)))::bigint[]) and (` + condition + `)`
}

// Each write stops once it holds its first rows, so the second one comes while the first still needs
// the other table's. The deferral changes both attempts of its head, and the others the last of them.
func TestTwoBuildsWriteOneAttemptInTurn(t *testing.T) {
	t.Parallel()
	store, begin := bothJournals(t)
	ctx := t.Context()
	execScript(t, ctx, store, "a second attempt of the head, and a gate between the two rows of a write", `
		insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run)
			values ('installation:1', '2027-01-01T00:04:30Z', 'o/q', 'unanswered', true, true);
		create function gate() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(77); return null; end $$;
		create trigger a_gate after update or delete on merge_window_post_attempts
			for each row when (pg_trigger_depth() = 0) execute function gate();
		create trigger a_gate after update or delete on check_run_post_attempts
			for each row when (pg_trigger_depth() = 0) execute function gate()`)
	const last = `id = (select max(id) from check_run_post_attempts where head_sha = 'unanswered')`
	type write struct{ name, statement string }
	for _, older := range []write{
		{"the release before's receipt", `update merge_window_post_attempts set received_run_id = 61, observe_after = null where ` + last + ` and unresolved`},
		{"the release before's recovery", `update merge_window_post_attempts set received_run_id = 61 where ` + last + ` and unresolved and received_run_id = 0`},
		{"the release before's deletion", `delete from merge_window_post_attempts where ` + last},
	} {
		for _, newer := range []write{
			{"this release's receipt", `update check_run_post_attempts set received_run_id = 61, observe_after = null where ` + attemptsInTurn(last+` and unresolved`)},
			{"this release's deferral", `update check_run_post_attempts set observe_after = 'infinity' where ` +
				attemptsInTurn(`repo = 'o/q' and check_name = 'merge-window' and head_sha = 'unanswered' and unresolved`)},
			{"this release's deletion", `delete from check_run_post_attempts where ` + attemptsInTurn(last)},
		} {
			for _, pair := range [][2]write{{older, newer}, {newer, older}} {
				t.Run(pair[0].name+" then "+pair[1].name, func(t *testing.T) {
					gate, first, second := begin(t), begin(t), begin(t)
					if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(77)`); err != nil {
						t.Fatal(err)
					}
					firstWrote := started(func() error { _, err := first.Exec(ctx, pair[0].statement); return err })
					requireBlockedBy(t, store, gate, first, firstWrote)
					secondWrote := started(func() error { _, err := second.Exec(ctx, pair[1].statement); return err })
					testwait.Until(t, "the second write to wait", func() (string, bool) {
						waits := journalText(t, store, `select count(*) from pg_locks where pid = $1 and not granted`, int32(BackendPID(second)))
						return waits, waits == "1"
					})
					if err := gate.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := <-firstWrote; err != nil {
						t.Errorf("%s: %v", pair[0].name, err)
					}
					if err := first.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
					if err := <-secondWrote; err != nil {
						t.Errorf("%s: %v", pair[1].name, err)
					}
					if err := second.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				})
			}
		}
	}

	turn := begin(t)
	if _, err := turn.Exec(ctx, `select check_run_attempts_in_turn(array(select id from check_run_post_attempts where head_sha = 'unanswered'))`); err != nil {
		t.Fatal(err)
	}
	if free := journalText(t, store, `select count(*) from (select id from merge_window_post_attempts
		where head_sha = 'unanswered' for update skip locked) free`); free != "0" {
		t.Errorf("a call for the two attempts of a head leaves %s of their old rows unlocked", free)
	}
}

func TestAStoppedWriteHoldsUpNoOtherAttempt(t *testing.T) {
	t.Parallel()
	store, begin := bothJournals(t)
	ctx := t.Context()
	var stopped []pgx.Tx
	for _, statement := range []string{
		`insert into merge_window_post_attempts (installation, attempted_at) values ('installation:stopped', now())`,
		`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:stopped', now(), 'merge-window')`,
		`update check_run_post_attempts set received_run_id = 61, observe_after = null where ` + attemptsInTurn(`head_sha = 'unanswered' and unresolved`),
	} {
		tx := begin(t)
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
		stopped = append(stopped, tx)
	}
	for _, statement := range []string{
		`insert into merge_window_post_attempts (installation, attempted_at) values ('installation:2', now())`,
		`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:2', now(), 'merge-window')`,
		`update merge_window_post_attempts set received_run_id = 62, observe_after = null where head_sha = 'fails' and unresolved`,
		`update check_run_post_attempts set unresolved = false where ` + attemptsInTurn(`head_sha = 'fails' and unresolved`),
		`delete from merge_window_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T00:00:30Z' and not unresolved`,
		`delete from check_run_post_attempts where ` +
			attemptsInTurn(`installation in ('installation:1', 'mirrored:installation:1') and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`),
	} {
		other := begin(t)
		if _, err := other.Exec(ctx, `set local lock_timeout = '500ms'`); err != nil {
			t.Fatal(err)
		}
		if tag, err := other.Exec(ctx, statement); err != nil || tag.RowsAffected() != 1 {
			t.Errorf("%s beside three stopped writes: %d rows, %v, want one", statement, tag.RowsAffected(), err)
		}
		if err := other.Commit(ctx); err != nil {
			t.Errorf("%s: %v", statement, err)
		}
	}
	for _, tx := range stopped {
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("a stopped write that goes on: %v", err)
		}
	}
	requireJournalsEqual(t, store, "three stopped writes")
}

func TestARecoveryKeepsTheReceiptThatItWaitedFor(t *testing.T) {
	t.Parallel()
	store, begin := bothJournals(t)
	ctx := t.Context()
	receipt, recovery := begin(t), begin(t)
	if _, err := receipt.Exec(ctx, `update merge_window_post_attempts set received_run_id = 61, observe_after = null where head_sha = 'unanswered' and unresolved`); err != nil {
		t.Fatal(err)
	}
	recovered := started(func() error {
		_, err := recovery.Exec(ctx, `update check_run_post_attempts set received_run_id = 71 where `+
			attemptsInTurn(`head_sha = 'unanswered' and unresolved and received_run_id = 0`))
		return err
	})
	requireBlockedBy(t, store, receipt, recovery, recovered)
	if err := receipt.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-recovered; err != nil {
		t.Fatal(err)
	}
	if err := recovery.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if run := journalText(t, store, `select received_run_id from check_run_post_attempts where head_sha = 'unanswered'`); run != "61" {
		t.Errorf("the attempt holds the run %s, want the receipt's 61", run)
	}
	requireJournalsEqual(t, store, "a receipt and then a recovery")
}

func TestAnAttemptOfAnotherCheckChangesWithoutAnOldRow(t *testing.T) {
	t.Parallel()
	store, _ := bothJournals(t)
	execFixture(t, t.Context(), store, "an attempt of another check", `insert into check_run_post_attempts
		(installation, attempted_at, check_name, unresolved) values ('installation:1', now(), 'Merge order', true)`)
	tag, err := store.Pool.Exec(t.Context(), `update check_run_post_attempts set unresolved = false where `+attemptsInTurn(`check_name = 'Merge order' and unresolved`))
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("the other check's attempt changed in %d rows, %v, want one", tag.RowsAffected(), err)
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
