package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	orderedWindowsDocument = "97000000-0000-4000-8000-000000000001"
	laterWindowsDocument   = "97000000-0000-4000-8000-000000000002"
	holdOrderedWindow      = `select from embeddings where kind = 'document_block' and id = $1 for no key update`
	moveOrderedWindows     = `update artifacts set project_key = 'BETA' where id = $1`
)

func seedWindowsAgainstTheirKeyOrder(t *testing.T, database *Store) {
	t.Helper()
	for _, project := range []string{"ALPHA", "BETA"} {
		plant(t, database, "projects", map[string]any{"key": project})
	}
	changeRow(t, database, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1, 'ALPHA', 'windows', 'Windows', 'doc', '{"kind":"user","id":"carol"}'),
		       ($2, 'ALPHA', 'later', 'Later', 'doc', '{"kind":"user","id":"carol"}')`, orderedWindowsDocument, laterWindowsDocument)
	for _, id := range []string{orderedWindowsDocument + "#b2", laterWindowsDocument + "#b1", orderedWindowsDocument + "#b1"} {
		changeRow(t, database, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('document_block', $1, 'a window', 'hash')`, id)
	}
}

func requireWindowProjects(t *testing.T, database *Store) {
	t.Helper()
	for id, want := range map[string]string{orderedWindowsDocument + "#b1": "BETA", orderedWindowsDocument + "#b2": "BETA", laterWindowsDocument + "#b1": "ALPHA"} {
		if project, _ := projectKeyOf(t, database, "document_block", id); project != want {
			t.Errorf("the window %s is in project %q, want %s", id, project, want)
		}
	}
}

func TestAKeyMoveTakesTheWindowsOfItsDocumentInTheirKeyOrder(t *testing.T) {
	t.Parallel()
	for _, ordered := range []bool{true, false} {
		t.Run(map[bool]string{true: "with OrdersRestamp", false: "without it"}[ordered], func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database, classes := openTestStore(t), contentSQLRegistry()
			if !ordered {
				embeddings := classes["embeddings"]
				embeddings.OrdersRestamp = false
				classes["embeddings"] = embeddings
			}
			installPropagation(t, database, classes)
			seedWindowsAgainstTheirKeyOrder(t, database)

			holder, holderPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			if _, err := holder.Exec(ctx, holdOrderedWindow, orderedWindowsDocument+"#b1"); err != nil {
				t.Fatal(err)
			}
			mover, moverPID := beginRowSecurityTransaction(t, ctx, database, pgx.TxOptions{})
			// These plans read the windows as they are stored, so nothing but the lock's own order puts the first one first.
			for _, setting := range append([]string{"set local enable_indexscan = off", "set local enable_indexonlyscan = off",
				"set local enable_bitmapscan = off"}, explaintest.NestedLoopsOnly...) {
				if _, err := mover.Exec(ctx, setting); err != nil {
					t.Fatal(err)
				}
			}
			moved := startRowSecurityStatement(t, ctx, mover, moveOrderedWindows, orderedWindowsDocument)
			if err, early := awaitBlockedBy(t, database, holderPID, moverPID, moved); early {
				t.Fatalf("the key move did not wait for the held window: %v", err)
			}
			_, holderErr := holder.Exec(ctx, holdOrderedWindow, orderedWindowsDocument+"#b2")
			if holderErr == nil {
				holderErr = holder.Commit(ctx)
			} else if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			moveErr := testwait.Receive(t, "the key move after the holder ends", moved)
			if moveErr == nil {
				moveErr = mover.Commit(ctx)
			}
			if !ordered {
				if !ReadSQLState(holderErr).Is(pgerrcode.DeadlockDetected) && !ReadSQLState(moveErr).Is(pgerrcode.DeadlockDetected) {
					t.Fatalf("the two did not deadlock: the holder %v, the key move %v", holderErr, moveErr)
				}
				return
			}
			if holderErr != nil || moveErr != nil {
				t.Fatalf("the two cannot both finish: the holder %v, the key move %v", holderErr, moveErr)
			}
			requireWindowProjects(t, database)
		})
	}
}
