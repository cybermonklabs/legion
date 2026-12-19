package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A transaction embeds a new window before it updates another window which a
// concurrent embed commit already locked. Shared writer keys avoid deadlock;
// the exclusive-key control reproduces SQLSTATE 40P01.
func TestMeaningVectorWindowRewriteAndEmbedDoNotDeadlock(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "shared writers", true: "exclusive writer control"}[control], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			const doc = "22222222-2222-4222-8222-222222222222"
			if control {
				var def string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text,text,text)'::regprocedure)`).Scan(&def); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(def, syncKeyLock) {
					t.Fatal("sync lock statement missing")
				}
				exclusive := strings.Replace(syncKeyLock, "pg_advisory_xact_lock_shared", "pg_advisory_xact_lock", 1)
				if _, err := db.Pool.Exec(ctx, strings.Replace(def, syncKeyLock, exclusive, 1)); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Pool.Exec(ctx, `insert into artifacts (id,project_key,slug,name,kind,created_by) values ($1::uuid,'LABL','doc','doc','doc','{"kind":"user","id":"alice"}')`, doc); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Pool.Exec(ctx, `insert into embeddings (kind,id,text_snapshot,content_hash) values ('document_block',$1 || '#b2','two','h2')`, doc); err != nil {
				t.Fatal(err)
			}
			embed, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer embed.Rollback(context.Background())
			rewrite, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer rewrite.Rollback(context.Background())
			var embedPID, rewritePID int
			if err := embed.QueryRow(ctx, `select pg_backend_pid()`).Scan(&embedPID); err != nil {
				t.Fatal(err)
			}
			if err := rewrite.QueryRow(ctx, `select pg_backend_pid()`).Scan(&rewritePID); err != nil {
				t.Fatal(err)
			}
			if _, err := embed.Exec(ctx, `select 1 from embeddings where kind='document_block' and id=$1 || '#b2' for update`, doc); err != nil {
				t.Fatal(err)
			}
			if _, err := rewrite.Exec(ctx, `select embeddings_enqueue_window('document_block',$1 || '#b3','three',array[]::text[])`, doc); err != nil {
				t.Fatal(err)
			}
			if _, err := rewrite.Exec(ctx, `update embeddings set embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector, model='test' where kind='document_block' and id=$1 || '#b3'`, doc); err != nil {
				t.Fatal(err)
			}
			committed := make(chan error, 1)
			go func() {
				_, err := embed.Exec(ctx, `update embeddings set embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector, model='test', embedded_hash=content_hash where kind='document_block' and id=$1 || '#b2'`, doc)
				committed <- err
			}()
			if control {
				testwait.Eventually(t, "the embed trigger to wait for the rewrite's owner lock", func() bool {
					var waiting bool
					err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_locks where pid=$1 and locktype='advisory' and not granted)`, embedPID).Scan(&waiting)
					return err == nil && waiting
				})
				_, rewriteErr := rewrite.Exec(ctx, `select embeddings_enqueue_window('document_block',$1 || '#b2','two edited',array[]::text[])`, doc)
				if rewriteErr != nil {
					_ = rewrite.Rollback(context.Background())
				}
				embedErr := testwait.Receive(t, "the deadlock victim", committed)
				var pgErr *pgconn.PgError
				deadlock := errors.As(rewriteErr, &pgErr) && pgErr.Code == "40P01"
				pgErr = nil
				deadlock = deadlock || errors.As(embedErr, &pgErr) && pgErr.Code == "40P01"
				if !deadlock {
					t.Fatalf("control: rewrite=%v embed=%v; want deadlock 40P01", rewriteErr, embedErr)
				}
				t.Logf("exclusive writer control: rewrite=%v; embed=%v", rewriteErr, embedErr)
				return
			}
			testwait.Until(t, "the embed update to finish beside another writer", func() (string, bool) {
				select {
				case err := <-committed:
					if err != nil {
						t.Fatalf("embed update behind another writer: %v", err)
					}
					return "finished", true
				default:
				}
				// An embedding's update takes one advisory lock, its document's owner key, so a wait on
				// an advisory lock is the wait on the rewrite's owner key that shared writer keys rule out.
				var waiting bool
				if err := db.Pool.QueryRow(ctx, `select exists(select 1 from pg_locks where pid=$1 and locktype='advisory' and not granted)`, embedPID).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					_ = rewrite.Rollback(context.Background())
					<-committed
					t.Fatal("embed update waited on another writer's owner key")
				}
				return "running, waiting on no advisory lock", false
			})
			rewritten := make(chan error, 1)
			go func() {
				_, err := rewrite.Exec(ctx, `select embeddings_enqueue_window('document_block',$1 || '#b2','two edited',array[]::text[])`, doc)
				rewritten <- err
			}()
			testwait.Eventually(t, "the rewrite to wait on the embedding row", func() bool {
				var blocked bool
				err := db.Pool.QueryRow(ctx, `select $1::int = any(pg_blocking_pids($2))`, embedPID, rewritePID).Scan(&blocked)
				return err == nil && blocked
			})
			if err := embed.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the window rewrite after the embed commit", rewritten); err != nil {
				t.Fatal(err)
			}
			if err := rewrite.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			var text, model string
			if err := db.Pool.QueryRow(ctx, `select text_snapshot,model from embeddings where kind='document_block' and id=$1 || '#b2'`, doc).Scan(&text, &model); err != nil {
				t.Fatal(err)
			}
			if text != "two edited" || model != "test" {
				t.Fatalf("rewritten source: text=%q model=%q", text, model)
			}
		})
	}
}
