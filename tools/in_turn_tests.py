"""in_turn_tests.py <folder>: the store's tests of the order in which two builds write one attempt."""
import sys
path = sys.argv[1] + "/packages/envoy/internal/dispatch/store/check_run_journal_mirror_migration_test.go"
text = open(path).read()
a = text.index("func TestAWriteOfAnAttemptWaitsForAnyOther(")
b = text.index("func TestTheCheckRunJournalDownMigrationKeepsBothBuildsRows(")
tail = text[a:b].rstrip()
keep = ""
if not tail.endswith("}"):
    keep = tail[tail.rindex("\n}\n") + 3:].lstrip("\n") + "\n"
new = """func bothJournals(t *testing.T) (*Store, func(*testing.T) pgx.Tx) {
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

"""
open(path, "w").write(text[:a] + new + keep + text[b:])
