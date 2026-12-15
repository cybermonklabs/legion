package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// syncKeyLock is the writer's shared owner lock from migration 20261212052520.
const syncKeyLock = `perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || p_kind || '/' || split_part(p_id, '#', 1), 0));`

// dropSyncKeyLock removes the writer's lock from the per-row sync and the statement-level
// delete trigger, so the control can race the fill's copy without blocking on its key.
func dropSyncKeyLock(t *testing.T, db *Store) {
	t.Helper()
	ctx := testwait.Context(t)
	var definition string
	if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text, text, text)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, syncKeyLock) {
		t.Fatalf("meaning_vectors_sync does not take the key as syncKeyLock says:\n%s", definition)
	}
	if _, err := db.Pool.Exec(ctx, strings.Replace(definition, syncKeyLock, "", 1)); err != nil {
		t.Fatal(err)
	}
	// Also replace the statement-level delete trigger with one that skips the advisory lock.
	var stmtDef string
	if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_embedding_delete_stmt()'::regprocedure)`).Scan(&stmtDef); err != nil {
		t.Fatal(err)
	}
	const stmtKeyLoop = "for v_owner in"
	if !strings.Contains(stmtDef, stmtKeyLoop) {
		t.Fatal("statement trigger does not contain the key loop")
	}
	const stmtKeyEnd = "end loop;"
	loopStart := strings.Index(stmtDef, stmtKeyLoop)
	loopEnd := strings.Index(stmtDef[loopStart:], stmtKeyEnd)
	if loopEnd < 0 {
		t.Fatal("statement trigger key loop has no end")
	}
	noKeyDef := stmtDef[:loopStart] + stmtDef[loopStart+loopEnd+len(stmtKeyEnd):]
	if _, err := db.Pool.Exec(ctx, noKeyDef); err != nil {
		t.Fatal(err)
	}
}

// The fill copies a source without locking its row. It tries the owner's key exclusively;
// a writer takes the same key shared. A concurrent delete or re-embed therefore either makes
// the fill retry or waits for the copy and then corrects it. The control removes the writer's
// key lock and leaves a stale copy.
func TestMeaningVectorFillRaceLeavesNoStaleCopy(t *testing.T) {
	t.Parallel()
	const second = `('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector`
	for _, race := range []string{"delete during the fill", "re-embed before the fill"} {
		for _, control := range []bool{false, true} {
			name := race
			if control {
				name += ", control without the sync's key lock"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				for _, sql := range []string{
					`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					 values ('issue', 'LABL-1', 'test', 'v1', 'v1', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'first', now())`,
					`truncate meaning_vectors`,
					`update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`,
				} {
					if _, err := db.Pool.Exec(ctx, sql); err != nil {
						t.Fatal(err)
					}
				}
				if control {
					dropSyncKeyLock(t, db)
				}
				copies := func() (rows int, model string) {
					t.Helper()
					if err := db.Pool.QueryRow(ctx, `select count(*), coalesce(min(model), '') from meaning_vectors where kind = 'issue' and id = 'LABL-1'`).Scan(&rows, &model); err != nil {
						t.Fatal(err)
					}
					return rows, model
				}
				writer, err := db.Pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer writer.Release()
				var writerPID int
				if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&writerPID); err != nil {
					t.Fatal(err)
				}

				if race == "delete during the fill" {
					fill, err := db.Pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer fill.Rollback(context.Background())
					var written int64
					if err := fill.QueryRow(ctx, `select written from meaning_vectors_fill_batch(200)`).Scan(&written); err != nil || written != 1 {
						t.Fatalf("the fill's batch wrote %d (%v), want LABL-1's copy", written, err)
					}
					deleted := make(chan error, 1)
					go func() {
						_, err := writer.Exec(context.Background(), `delete from embeddings where kind = 'issue' and id = 'LABL-1'`)
						deleted <- err
					}()
					if control {
						if err := testwait.Receive(t, "the delete beside the uncommitted copy", deleted); err != nil {
							t.Fatal(err)
						}
					} else {
						testwait.Eventually(t, "the delete's sync to wait for the fill's hold of LABL-1", func() bool {
							var waiting bool
							if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`, writerPID).Scan(&waiting); err != nil {
								t.Fatal(err)
							}
							return waiting
						})
					}
					if err := fill.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if !control {
						if err := testwait.Receive(t, "the delete once the fill committed", deleted); err != nil {
							t.Fatal(err)
						}
					}
					rows, _ := copies()
					if want := map[bool]int{false: 0, true: 1}[control]; rows != want {
						t.Fatalf("control=%t: the deleted source keeps %d copies, want %d", control, rows, want)
					}
					return
				}

				reembed, err := writer.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer reembed.Rollback(context.Background())
				if _, err := reembed.Exec(ctx, `update embeddings set embedding = `+second+`, model = 'second' where kind = 'issue' and id = 'LABL-1'`); err != nil {
					t.Fatal(err)
				}
				if control {
					filled := make(chan error, 1)
					go func() {
						_, err := db.FillMeaningVectorsBatch(context.Background())
						filled <- err
					}()
					testwait.Eventually(t, "the fill to wait for the re-embed's uncommitted copy", func() bool {
						var waiting bool
						if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
							where datname = current_database() and query like '%meaning_vectors_fill_batch%'
							  and pid <> pg_backend_pid() and `+lockwaittest.WaitingOn("transactionid")+`)`).Scan(&waiting); err != nil {
							t.Fatal(err)
						}
						return waiting
					})
					if err := reembed.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "the fill once the re-embed committed", filled); err != nil {
						t.Fatal(err)
					}
					if rows, model := copies(); rows != 1 || model != "first" {
						t.Fatalf("control: the copy is %d row(s) of model %q, want the fill's stale copy of model first", rows, model)
					}
					return
				}
				_, err = db.FillMeaningVectorsBatch(ctx)
				var pgErr *pgconn.PgError
				if !errors.Is(err, ErrMeaningVectorsFillPaused) || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
					t.Fatalf("a batch over a key the re-embed holds returned %v, want the retry sentinel with 55P03 at once", err)
				}
				if err := reembed.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := db.FillMeaningVectorsBatch(ctx); err != nil {
					t.Fatal(err)
				}
				var current bool
				if err := db.Pool.QueryRow(ctx, `select model = 'second' and embedding = `+second+`::public.halfvec(1536)
					from meaning_vectors where kind = 'issue' and id = 'LABL-1'`).Scan(&current); err != nil || !current {
					t.Fatalf("after the re-embed and the fill the copy is current=%t (%v), want the second vector", current, err)
				}
			})
		}
	}
}

