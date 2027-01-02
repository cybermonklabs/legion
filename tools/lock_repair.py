"""lock_repair.py <folder of files> <file with the function>: bound how long a write waits for the journal's lock."""
import sys

root, sql = sys.argv[1], open(sys.argv[2]).read()
S = root + "/packages/envoy/internal/dispatch/store/"


def edit(path, pairs):
    text = open(path).read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path}: {text.count(old)} times: {old[:90]}")
        text = text.replace(old, new)
    open(path, "w").write(text)


edit(S + "migrations/20270101063133_check_run_journal_mirror.up.sql", [
    ("""--     the merge window's and the merge bot's, and each gets its second in turn.
""", """--     the merge window's and the merge bot's, and each gets its second in turn.
--   - A holder that waits: the receipt of a post holds the lock while it waits for its attempt's row, and
--     a stalled confirmation can hold that row for longer. Two seconds after its own transaction began, a
--     write therefore passes a holder that waits for a lock. The time counts from there because a
--     reservation has several statements, and waits for the one before it at its installation's budget.
--     No write passes a holder that is only slow. It could write the same attempt, and PostgreSQL would
--     end one of the two as a deadlock. If that were the recovery of a lost post, the window would post
--     again. Such a write cannot meet a receipt that waits: the confirmation is open on the session that
--     holds the window's lease, so no other process recovers or observes an attempt of the window.
"""),
    ("""create function public.check_run_journal_lock() returns trigger language plpgsql as $$
begin
  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);
  perform pg_catalog.pg_advisory_xact_lock(4848207781444862284);
  return null;
end
$$;
""", sql),
])
edit(S + "advisorystore/families.go", [
    ("and PostgreSQL ends one that sends nothing for a second.\",",
     "and PostgreSQL ends one that sends nothing for a second. A receipt can hold it while it waits for the row of its own confirmation, so two seconds after its own transaction began a write passes a holder that waits for a lock.\","),
])
edit(root + "/packages/envoy/ARCHITECTURE.md", [
    ("""  PostgreSQL ends a transaction that took that lock and then sends nothing for a second, because the attempts of every installation wait for it.
""", """  PostgreSQL ends a transaction that took that lock and then sends nothing for a second, because the attempts of every installation wait for it.
  The lock's holder can itself wait for a row, so two seconds after its own transaction began a write goes on without the lock where the holder waits for one.
  It never passes a holder that is only slow: two writes of one attempt could then end as a deadlock, and a recovery that ends so lets the window post a failure again.
"""),
])
edit(S + "check_run_journal_mirror_migration_test.go", [
    ("""			for _, statement := range []string{
				`set local lock_timeout = '3s'`,
""", """			for _, statement := range []string{
				`set local transaction_timeout = '3s'`,
"""),
    ("""func TestTheCheckRunJournalDownMigrationKeepsBothBuildsRows(t *testing.T) {
""", """// A receipt holds the journal's lock while it waits for its attempt's row, and a stalled confirmation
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
"""),
])
