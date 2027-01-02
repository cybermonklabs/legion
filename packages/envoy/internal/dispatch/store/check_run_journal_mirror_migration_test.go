//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"
	"time"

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

func TestAWriteOfAnAttemptWaitsForAnyOther(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	writes := map[string]string{
		"the release before's deletion": `delete from merge_window_post_attempts where id = -1`,
		"the release before's receipt":  `update merge_window_post_attempts set received_run_id = 7, observe_after = null where id = -1`,
		"this release's reservation":    `insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:3', now(), 'merge-window')`,
		"this release's observation":    `update check_run_post_attempts set unresolved = false, observe_after = now() where id = -1`,
	}
	for first, holds := range writes {
		for second, waits := range writes {
			t.Run(first+" then "+second, func(t *testing.T) {
				holder, err := store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(context.Background()) }()
				waiter, err := store.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = waiter.Rollback(context.Background()) }()
				for _, statement := range []string{holds, `set local idle_in_transaction_session_timeout = 0`} {
					if _, err := holder.Exec(ctx, statement); err != nil {
						t.Fatal(err)
					}
				}
				answered := started(func() error { _, err := waiter.Exec(ctx, waits); return err })
				requireBlockedBy(t, store, holder, waiter, answered)
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-answered; err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A build stores GitHub's answer in two statements. A stall between them ends no transaction, and
// another process at the journal's lock does not hold the answer up.
func TestTheAnswerToAPostWaitsForNoLockAndOutlastsAStall(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	for _, statement := range []string{`delete from check_run_post_attempts where id = -1`, `set local idle_in_transaction_session_timeout = 0`} {
		if _, err := holder.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	const attempt = `(select id from merge_window_post_attempts where head_sha = 'unanswered')`
	for _, answer := range []struct{ name, first, second, want string }{
		{"the release before stores a run",
			`insert into merge_window_verdicts (repo, head_sha, check_run_id, conclusion, title, summary_sha256, posted_at)
				values ('o/q', 'unanswered', 51, 'failure', 'Held', '', now())
				on conflict (repo, head_sha) do update set check_run_id = excluded.check_run_id, confirmed = excluded.confirmed`,
			`update merge_window_post_attempts set unresolved = false where id = ` + attempt, "51 true false"},
		{"this release stores a run",
			`insert into check_run_verdicts (repo, head_sha, check_name, check_run_id, conclusion, title, summary_sha256, posted_at)
				values ('o/q', 'unanswered', 'merge-window', 52, 'failure', 'Held', '', now())
				on conflict (repo, head_sha, check_name) do update set check_run_id = excluded.check_run_id, confirmed = excluded.confirmed`,
			`update check_run_post_attempts set unresolved = false where id = ` + attempt, "52 true false"},
		{"the release before stores a refusal",
			`update merge_window_post_attempts set unresolved = false where id = ` + attempt,
			`update merge_window_verdicts set confirmed = false where repo = 'o/q' and head_sha = 'unanswered'`, "52 false false"},
		{"this release stores a refusal",
			`update check_run_post_attempts set unresolved = false where id = ` + attempt,
			`update check_run_verdicts set confirmed = true where repo = 'o/q' and head_sha = 'unanswered' and check_name = 'merge-window'`, "52 true false"},
	} {
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		for _, statement := range []string{`set local lock_timeout = '500ms'`, answer.first} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %s: %v", answer.name, statement, err)
			}
		}
		testwait.Span(t, 1300*time.Millisecond, "the process has to stall for longer than the second after which the journal's lock ends a transaction")
		if _, err := tx.Exec(ctx, answer.second); err != nil {
			t.Fatalf("%s, after the stall: %v", answer.name, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: %v", answer.name, err)
		}
		if got := journalText(t, store, `select v.check_run_id || ' ' || v.confirmed || ' ' || a.unresolved from check_run_verdicts v
			join check_run_post_attempts a using (repo, head_sha, check_name) where v.head_sha = 'unanswered'`); got != answer.want {
			t.Errorf("%s: the journal holds %s, want %s", answer.name, got, answer.want)
		}
		requireJournalsEqual(t, store, answer.name)
	}
}

// A process that stops can have two connections at the journal's lock, the merge window's and the
// merge bot's. The lock is one for every installation, so the writes of all of them wait for both.
func TestAStoppedProcessHoldsUpAnotherInstallationForUnderThreeSeconds(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	for build, write := range map[string]string{
		"the release before": `insert into merge_window_post_attempts (installation, attempted_at) values ('installation:stopped', now())`,
		"this release":       `insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:stopped', now(), 'merge-window')`,
	} {
		t.Run(build, func(t *testing.T) {
			window, bot, other := begin(t), begin(t), begin(t)
			if _, err := window.Exec(ctx, write); err != nil {
				t.Fatal(err)
			}
			answered := started(func() error { _, err := bot.Exec(ctx, write); return err })
			err, early := awaitBlockedBy(t, store, BackendPID(window), BackendPID(bot), answered)
			for _, statement := range []string{
				`set local transaction_timeout = '3s'`,
				`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:2', now(), 'merge-window')`,
			} {
				if _, err := other.Exec(ctx, statement); err != nil {
					t.Fatalf("another installation's write behind the stopped process: %v", err)
				}
			}
			if err := other.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !early {
				err = <-answered
			}
			if err != nil {
				t.Fatalf("the stopped process's second write: %v", err)
			}
			for name, tx := range map[string]pgx.Tx{"window": window, "bot": bot} {
				if _, err := tx.Exec(ctx, `select 1`); !ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
					t.Errorf("the stopped %s's next statement answers %v, want its session ended with %s", name, err, pgerrcode.IdleInTransactionSessionTimeout)
				}
			}
		})
	}
	if rows := journalText(t, store, `select string_agg(installation, ', ') from check_run_post_attempts where id > 5`); rows != "installation:2, installation:2" {
		t.Errorf("the journal holds the attempts of %s, want the two of installation:2 alone", rows)
	}
	requireJournalsEqual(t, store, "two stopped processes")
}

// A receipt holds the journal's lock while it waits for its attempt's row, and a stalled confirmation
// can hold that row for longer than three seconds. The second reservation writes after the first has
// committed, as one that waits for the same installation's budget does.
func TestNoWriteWaitsThreeSecondsBehindAReceiptThatWaitsForItsRow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	for build, writes := range map[string]struct {
		receipt string
		reserve []string
	}{
		"the release before": {
			`update merge_window_post_attempts set received_run_id = 61, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from merge_window_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`delete from check_run_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`,
			},
		},
		"this release": {
			`update check_run_post_attempts set received_run_id = 62, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from check_run_post_attempts where installation in ('installation:1', 'mirrored:installation:1') and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', now(), 'merge-window')`,
			},
		},
	} {
		t.Run(build, func(t *testing.T) {
			confirmation, receipt := begin(t), begin(t)
			if _, err := confirmation.Exec(ctx, `update check_run_post_attempts set unresolved = false where head_sha = 'unanswered'`); err != nil {
				t.Fatal(err)
			}
			stored := started(func() error {
				if _, err := receipt.Exec(ctx, writes.receipt); err != nil {
					return err
				}
				return receipt.Commit(ctx)
			})
			requireBlockedBy(t, store, confirmation, receipt, stored)

			limited := func() pgx.Tx {
				tx := begin(t)
				for _, limit := range []string{`set local transaction_timeout = '3s'`, `set local lock_timeout = '4s'`} {
					if _, err := tx.Exec(ctx, limit); err != nil {
						t.Fatal(err)
					}
				}
				return tx
			}
			reserve := func(name string, tx pgx.Tx) {
				for _, statement := range writes.reserve {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %s: %v", name, statement, err)
					}
				}
				var wait string
				if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&wait); err != nil || wait != "4s" {
					t.Errorf("%s: a later statement of its transaction waits %q for a lock (%v), want the 4s that it set", name, wait, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			first, second := limited(), limited()
			reserve("a reservation behind the receipt", first)
			reserve("the next reservation of its installation", second)
			select {
			case err := <-stored:
				t.Fatalf("the receipt answered %v while the confirmation held its row, want it to wait", err)
			default:
			}

			if err := confirmation.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-stored; err != nil {
				t.Fatalf("the receipt, once its row is free: %v", err)
			}
			reserve("a reservation that gets the lock", limited())
			requireJournalsEqual(t, store, "the receipt of "+build)
		})
	}
	if got := journalText(t, store, `select received_run_id || ' ' || (select count(*) from check_run_post_attempts where id > 5)
		from check_run_post_attempts where head_sha = 'unanswered'`); got != "61 6" && got != "62 6" {
		t.Errorf("the receipt and the number of new attempts are %s, want the last receipt and 6", got)
	}
}

// A statement that locks an attempt's row in one table and then stands still, with no lock to wait for,
// has the other build's write of that attempt wait for it. If that write passed it, the two would hold
// one row each.
func TestNoWritePassesAHolderThatIsOnlySlow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execScript(t, ctx, store, "a statement that stands still between its two rows", `
		create function stand_still() returns trigger language plpgsql as $$ begin perform pg_sleep(2.5); return null; end $$;
		create trigger a_stand_still after update on check_run_post_attempts
			for each row when (pg_trigger_depth() = 0) execute function stand_still()`)
	recovery, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = recovery.Rollback(context.Background()) }()
	receipt, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = receipt.Rollback(context.Background()) }()
	write := func(tx pgx.Tx, statement string) <-chan error {
		return started(func() error {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
	}
	recovered := write(recovery, `update check_run_post_attempts set received_run_id = 71 where head_sha = 'unanswered' and unresolved and received_run_id = 0`)
	testwait.Until(t, "the recovery to hold the journal's lock", func() (string, bool) {
		held := journalText(t, store, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted`, int32(BackendPID(recovery)))
		return held, held == "1"
	})
	stored := write(receipt, `update merge_window_post_attempts set received_run_id = 71, observe_after = null where head_sha = 'unanswered' and unresolved`)
	if err := <-recovered; err != nil {
		t.Errorf("the recovery that stood still: %v", err)
	}
	if err := <-stored; err != nil {
		t.Errorf("the receipt behind it: %v", err)
	}
	requireJournalsEqual(t, store, "a recovery and a receipt of one attempt")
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

func TestControlWithoutABoundNoWriteWaitsThreeSecondsBehindAReceiptThatWaitsForItsRow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execFixture(t, ctx, store, "another form of the journal's lock", `create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
  return null;
end
$$;`)
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	for build, writes := range map[string]struct {
		receipt string
		reserve []string
	}{
		"the release before": {
			`update merge_window_post_attempts set received_run_id = 61, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from merge_window_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`delete from check_run_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`,
			},
		},
		"this release": {
			`update check_run_post_attempts set received_run_id = 62, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from check_run_post_attempts where installation in ('installation:1', 'mirrored:installation:1') and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', now(), 'merge-window')`,
			},
		},
	} {
		t.Run(build, func(t *testing.T) {
			confirmation, receipt := begin(t), begin(t)
			if _, err := confirmation.Exec(ctx, `update check_run_post_attempts set unresolved = false where head_sha = 'unanswered'`); err != nil {
				t.Fatal(err)
			}
			stored := started(func() error {
				if _, err := receipt.Exec(ctx, writes.receipt); err != nil {
					return err
				}
				return receipt.Commit(ctx)
			})
			requireBlockedBy(t, store, confirmation, receipt, stored)

			limited := func() pgx.Tx {
				tx := begin(t)
				for _, limit := range []string{`set local transaction_timeout = '3s'`, `set local lock_timeout = '4s'`} {
					if _, err := tx.Exec(ctx, limit); err != nil {
						t.Fatal(err)
					}
				}
				return tx
			}
			reserve := func(name string, tx pgx.Tx) {
				for _, statement := range writes.reserve {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %s: %v", name, statement, err)
					}
				}
				var wait string
				if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&wait); err != nil || wait != "4s" {
					t.Errorf("%s: a later statement of its transaction waits %q for a lock (%v), want the 4s that it set", name, wait, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			first, second := limited(), limited()
			reserve("a reservation behind the receipt", first)
			reserve("the next reservation of its installation", second)
			select {
			case err := <-stored:
				t.Fatalf("the receipt answered %v while the confirmation held its row, want it to wait", err)
			default:
			}

			if err := confirmation.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-stored; err != nil {
				t.Fatalf("the receipt, once its row is free: %v", err)
			}
			reserve("a reservation that gets the lock", limited())
			requireJournalsEqual(t, store, "the receipt of "+build)
		})
	}
	if got := journalText(t, store, `select received_run_id || ' ' || (select count(*) from check_run_post_attempts where id > 5)
		from check_run_post_attempts where head_sha = 'unanswered'`); got != "61 6" && got != "62 6" {
		t.Errorf("the receipt and the number of new attempts are %s, want the last receipt and 6", got)
	}
}

func TestControlWithoutABoundNoWritePassesAHolderThatIsOnlySlow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execFixture(t, ctx, store, "another form of the journal's lock", `create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
  return null;
end
$$;`)
	execScript(t, ctx, store, "a statement that stands still between its two rows", `
		create function stand_still() returns trigger language plpgsql as $$ begin perform pg_sleep(2.5); return null; end $$;
		create trigger a_stand_still after update on check_run_post_attempts
			for each row when (pg_trigger_depth() = 0) execute function stand_still()`)
	recovery, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = recovery.Rollback(context.Background()) }()
	receipt, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = receipt.Rollback(context.Background()) }()
	write := func(tx pgx.Tx, statement string) <-chan error {
		return started(func() error {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
	}
	recovered := write(recovery, `update check_run_post_attempts set received_run_id = 71 where head_sha = 'unanswered' and unresolved and received_run_id = 0`)
	testwait.Until(t, "the recovery to hold the journal's lock", func() (string, bool) {
		held := journalText(t, store, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted`, int32(BackendPID(recovery)))
		return held, held == "1"
	})
	stored := write(receipt, `update merge_window_post_attempts set received_run_id = 71, observe_after = null where head_sha = 'unanswered' and unresolved`)
	if err := <-recovered; err != nil {
		t.Errorf("the recovery that stood still: %v", err)
	}
	if err := <-stored; err != nil {
		t.Errorf("the receipt behind it: %v", err)
	}
	requireJournalsEqual(t, store, "a recovery and a receipt of one attempt")
}

func TestControlWithABoundForEachStatementNoWriteWaitsThreeSecondsBehindAReceiptThatWaitsForItsRow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execFixture(t, ctx, store, "another form of the journal's lock", `create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
declare
  limit_before text := pg_catalog.current_setting('lock_timeout');
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  begin
    perform pg_catalog.set_config('lock_timeout', greatest(10, 2000 - 1000 * extract(epoch from
      pg_catalog.clock_timestamp() - pg_catalog.statement_timestamp()))::integer::text, true);
    perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    perform pg_catalog.set_config('lock_timeout', limit_before, true);
  exception when lock_not_available then
    if not exists (select from pg_catalog.pg_locks held join pg_catalog.pg_locks waits using (pid)
      where held.locktype = 'advisory' and held.granted and not waits.granted
        and held.classid = 1128811338 and held.objid = 1380860236 and held.objsubid = 1
        and held.database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())) then
      perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    end if;
  end;
  return null;
end
$$;`)
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	for build, writes := range map[string]struct {
		receipt string
		reserve []string
	}{
		"the release before": {
			`update merge_window_post_attempts set received_run_id = 61, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from merge_window_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`delete from check_run_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`,
			},
		},
		"this release": {
			`update check_run_post_attempts set received_run_id = 62, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from check_run_post_attempts where installation in ('installation:1', 'mirrored:installation:1') and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', now(), 'merge-window')`,
			},
		},
	} {
		t.Run(build, func(t *testing.T) {
			confirmation, receipt := begin(t), begin(t)
			if _, err := confirmation.Exec(ctx, `update check_run_post_attempts set unresolved = false where head_sha = 'unanswered'`); err != nil {
				t.Fatal(err)
			}
			stored := started(func() error {
				if _, err := receipt.Exec(ctx, writes.receipt); err != nil {
					return err
				}
				return receipt.Commit(ctx)
			})
			requireBlockedBy(t, store, confirmation, receipt, stored)

			limited := func() pgx.Tx {
				tx := begin(t)
				for _, limit := range []string{`set local transaction_timeout = '3s'`, `set local lock_timeout = '4s'`} {
					if _, err := tx.Exec(ctx, limit); err != nil {
						t.Fatal(err)
					}
				}
				return tx
			}
			reserve := func(name string, tx pgx.Tx) {
				for _, statement := range writes.reserve {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %s: %v", name, statement, err)
					}
				}
				var wait string
				if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&wait); err != nil || wait != "4s" {
					t.Errorf("%s: a later statement of its transaction waits %q for a lock (%v), want the 4s that it set", name, wait, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			first, second := limited(), limited()
			reserve("a reservation behind the receipt", first)
			reserve("the next reservation of its installation", second)
			select {
			case err := <-stored:
				t.Fatalf("the receipt answered %v while the confirmation held its row, want it to wait", err)
			default:
			}

			if err := confirmation.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-stored; err != nil {
				t.Fatalf("the receipt, once its row is free: %v", err)
			}
			reserve("a reservation that gets the lock", limited())
			requireJournalsEqual(t, store, "the receipt of "+build)
		})
	}
	if got := journalText(t, store, `select received_run_id || ' ' || (select count(*) from check_run_post_attempts where id > 5)
		from check_run_post_attempts where head_sha = 'unanswered'`); got != "61 6" && got != "62 6" {
		t.Errorf("the receipt and the number of new attempts are %s, want the last receipt and 6", got)
	}
}

