package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// Without the attach's repair, a sync planned against the old partition list
// can miss the row moved out of the default partition while it waits.
func TestMeaningVectorAttachRepairsConcurrentSourceRemoval(t *testing.T) {
	t.Parallel()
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
				exec(`insert into embeddings (kind,id,text_snapshot,content_hash,embedding,model,embedded_at)
					values ('issue','LABL-1','test','hash', ('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector, 'first', now())`)
				exec(`delete from meaning_vectors_owner_repairs`)
				if control {
					exec(`create function public.test_discard_attach_repair() returns trigger language plpgsql as $$ begin return null; end $$;
						create trigger test_discard_attach_repair before insert on public.meaning_vectors_owner_repairs
						for each row execute function public.test_discard_attach_repair()`)
				}
				gate, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(context.Background())
				var gatePID int
				if err := gate.QueryRow(ctx, `select pg_backend_pid()`).Scan(&gatePID); err != nil {
					t.Fatal(err)
				}
				if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(672253566)`); err != nil {
					t.Fatal(err)
				}
				exec(`create function public.test_pause_vector_attach() returns event_trigger language plpgsql as $$
					begin
					  if current_query() like 'alter table public.meaning_vectors attach partition %' then
					    perform set_config('lock_timeout', '0', true);
					    perform pg_advisory_xact_lock(672253566);
					  end if;
					end $$;
					create event trigger test_pause_vector_attach on ddl_command_start
					when tag in ('ALTER TABLE') execute function public.test_pause_vector_attach()`)
				attached := make(chan error, 1)
				go func() {
					attached <- db.attachMeaningVectorPartition(ctx, "LABL", "meaning_vectors_p_labl")
				}()
				testwait.Eventually(t, "real attach to reach the DDL gate after moving the row", func() bool {
					var waiting bool
					err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
						where $1::int = any(pg_blocking_pids(pid)) and `+lockwaittest.WaitingOn("advisory")+`
						  and query like 'alter table public.meaning_vectors attach partition %')`, gatePID).Scan(&waiting)
					if err != nil {
						t.Fatal(err)
					}
					return waiting
				})
				writer, err := db.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Release()
				var pid int
				if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				statement := `delete from embeddings where kind='issue' and id='LABL-1'`
				if operation == "clear" {
					statement = `update embeddings set embedding=null where kind='issue' and id='LABL-1'`
				}
				done := make(chan error, 1)
				go func() {
					_, err := writer.Exec(ctx, statement)
					done <- err
				}()
				testwait.Eventually(t, "source sync to wait on the old default partition", func() bool {
					var waiting bool
					err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid=$1 and `+lockwaittest.WaitingOn("relation")+`)
						and exists (select 1 from pg_locks where pid=$1 and not granted and relation='public.meaning_vectors_default'::regclass)`, pid).Scan(&waiting)
					if err != nil {
						t.Fatal(err)
					}
					return waiting
				})
				if err := gate.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "real attach to commit after the gate opens", attached); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "source mutation after attach commits", done); err != nil {
					t.Fatal(err)
				}
				if got := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`); got != 1 {
					t.Fatalf("racing sync left %d copies before repair, want 1", got)
				}
				wantRepairs := 1
				if control {
					wantRepairs = 0
				}
				repairRun(t, db, 10, wantRepairs)
				wantCopies := 0
				if control {
					wantCopies = 1
				}
				if got := repairCount(t, db, `select count(*) from meaning_vectors where kind='issue' and id='LABL-1'`); got != wantCopies {
					t.Fatalf("after repair copies=%d, want %d", got, wantCopies)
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
		 from (values ('LABL','issue','LABL-1','LABL-1'), ('LABL','issue','LABL-X#tail','LABL-X#tail'),
		 ('LABL','document_block','doc#one','doc'), ('LABL','document_block','doc#two','doc'),
		 ('LABL','comment_block','comment/c#one','c'), ('LABL','message_block','message/m#one','m'),
		 ('LABL','ask_part','ask/a#one','a'), ('OTHER','issue','OTHER-1','OTHER-1')) as v(p,k,i,o)`,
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
		if err := attachMeaningVectorPartitionInTx(ctx, tx, "LABL", "meaning_vectors_p_labl"); err != nil {
			tx.Rollback(context.Background())
			t.Fatal(err)
		}
		var count, matched, distinct int
		if err := tx.QueryRow(ctx, `select count(*), count(*) filter (where (kind,owner_id) in
			(('issue','LABL-1'),('issue','LABL-X#tail'),('document_block','doc'),('comment_block','comment/c'),('message_block','message/m'),('ask_part','ask/a'))),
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
			if got := repairCount(t, db, `select count(*) from meaning_vectors_default where project_key='LABL'`); got != 7 {
				t.Fatalf("rollback left %d original rows in default, want 7", got)
			}
		}
	}
	if err := db.attachMeaningVectorPartition(ctx, "LABL", "meaning_vectors_p_labl"); err != nil {
		t.Fatal(err)
	}
	if got := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); got != 6 {
		t.Fatalf("already attached partition has %d repair rows, want 6", got)
	}
	if got := repairCount(t, db, `select count(*) from meaning_vectors_default where project_key='OTHER'`); got != 1 {
		t.Fatalf("unmoved project has %d default rows, want 1", got)
	}
}
