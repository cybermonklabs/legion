package store

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A store that waits for the owner's key reads the owner's project only once it has the key, so a move that commits
// meanwhile takes the vector along. The control does not take the key.
func TestMeaningVectorMoveBeforeReembedKeepsLatestVector(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "store behind the key", true: "control without the key"}[control], func(t *testing.T) {
			t.Parallel()
			db := openProjectMoveTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "make the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			execFixture(t, ctx, db, "embed the issue", `insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('issue', 'LABL-1', 'test', 'v1', 'v1', `+readableCopiesVector+`, 'first', now())`)
			execFixture(t, ctx, db, "queue the new text", `insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('issue', 'LABL-1', 'changed', 'v2')
				on conflict (kind, id) do update set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash`)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if control {
				var definition string
				if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.embeddings_store(text[],text[],text[],text)'::regprocedure)`).Scan(&definition); err != nil {
					t.Fatal(err)
				}
				const key = `pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || o.owner, 0))`
				if strings.Count(definition, key) != 1 {
					t.Fatalf("embeddings_store does not hold %q once:\n%s", key, definition)
				}
				execFixture(t, ctx, db, "take the key away", strings.Replace(definition, key, "o.owner", 1))
			}
			repair, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer repair.Rollback(context.Background())
			if _, err := repair.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('meaning_vectors:issue/LABL-1', 0))`); err != nil {
				t.Fatal(err)
			}
			move, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer move.Rollback(context.Background())
			if _, err := move.Exec(ctx, `update issues set project_key = 'MVTO' where key = 'LABL-1'`); err != nil {
				t.Fatal(err)
			}
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			stored := make(chan error, 1)
			go func() {
				_, err := writer.Exec(ctx, `select from embeddings_store(array['issue'], array['LABL-1'], array['[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']'], 'second')`)
				stored <- err
			}()
			if control {
				if err := testwait.Receive(t, "the store without the key", stored); err != nil {
					t.Fatal(err)
				}
			} else if err, early := awaitBlockedBy(t, db, BackendPID(repair), BackendPID(writer), stored); early {
				t.Fatalf("the store ended with %v before it waited for the key", err)
			}
			if err := move.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := repair.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !control {
				if err := testwait.Receive(t, "the store once it has the key", stored); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			want := map[bool]string{false: "LABL first 0.01; MVTO second 0.02", true: "LABL second 0.02"}[control]
			requireSwitchText(t, db.Pool, "the vectors after the store", want, vectorsThatStand, "issue", "LABL-1")
			repairRun(t, db, 20, 1)
			requireSwitchText(t, db.Pool, "the vectors after the repair", "MVTO second 0.02", vectorsThatStand, "issue", "LABL-1")
		})
	}
}
