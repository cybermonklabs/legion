import subprocess,sys,pathlib
D=pathlib.Path(sys.argv[1]); C=sys.argv[2]; S='packages/envoy/internal/dispatch/'
def get(p): return subprocess.run(['git','show',f'{C}:{p}'],capture_output=True,text=True,check=True).stdout
def put(p,s): (D/'n'/p.replace('/','@')).write_text(s)
def rep(s,o,n):
    assert s.count(o)==1,(s.count(o),o[:70]); return s.replace(o,n)
up=S+'store/migrations/20270101063133_check_run_journal_mirror.up.sql'; s=get(up)
s=rep(s,"""--     lock (check-run-journal), before it locks a row. So two transactions never wait for each other
--     here, whichever pair each of them writes first.
""","""--     lock (check-run-journal), before it locks a row. So two transactions never wait for each other
--     here, whichever pair each of them writes first. The lock is one for every installation, so
--     PostgreSQL ends a transaction that took it and then sends nothing for a second. A process that
--     stops can have two connections at the lock, the merge window's and the merge bot's, and each
--     gets its second in turn.
""")
s=rep(s,"begin\n  perform pg_catalog.pg_advisory_xact_lock(","begin\n  perform pg_catalog.set_config('idle_in_transaction_session_timeout', '1s', true);\n  perform pg_catalog.pg_advisory_xact_lock(")
put(up,s)
dn=S+'store/migrations/20270101063133_check_run_journal_mirror.down.sql'; s=get(dn)
s=rep(s,"-- The merge_window_* pair holds every value, so the copies go.\n","-- The merge_window_* pair holds every value, so the copies go. It waits for no lock: where a process\n-- still uses one of the tables, it fails and changes nothing, and you run it again.\n")
s=rep(s,"in share row exclusive mode;","in access exclusive mode nowait;")
put(dn,s)
t=S+'store/check_run_journal_mirror_migration_test.go'; s=get(t)
s=rep(s,"""				if _, err := holder.Exec(ctx, holds); err != nil {
					t.Fatal(err)
				}
""","""				for _, statement := range []string{holds, `set local idle_in_transaction_session_timeout = 0`} {
					if _, err := holder.Exec(ctx, statement); err != nil {
						t.Fatal(err)
					}
				}
""")
s=rep(s,"func TestTheCheckRunJournalDownMigrationKeepsBothBuildsRows(","""// A process that stops can have two connections at the journal's lock, the merge window's and the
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
				`set local lock_timeout = '3s'`,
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

func TestTheCheckRunJournalDownMigrationKeepsBothBuildsRows(""")
s=rep(s,'\t"github.com/jackc/pgerrcode"\n','\t"github.com/jackc/pgerrcode"\n\t"github.com/jackc/pgx/v5"\n')
put(t,s)
t=S+'mergewindow/journal_tables_test.go'; s=get(t)
s=rep(s,"""	if _, err := holder.Exec(t.Context(), `delete from check_run_verdicts where false`); err != nil {
		t.Fatal(err)
	}
""","""	if _, err := holder.Exec(t.Context(), `delete from check_run_verdicts where false`); err != nil {
		t.Fatal(err)
	}
	if err := storetest.LetSitIdle(t.Context(), holder); err != nil {
		t.Fatal(err)
	}
""")
put(t,s)
t=S+'store/advisorystore/rows.go'; s=get(t)
s=rep(s,"No transaction that holds it waits for GitHub.\"","No transaction that holds it waits for GitHub, and PostgreSQL ends one that sends nothing for a second.\"")
put(t,s)
t='packages/envoy/ARCHITECTURE.md'; s=get(t)
s=rep(s,"which the release before this one writes, under one advisory lock (`check-run-journal`).\n","which the release before this one writes, under one advisory lock (`check-run-journal`).\n  PostgreSQL ends a transaction that took that lock and then sends nothing for a second, because the writes of every installation wait for it.\n")
put(t,s)
