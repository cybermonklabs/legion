package docs

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func lockOrderServiceFor(t *testing.T, database *store.Store) *Service {
	t.Helper()
	service := New(Deps{Store: database, Settle: time.Hour})
	stop := testwait.Context(t)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, stop, service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return service
}

func lockOrderService(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	id := createDocument(t, database, "")
	return database, lockOrderServiceFor(t, database), id
}

func waitForLockWait(t *testing.T, ctx context.Context, database *store.Store, like string, returned <-chan error) {
	t.Helper()
	read := context.WithoutCancel(ctx)
	testwait.Until(t, "a statement matching "+like+" to wait on a lock", func() (int, bool) {
		select {
		case err := <-returned:
			t.Fatalf("the operation returned (%v) before any statement matching %s waited on a lock", err, like)
		default:
		}
		waiting := lockWaits(t, read, database, like)
		return waiting, waiting > 0
	})
}

func lockWaits(t *testing.T, ctx context.Context, database *store.Store, like string) int {
	t.Helper()
	waiting, err := storetest.CountLockWaits(ctx, database, like)
	if err != nil {
		t.Fatal(err)
	}
	return waiting
}

func TestConditionalEditDoesNotInvertTheRoomLockOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderService(t)
	seedServiceText(t, service, id, "first\n\nsecond")
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}

	_, token, err := service.TextWithToken(ctx, id)
	if err != nil {
		t.Fatalf("read token: %v", err)
	}

	txOne, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin first transaction: %v", err)
	}
	defer txOne.Rollback(context.Background())
	joinedOne, ledgerOne := service.Join(ctx, txOne)
	defer ledgerOne.Discard()
	if _, err := service.ApplyOps(joinedOne, id, []model.EditOp{{
		Op: "replace", Find: "first", With: "FIRST",
	}}, alice, &model.EditPrecondition{Document: token}); err != nil {
		t.Fatalf("first conditional edit: %v", err)
	}

	txTwo, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin second transaction: %v", err)
	}
	defer txTwo.Rollback(context.Background())
	secondBackend := txTwo.Conn().PgConn().PID()
	secondDone := make(chan error, 1)
	go func() {
		joinedTwo, ledgerTwo := service.Join(ctx, txTwo)
		_, err := service.ApplyOps(joinedTwo, id, []model.EditOp{{
			Op: "replace", Find: "second", With: "SECOND",
		}}, bob, &model.EditPrecondition{Document: token})
		ledgerTwo.Discard()
		secondDone <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, txOne, secondBackend, secondDone); early {
		t.Fatalf("the second edit returned (%v) before it queued behind the first transaction's owner lock", err)
	}

	snapshotDone := make(chan error, 1)
	go func() {
		_, err := service.SnapshotVersion(joinedOne, id, alice)
		snapshotDone <- err
	}()

	var snapshotErr error
	testwait.Until(t, "the snapshot to return while the second edit waits (a snapshot that never returns is the lock-order inversion: a conditional edit holding the document mutex while it waits for the advisory lock another writer holds)", func() (string, bool) {
		select {
		case snapshotErr = <-snapshotDone:
			return "the snapshot returned", true
		case err := <-secondDone:
			t.Fatalf("second edit returned before first transaction released its lock: %v", err)
		default:
		}
		return "the snapshot has not returned, and the second edit still waits", false
	})
	if snapshotErr != nil {
		t.Fatalf("snapshot while second edit waits: %v", snapshotErr)
	}

	if err := txOne.Rollback(ctx); err != nil {
		t.Fatalf("roll back the first transaction: %v", err)
	}
	ledgerOne.Discard()
	if err := testwait.Receive(t, "the second edit to return once the first transaction ended", secondDone); err != nil {
		t.Fatalf("second edit once the first transaction ended: %v", err)
	}
}

func ownerLockedTransaction(t *testing.T, ctx context.Context, database *store.Store, id string) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the owner-locked transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, _, err := lockArtifactOwner(ctx, tx, id); err != nil {
		t.Fatalf("lock the document owner: %v", err)
	}
	if _, err := tx.Exec(ctx, `
		select last_seq from artifacts where id = $1 and issue_key is null for no key update
	`, id); err != nil {
		t.Fatalf("hold the document owner's row: %v", err)
	}
	return tx
}

func lockOrderDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	id := createProjectDocument(t, database, "first")
	return database, lockOrderServiceFor(t, database), id
}

func awaitUnblocked(t *testing.T, subject string, op func(ctx context.Context) error) {
	t.Helper()
	ctx := t.Context()
	var err error
	testwait.Returns(t, subject+" to return while the document's owner lock and row are held (a writer the owner lock blocks never returns: a lock-order inversion)", func() { err = op(ctx) })
	if err != nil {
		t.Fatalf("run %s while the owner's lock and row are held: %v", subject, err)
	}
}

func TestDurableAppendIsNotBlockedByTheOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderDocument(t)
	settling := ownerLockedTransaction(t, ctx, database, id)

	appending, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the appending transaction: %v", err)
	}
	defer appending.Rollback(context.Background())
	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	awaitUnblocked(t, "a durable append", func(ctx context.Context) error {
		_, err := service.persistence.AppendUpdateTx(
			ctx, appending, id, crdt.EncodeStateAsUpdateV1(doc, nil), true,
		)
		return err
	})
	if err := appending.Commit(context.Background()); err != nil {
		t.Fatalf("commit the append: %v", err)
	}
	if err := lockDocumentRoom(ctx, settling, id); err != nil {
		t.Fatalf("take the room lock behind the append: %v", err)
	}
}

func TestSnapshotIsNotBlockedByTheOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderDocument(t)
	settling := ownerLockedTransaction(t, ctx, database, id)

	awaitUnblocked(t, "a snapshot", func(ctx context.Context) error {
		_, err := service.persistence.(*PgVersioned).CaptureSnapshot(ctx, id, "live", []byte{0})
		return err
	})
	if err := lockDocumentRoom(ctx, settling, id); err != nil {
		t.Fatalf("take the room lock behind the snapshot: %v", err)
	}
}

func TestLiveUpdateIsNotBlockedByTheOwnerLock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, service, id := lockOrderDocument(t)
	settling := ownerLockedTransaction(t, ctx, database, id)

	doc := crdt.New()
	doc.GetXmlFragment(fragmentName)
	awaitUnblocked(t, "a live document update", func(ctx context.Context) error {
		_, err := service.persistence.(*PgVersioned).AppendUpdatesWithCredit(
			ctx, id, []BrowserUpdate{{Update: crdt.EncodeStateAsUpdateV1(doc, nil), ContentChanged: true}},
		)
		return err
	})
	if err := lockDocumentRoom(ctx, settling, id); err != nil {
		t.Fatalf("take the room lock behind the live update: %v", err)
	}
}