func TestControlWithABoundForEachStatementNoWritePassesAHolderThatIsOnlySlow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execFixture(t, ctx, store, "another form of the journal's lock", `create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
declare
  limit_before text := pg_catalog.current_setting('lock_timeout');
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  begin
    perform pg_catalog.set_config('lock_timeout', greatest(10, 2000 - 1000 * extract(epoch from
      pg_catalog.clock_timestamp() - pg_catalog.statement_timestamp()))::integer::text, true);
    perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    perform pg_catalog.set_config('lock_timeout', limit_before, true);
  exception when lock_not_available then
    if not exists (select from pg_catalog.pg_locks held join pg_catalog.pg_locks waits using (pid)
      where held.locktype = 'advisory' and held.granted and not waits.granted
        and held.classid = 1128811338 and held.objid = 1380860236 and held.objsubid = 1
        and held.database = (select oid from pg_catalog.pg_database where datname = pg_catalog.current_database())) then
      perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    end if;
  end;
  return null;
end
$$;`)
	execScript(t, ctx, store, "a statement that stands still between its two rows", `
		create function stand_still() returns trigger language plpgsql as $$ begin perform pg_sleep(2.5); return null; end $$;
		create trigger a_stand_still after update on check_run_post_attempts
			for each row when (pg_trigger_depth() = 0) execute function stand_still()`)
	recovery, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = recovery.Rollback(context.Background()) }()
	receipt, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = receipt.Rollback(context.Background()) }()
	write := func(tx pgx.Tx, statement string) <-chan error {
		return started(func() error {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
	}
	recovered := write(recovery, `update check_run_post_attempts set received_run_id = 71 where head_sha = 'unanswered' and unresolved and received_run_id = 0`)
	testwait.Until(t, "the recovery to hold the journal's lock", func() (string, bool) {
		held := journalText(t, store, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted`, int32(BackendPID(recovery)))
		return held, held == "1"
	})
	stored := write(receipt, `update merge_window_post_attempts set received_run_id = 71, observe_after = null where head_sha = 'unanswered' and unresolved`)
	if err := <-recovered; err != nil {
		t.Errorf("the recovery that stood still: %v", err)
	}
	if err := <-stored; err != nil {
		t.Errorf("the receipt behind it: %v", err)
	}
	requireJournalsEqual(t, store, "a recovery and a receipt of one attempt")
}

func TestControlPassesASlowHolderNoWriteWaitsThreeSecondsBehindAReceiptThatWaitsForItsRow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execFixture(t, ctx, store, "another form of the journal's lock", `create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
declare
  limit_before text := pg_catalog.current_setting('lock_timeout');
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  begin
    perform pg_catalog.set_config('lock_timeout', greatest(10, 2000 - 1000 * extract(epoch from
      pg_catalog.clock_timestamp() - pg_catalog.transaction_timestamp()))::integer::text, true);
    perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    perform pg_catalog.set_config('lock_timeout', limit_before, true);
  exception when lock_not_available then
    null;
  end;
  return null;
end
$$;`)
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	for build, writes := range map[string]struct {
		receipt string
		reserve []string
	}{
		"the release before": {
			`update merge_window_post_attempts set received_run_id = 61, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from merge_window_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`delete from check_run_post_attempts where installation = 'installation:1' and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into merge_window_post_attempts (installation, attempted_at) values ('installation:1', now())`,
			},
		},
		"this release": {
			`update check_run_post_attempts set received_run_id = 62, observe_after = null where head_sha = 'unanswered' and unresolved`,
			[]string{
				`delete from check_run_post_attempts where installation in ('installation:1', 'mirrored:installation:1') and attempted_at <= '2027-01-01T01:00:00Z' and not unresolved`,
				`insert into check_run_post_attempts (installation, attempted_at, check_name) values ('installation:1', now(), 'merge-window')`,
			},
		},
	} {
		t.Run(build, func(t *testing.T) {
			confirmation, receipt := begin(t), begin(t)
			if _, err := confirmation.Exec(ctx, `update check_run_post_attempts set unresolved = false where head_sha = 'unanswered'`); err != nil {
				t.Fatal(err)
			}
			stored := started(func() error {
				if _, err := receipt.Exec(ctx, writes.receipt); err != nil {
					return err
				}
				return receipt.Commit(ctx)
			})
			requireBlockedBy(t, store, confirmation, receipt, stored)

			limited := func() pgx.Tx {
				tx := begin(t)
				for _, limit := range []string{`set local transaction_timeout = '3s'`, `set local lock_timeout = '4s'`} {
					if _, err := tx.Exec(ctx, limit); err != nil {
						t.Fatal(err)
					}
				}
				return tx
			}
			reserve := func(name string, tx pgx.Tx) {
				for _, statement := range writes.reserve {
					if _, err := tx.Exec(ctx, statement); err != nil {
						t.Fatalf("%s: %s: %v", name, statement, err)
					}
				}
				var wait string
				if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&wait); err != nil || wait != "4s" {
					t.Errorf("%s: a later statement of its transaction waits %q for a lock (%v), want the 4s that it set", name, wait, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			first, second := limited(), limited()
			reserve("a reservation behind the receipt", first)
			reserve("the next reservation of its installation", second)
			select {
			case err := <-stored:
				t.Fatalf("the receipt answered %v while the confirmation held its row, want it to wait", err)
			default:
			}

			if err := confirmation.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-stored; err != nil {
				t.Fatalf("the receipt, once its row is free: %v", err)
			}
			reserve("a reservation that gets the lock", limited())
			requireJournalsEqual(t, store, "the receipt of "+build)
		})
	}
	if got := journalText(t, store, `select received_run_id || ' ' || (select count(*) from check_run_post_attempts where id > 5)
		from check_run_post_attempts where head_sha = 'unanswered'`); got != "61 6" && got != "62 6" {
		t.Errorf("the receipt and the number of new attempts are %s, want the last receipt and 6", got)
	}
}

func TestControlPassesASlowHolderNoWritePassesAHolderThatIsOnlySlow(t *testing.T) {
	t.Parallel()
	store := oldJournal(t)
	if err := store.migrate(t.Context(), migrationsThrough(t, checkRunJournalMirrorVersion)); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	execFixture(t, ctx, store, "another form of the journal's lock", `create or replace function public.check_run_journal_lock() returns trigger language plpgsql as $$
declare
  limit_before text := pg_catalog.current_setting('lock_timeout');
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  begin
    perform pg_catalog.set_config('lock_timeout', greatest(10, 2000 - 1000 * extract(epoch from
      pg_catalog.clock_timestamp() - pg_catalog.transaction_timestamp()))::integer::text, true);
    perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
    perform pg_catalog.set_config('lock_timeout', limit_before, true);
  exception when lock_not_available then
    null;
  end;
  return null;
end
$$;`)
	execScript(t, ctx, store, "a statement that stands still between its two rows", `
		create function stand_still() returns trigger language plpgsql as $$ begin perform pg_sleep(2.5); return null; end $$;
		create trigger a_stand_still after update on check_run_post_attempts
			for each row when (pg_trigger_depth() = 0) execute function stand_still()`)
	recovery, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = recovery.Rollback(context.Background()) }()
	receipt, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = receipt.Rollback(context.Background()) }()
	write := func(tx pgx.Tx, statement string) <-chan error {
		return started(func() error {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
			return tx.Commit(ctx)
		})
	}
	recovered := write(recovery, `update check_run_post_attempts set received_run_id = 71 where head_sha = 'unanswered' and unresolved and received_run_id = 0`)
	testwait.Until(t, "the recovery to hold the journal's lock", func() (string, bool) {
		held := journalText(t, store, `select count(*) from pg_locks where pid = $1 and locktype = 'advisory' and granted`, int32(BackendPID(recovery)))
		return held, held == "1"
	})
	stored := write(receipt, `update merge_window_post_attempts set received_run_id = 71, observe_after = null where head_sha = 'unanswered' and unresolved`)
	if err := <-recovered; err != nil {
		t.Errorf("the recovery that stood still: %v", err)
	}
	if err := <-stored; err != nil {
		t.Errorf("the receipt behind it: %v", err)
	}
	requireJournalsEqual(t, store, "a recovery and a receipt of one attempt")
}
