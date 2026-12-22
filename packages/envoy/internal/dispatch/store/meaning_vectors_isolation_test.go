package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorCopiesRequireReadCommitted(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if _, err := db.Pool.Exec(ctx, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now());
		update meaning_vectors_fill set kind='issue', id='', done=false, paused=false, requires_backup=false`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`update embeddings set model='other' where kind='issue' and id='LABL-1'`,
		`select * from meaning_vectors_fill_batch(200)`,
	} {
		tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		_, copyErr := tx.Exec(ctx, statement)
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !ReadSQLState(copyErr).Is(pgerrcode.ActiveSQLTransaction) {
			t.Fatalf("repeatable-read copy %q returned %v, want isolation error SQLSTATE %s", statement, copyErr, pgerrcode.ActiveSQLTransaction)
		}
	}
	// Controls: the same copy paths remain available at the default isolation.
	if _, err := db.Pool.Exec(ctx, `update embeddings set model='other' where kind='issue' and id='LABL-1'`); err != nil {
		t.Fatalf("read-committed embedding copy: %v", err)
	}
	if _, err := db.FillMeaningVectorsBatch(ctx, 200); err != nil {
		t.Fatalf("read-committed fill: %v", err)
	}
}

// A fixed-snapshot writer must not remove or clear a source after a fill copied it: its snapshot
// cannot see that newly committed copy. The old guard checks the writer's own source row, which
// has already gone or been cleared, and so permits the operation and leaves an orphan.
func TestMeaningVectorFixedSnapshotRemovalDuringFillIsRefused(t *testing.T) {
	t.Parallel()
	const newGuard = `if current_setting('transaction_isolation') <> 'read committed' then
    raise exception 'meaning vector copies require read committed isolation' using errcode = '` + pgerrcode.ActiveSQLTransaction + `';
  end if;`
	const oldGuard = `if current_setting('transaction_isolation') <> 'read committed' then
    if exists (
      select 1 from public.embeddings e where e.kind = p_kind and e.id = p_id
        and e.embedding is not null and e.model is not null
    ) then
      raise exception 'meaning vector copies require read committed isolation' using errcode = '` + pgerrcode.ActiveSQLTransaction + `';
    end if;
  end if;`
	for _, operation := range []struct{ name, sql string }{
		{"delete", `delete from embeddings where kind='issue' and id='LABL-1'`},
		{"clear", `update embeddings set embedding=null where kind='issue' and id='LABL-1'`},
	} {
		for _, mode := range []struct {
			name   string
			iso    pgx.TxIsoLevel
			legacy bool
		}{
			{"fixed snapshot", pgx.RepeatableRead, false},
			{"legacy guard control", pgx.RepeatableRead, true},
			{"read committed control", pgx.ReadCommitted, false},
		} {
			t.Run(operation.name+"/"+mode.name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				if mode.legacy {
					var def string
					if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text,text,text)'::regprocedure)`).Scan(&def); err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(def, newGuard) {
						t.Fatal("unconditional isolation guard missing from sync")
					}
					if _, err := db.Pool.Exec(ctx, strings.Replace(def, newGuard, oldGuard, 1)); err != nil {
						t.Fatal(err)
					}
					// Restore the per-row delete and clear triggers for the legacy control: the
					// statement-level triggers do not call meaning_vectors_sync.
					if _, err := db.Pool.Exec(ctx, `create or replace function public.meaning_vectors_embedding_delete_legacy() returns trigger
						language plpgsql as $$ begin perform public.meaning_vectors_sync(old.kind, old.id, old.project_key); return old; end; $$;
						drop trigger meaning_vectors_delete on public.embeddings;
						create trigger meaning_vectors_delete after delete on public.embeddings
						for each row when (old.embedding is not null and old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
						execute function public.meaning_vectors_embedding_delete_legacy();
						drop trigger meaning_vectors_clear on public.embeddings;
						drop trigger meaning_vectors_update on public.embeddings;
						create trigger meaning_vectors_update after update of embedding, model on public.embeddings
						for each row when (old.kind in ('issue','document_block','comment_block','message_block','ask_part'))
						execute function public.meaning_vectors_embedding_update()`); err != nil {
						t.Fatal(err)
					}
				}
				for _, sql := range []string{
					`insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
					 values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now())`,
					`truncate meaning_vectors`,
					`update meaning_vectors_fill set kind='issue',id='',done=false,paused=false,requires_backup=false`,
				} {
					if _, err := db.Pool.Exec(ctx, sql); err != nil {
						t.Fatal(err)
					}
				}
				writer, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: mode.iso})
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Rollback(context.Background())
				var writerPID int
				if err := writer.QueryRow(ctx, `select pg_backend_pid() from embeddings where kind='issue' and id='LABL-1'`).Scan(&writerPID); err != nil {
					t.Fatal(err)
				}
				fill, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer fill.Rollback(context.Background())
				var fillPID int
				if err := fill.QueryRow(ctx, `select pg_backend_pid()`).Scan(&fillPID); err != nil {
					t.Fatal(err)
				}
				var written int
				if err := fill.QueryRow(ctx, `select written from meaning_vectors_fill_batch(200)`).Scan(&written); err != nil || written != 1 {
					t.Fatalf("fill wrote %d (%v), want 1", written, err)
				}
				done := make(chan error, 1)
				go func() { _, err := writer.Exec(ctx, operation.sql); done <- err }()
				if mode.iso != pgx.RepeatableRead || mode.legacy {
					// The writer's sync waits on the fill's hold of the owner key. A fixed-snapshot
					// writer under the current triggers is refused before it takes the key, so it
					// does not wait.
					testwait.Eventually(t, "writer to wait for the fill's owner key", func() bool {
						var blocked bool
						err := db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2))`, fillPID, writerPID).Scan(&blocked)
						return err == nil && blocked
					})
				}
				if err := fill.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				writeErr := testwait.Receive(t, "writer after the fill commits", done)
				if mode.iso == pgx.RepeatableRead && !mode.legacy {
					if !ReadSQLState(writeErr).Is(pgerrcode.ActiveSQLTransaction) {
						t.Fatalf("fixed-snapshot %s returned %v, want SQLSTATE %s", operation.name, writeErr, pgerrcode.ActiveSQLTransaction)
					}
					if err := writer.Rollback(ctx); err != nil {
						t.Fatal(err)
					}
				} else {
					if writeErr != nil {
						t.Fatal(writeErr)
					}
					if err := writer.Commit(ctx); err != nil {
						t.Fatal(err)
					}
				}
				var sources, embedded, copies int
				if err := db.Pool.QueryRow(ctx, `select count(*), count(embedding),
					(select count(*) from meaning_vectors where kind='issue' and id='LABL-1')
					from embeddings where kind='issue' and id='LABL-1'`).Scan(&sources, &embedded, &copies); err != nil {
					t.Fatal(err)
				}
				wantSources, wantEmbedded, wantCopies := 1, 1, 1
				if mode.legacy || mode.iso == pgx.ReadCommitted {
					wantEmbedded = 0
					if operation.name == "delete" {
						wantSources = 0
					}
					if !mode.legacy {
						wantCopies = 0
					}
				}
				if sources != wantSources || embedded != wantEmbedded || copies != wantCopies {
					t.Fatalf("sources=%d embedded=%d copies=%d, want %d %d %d", sources, embedded, copies, wantSources, wantEmbedded, wantCopies)
				}
				t.Logf("sources=%d embedded=%d copies=%d, writer=%v", sources, embedded, copies, writeErr)
			})
		}
	}
}

// A fixed-snapshot write that removes no vector needs no copy work, so the statement-level
// triggers let it through: a delete of zero rows, a delete of a row with no vector, a text edit of
// an embedded row, and a clear of a row already without a vector. The control turns each
// trigger's early return into a no-op, and every statement is then refused with 25001.
func TestMeaningVectorFixedSnapshotWriteOfNoVectorIsAllowed(t *testing.T) {
	t.Parallel()
	const earlyReturn = "    return null;\n  end if;"
	statements := []string{
		`delete from embeddings where false`,
		`delete from embeddings where kind='issue' and id='LABL-9'`,
		`update embeddings set text_snapshot='edited' where kind='issue' and id='LABL-8'`,
		`update embeddings set embedding=null where kind='issue' and id='LABL-9'`,
	}
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "early return", true: "control without the early return"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			if _, err := db.Pool.Exec(ctx, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
				values ('issue','LABL-8','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'first',now()),
				       ('issue','LABL-9','test','v1',null,null,null,null)`); err != nil {
				t.Fatal(err)
			}
			if control {
				for _, function := range []string{"meaning_vectors_embedding_delete_stmt()", "meaning_vectors_embedding_clear_stmt()"} {
					var def string
					if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef($1::regprocedure)`, "public."+function).Scan(&def); err != nil {
						t.Fatal(err)
					}
					if !strings.Contains(def, earlyReturn) {
						t.Fatalf("%s has no early return to remove", function)
					}
					if _, err := db.Pool.Exec(ctx, strings.Replace(def, earlyReturn, "    null;\n  end if;", 1)); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, statement := range statements {
				tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				_, writeErr := tx.Exec(ctx, statement)
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatal(err)
				}
				refused := ReadSQLState(writeErr).Is(pgerrcode.ActiveSQLTransaction)
				if control && !refused {
					t.Fatalf("control: %q returned %v, want SQLSTATE %s", statement, writeErr, pgerrcode.ActiveSQLTransaction)
				}
				if !control && writeErr != nil {
					t.Fatalf("%q at repeatable read returned %v, want no error", statement, writeErr)
				}
			}
		})
	}
}
