package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// liftMeaningVectorAttachBounds lifts the attach's bounds to a minute for the length of the test,
// past the time the test holds an attach at its gate (gateMeaningVectorAttach). A test that calls
// it is not parallel, so no other test's attach runs under the lifted bounds.
func liftMeaningVectorAttachBounds(t *testing.T) {
	t.Helper()
	setMeaningVectorAttachBounds(t, time.Minute, time.Minute, time.Minute)
}

// setMeaningVectorAttachBounds sets the attach's statement and transaction bounds for the length
// of the test.
func setMeaningVectorAttachBounds(t *testing.T, step, move, transaction time.Duration) {
	t.Helper()
	was := [3]time.Duration{meaningVectorsAttachStepBound, meaningVectorsAttachMoveBound, meaningVectorsAttachTransactionBound}
	t.Cleanup(func() {
		meaningVectorsAttachStepBound, meaningVectorsAttachMoveBound, meaningVectorsAttachTransactionBound = was[0], was[1], was[2]
	})
	meaningVectorsAttachStepBound, meaningVectorsAttachMoveBound, meaningVectorsAttachTransactionBound = step, move, transaction
}

// gateMeaningVectorAttach makes db's next ATTACH PARTITION of meaning_vectors wait, inside the
// attach's transaction and after its move, until open is called: an event trigger takes an
// advisory lock a gate transaction holds. waitAtGate returns once an attach waits there.
func gateMeaningVectorAttach(t *testing.T, db *Store) (waitAtGate, open func()) {
	t.Helper()
	ctx := testwait.Context(t)
	gate, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { gate.Rollback(context.Background()) })
	var gatePID int
	if err := gate.QueryRow(ctx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(672253566)`); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "gate the attach", `create function public.test_pause_vector_attach() returns event_trigger language plpgsql as $$
		begin
		  if current_query() like 'alter table public.meaning_vectors attach partition %' then
		    perform set_config('lock_timeout', '0', true);
		    perform pg_advisory_xact_lock(672253566);
		  end if;
		end $$;
		create event trigger test_pause_vector_attach on ddl_command_start
		when tag in ('ALTER TABLE') execute function public.test_pause_vector_attach()`)
	waitAtGate = func() {
		testwait.Eventually(t, "the attach to reach the gate after its move", func() bool {
			var waiting bool
			err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
				where $1::int = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`
				  and query like 'alter table public.meaning_vectors attach partition %')`, gatePID).Scan(&waiting)
			if err != nil {
				t.Fatal(err)
			}
			return waiting
		})
	}
	open = func() {
		if err := gate.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return waitAtGate, open
}

// A source removal never waits for an attach: its copy can sit in the default partition only where
// a release before 20261216010614 wrote it, and the removal names no partition of a project without
// one. While an attach holds the default partition, a delete or a clear of such a source lands at
// once and leaves the copy, which the attach moves into the new partition: the owner repair the
// attach queues for each owner it moved removes it. The control discards the attach's repair, and
// the moved copy stays.
func TestMeaningVectorAttachRepairsConcurrentSourceRemoval(t *testing.T) {
	// Not parallel: it lifts the attach's bounds (liftMeaningVectorAttachBounds) while its gate
	// holds the attach; its subtests run in parallel with one another.
	liftMeaningVectorAttachBounds(t)
	for _, operation := range []string{"delete", "clear"} {
		for _, control := range []bool{false, true} {
			name := operation
			if control {
				name += "/without attach repair insertion"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				exec := func(sql string) {
					t.Helper()
					if _, err := db.Pool.Exec(ctx, sql); err != nil {
						t.Fatal(err)
					}
				}
				exec(`insert into projects (key, name, default_assignee) values ('MVRM', 'Removal', 'alice@d.example')`)
				exec(`insert into issues (key, project_key, number, title, created_by, rank)
					values ('MVRM-1', 'MVRM', 1, 'A source removed during an attach', '{"kind":"user","id":"alice"}', '00000001')`)
				exec(`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,
					model = 'first', embedded_at = now() where kind = 'issue' and id = 'MVRM-1'`)
				exec(`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
					values ('MVRM', 'issue', 'MVRM-1', 'MVRM-1', 'user', 'first', ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536))`)
				exec(`delete from meaning_vectors_owner_repairs`)
				if control {
					exec(`create function public.test_discard_attach_repair() returns trigger language plpgsql as $$ begin return null; end $$;
						create trigger test_discard_attach_repair before insert on public.meaning_vectors_owner_repairs
						for each row execute function public.test_discard_attach_repair()`)
				}
				waitAtGate, open := gateMeaningVectorAttach(t, db)
				attached := make(chan error, 1)
				go func() {
					attached <- db.attachMeaningVectorPartition(ctx, "MVRM", "meaning_vectors_p_mvrm")
				}()
				waitAtGate()
				statement := `delete from embeddings where kind = 'issue' and id = 'MVRM-1'`
				if operation == "clear" {
					statement = `update embeddings set embedding = null where kind = 'issue' and id = 'MVRM-1'`
				}
				removed := make(chan error, 1)
				go func() {
					_, err := db.Pool.Exec(ctx, statement)
					removed <- err
				}()
				select {
				case err := <-removed:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("the removal waited for the attach, want it to land while the attach holds the default partition")
				}
				open()
				if err := testwait.Receive(t, "the attach to commit once the gate opens", attached); err != nil {
					t.Fatal(err)
				}
				if got := repairCount(t, db, `select count(*) from meaning_vectors_p_mvrm where kind = 'issue' and id = 'MVRM-1'`); got != 1 {
					t.Fatalf("the attach moved %d copies of the removed source, want its one", got)
				}
				wantRepairs, wantCopies := 1, 0
				if control {
					wantRepairs, wantCopies = 0, 1
				}
				repairRun(t, db, 10, wantRepairs)
				if got := repairCount(t, db, `select count(*) from meaning_vectors where kind = 'issue' and id = 'MVRM-1'`); got != wantCopies {
					t.Fatalf("after the repair the removed source has %d copies, want %d", got, wantCopies)
				}
			})
		}
	}
}

// Distinct repair keys come from the rows actually moved, not from owner_id,
// which lacks the comment/message/ask prefix used by the repair function.
func TestMeaningVectorAttachQueuesDistinctMovedOwnersAndRollsBack(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for _, sql := range []string{
		`delete from meaning_vectors_owner_repairs`,
		`insert into meaning_vectors (project_key,kind,id,owner_id,model,embedding)
		 select p,k,i,o,'test', ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::halfvec(1536)
		 from (values ('LABQ','issue','LABQ-1','LABQ-1'), ('LABQ','issue','LABQ-X#tail','LABQ-X#tail'),
		 ('LABQ','document_block','doc#one','doc'), ('LABQ','document_block','doc#two','doc'),
		 ('LABQ','comment_block','comment/c#one','c'), ('LABQ','message_block','message/m#one','m'),
		 ('LABQ','ask_part','ask/a#one','a'), ('OTHER','issue','OTHER-1','OTHER-1')) as v(p,k,i,o)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, commit := range []bool{false, true} {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		moved, err := attachMeaningVectorPartitionInTx(ctx, tx, "LABQ", "meaning_vectors_p_labq")
		if err != nil || moved != 7 {
			tx.Rollback(context.Background())
			t.Fatalf("the attach moved %d rows, %v; want the 7 of LABQ", moved, err)
		}
		var count, matched, distinct int
		if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where (kind,owner_id) in
			(('issue','LABQ-1'),('issue','LABQ-X#tail'),('document_block','doc'),('comment_block','comment/c'),('message_block','message/m'),('ask_part','ask/a'))),
			count(distinct (kind,owner_id)) from meaning_vectors_owner_repairs`).Scan(&count, &matched, &distinct); err != nil || count != 6 || matched != 6 || distinct != 6 {
			tx.Rollback(context.Background())
			t.Fatalf("attach queued %d rows, %d expected keys, %d distinct, error %v", count, matched, distinct, err)
		}
		if commit {
			err = tx.Commit(ctx)
		} else {
			err = tx.Rollback(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if commit {
			want = 6
		}
		if got := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); got != want {
			t.Fatalf("commit=%t: %d queued repairs, want %d", commit, got, want)
		}
		if !commit {
			if got := repairCount(t, db, `select count(*) from meaning_vectors_default where project_key='LABQ'`); got != 7 {
				t.Fatalf("rollback left %d original rows in default, want 7", got)
			}
		}
	}
	if err := db.attachMeaningVectorPartition(ctx, "LABQ", "meaning_vectors_p_labq"); err != nil {
		t.Fatal(err)
	}
	if got := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); got != 6 {
		t.Fatalf("already attached partition has %d repair rows, want 6", got)
	}
	if got := repairCount(t, db, `select count(*) from meaning_vectors_default where project_key='OTHER'`); got != 1 {
		t.Fatalf("unmoved project has %d default rows, want 1", got)
	}
}
