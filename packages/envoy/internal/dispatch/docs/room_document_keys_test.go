package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestARoomsAppendAndTheFirstKeysOfItsDocumentBothEnd covers the one change of keys that a document with a room has. Its
// project is fixed, so only the key fill changes them, from none to the first ones. That transaction holds the document's
// row, which the append must share, and it ends by itself at half of deadlock_timeout.
func TestARoomsAppendAndTheFirstKeysOfItsDocumentBothEnd(t *testing.T) {
	t.Parallel()
	// An update of the key column makes the stamp write the row's keys, and the propagation then holds the row.
	const giveKeys = `update artifacts set subject_project = null where id = $1`
	for _, order := range []struct {
		name        string
		appendFirst bool
	}{
		{"the propagation first", false},
		{"the append first", true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			database, service, id := lockOrderDocument(t)
			ctx := testwait.Context(t)
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, giveKeys, id)
				return err
			}); err != nil {
				t.Fatalf("take the document's keys away: %v", err)
			}
			begin := func() pgx.Tx {
				t.Helper()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
				return tx
			}
			doc := crdt.New()
			doc.GetXmlFragment(fragmentName)
			update := crdt.EncodeStateAsUpdateV1(doc, nil)

			holder, waited := begin(), make(chan error, 1)
			if order.appendFirst {
				if _, err := service.persistence.AppendUpdateTx(ctx, holder, id, update, true); err != nil {
					t.Fatalf("append to the room: %v", err)
				}
				filling := begin()
				backend := filling.Conn().PgConn().PID()
				go func() {
					_, err := filling.Exec(ctx, giveKeys, id)
					waited <- errors.Join(err, filling.Commit(ctx))
				}()
				if err, early := storetest.WaitForQueuedBehind(t, holder, backend, waited); early {
					t.Fatalf("the propagation returned (%v) while the append held the document", err)
				}
			} else {
				if _, err := holder.Exec(ctx, giveKeys, id); err != nil {
					t.Fatalf("give the document its first keys: %v", err)
				}
				go func() {
					_, err := service.persistence.(*PgVersioned).AppendUpdatesWithCredit(ctx, id, []BrowserUpdate{{Update: update, ContentChanged: true}})
					waited <- err
				}()
				waitForLockWait(t, ctx, database, "%insert into doc_updates%", waited)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("end the transaction that holds the document: %v", err)
			}
			if err := testwait.Receive(t, "the waiting write to end after the one that held the document", waited); err != nil {
				t.Fatalf("the waiting write: %v", err)
			}
			var project string
			var appended bool
			if err := database.Pool.QueryRow(ctx, `select coalesce(subject_project, ''), exists (select from doc_updates where artifact_id = held.id)
				from artifacts held where id = $1`, id).Scan(&project, &appended); err != nil {
				t.Fatal(err)
			}
			if project != "DOC" || !appended {
				t.Errorf("the document belongs to %q and its append is stored: %t, want DOC and true", project, appended)
			}
		})
	}
}