// The fill reads its source rows without marking them, so the pages of embeddings a freezing
// vacuum left all-frozen stay all-frozen and no tuple carries a lock: the next vacuum has none of
// them to read again. The control locks the same rows FOR SHARE, as the fill once did, and the
// pages lose their all-frozen bit.
func TestMeaningVectorFillLeavesEmbeddingsFrozen(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	// The seed commits with synchronous_commit on: under CI's off, a vacuum right after an
	// asynchronous commit may not set the hint bits of its tuples, and leaves their pages
	// unmarked, which would leave this test nothing to keep.
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		for _, sql := range []string{
			`set local synchronous_commit = on`,
			`insert into issues (key, project_key, number, title, created_by, rank)
			 select 'LABL-' || g, 'LABL', g, 'Frozen issue ' || g, '{"kind":"user","id":"alice"}', lpad(g::text, 8, '0')
			   from generate_series(2, 801) g`,
			`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
			 model = 'test', embedded_hash = content_hash, embedded_at = now() where kind = 'issue'`,
			`truncate meaning_vectors`,
			`update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false`,
		} {
			if _, err := tx.Exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`create extension if not exists pg_visibility`, `vacuum (freeze) embeddings`} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	// frozen reads the pages of embeddings that hold the fill's source rows, how many of them the
	// visibility map marks all-frozen, and how many tuples carry a lock.
	frozen := func() (pages, frozenPages, marked int64) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `with source as (
				select distinct (ctid::text::point)[0]::bigint as blkno from embeddings where kind = 'issue')
			select (select count(*) from source),
			       (select count(*) from pg_visibility_map('public.embeddings') v join source s using (blkno) where v.all_frozen),
			       (select count(*) from embeddings where xmax::text <> '0')`).Scan(&pages, &frozenPages, &marked); err != nil {
			t.Fatal(err)
		}
		return pages, frozenPages, marked
	}
	pages, beforeFrozen, beforeMarked := frozen()
	if pages == 0 || beforeFrozen != pages || beforeMarked != 0 {
		t.Fatalf("after the freezing vacuum %d of the %d pages holding the source rows are all-frozen and %d tuples are marked, want all and none", beforeFrozen, pages, beforeMarked)
	}
	var written int64
	for {
		batch, err := db.FillMeaningVectorsBatch(ctx)
		if err != nil {
			t.Fatal(err)
		}
		written += batch.Written
		if batch.Done {
			break
		}
	}
	if written != 800 {
		t.Fatalf("the fill wrote %d copies, want 800", written)
	}
	if _, afterFrozen, marked := frozen(); afterFrozen != pages || marked != 0 {
		t.Fatalf("after the fill %d of the %d source pages are all-frozen and %d tuples are marked, want all and none", afterFrozen, pages, marked)
	}
	t.Logf("the fill wrote %d copies and left all %d pages holding their sources all-frozen", written, pages)

	// Control: a share lock of the same rows, the old fill's, clears the bits it was to keep.
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select 1 from embeddings where kind = 'issue' for share`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, controlFrozen, marked := frozen()
	if controlFrozen != 0 || marked != 800 {
		t.Fatalf("control: after FOR SHARE %d of the %d source pages are all-frozen and %d tuples are marked, want none and 800", controlFrozen, pages, marked)
	}
	t.Logf("control: FOR SHARE of the same rows left %d of the %d source pages all-frozen and marked %d tuples", controlFrozen, pages, marked)
}
