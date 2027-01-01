package asks

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func beginLocked(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func holdOwner(t *testing.T, tx pgx.Tx, owner store.Owner) store.OwnerLock {
	t.Helper()
	lock, err := store.HoldOwner(context.Background(), tx, owner)
	if err != nil {
		t.Fatalf("hold %s: %v", owner.LockKey(), err)
	}
	return lock
}

func TestALockCoversItsOwnerInItsTransactionAlone(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	tx, other := beginLocked(t, database), beginLocked(t, database)
	owner := store.IssueOwner("FLOCK-1")

	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open a savepoint: %v", err)
	}
	inSavepoint := holdOwner(t, savepoint, owner)
	if err := inSavepoint.Covers(savepoint, owner); err != nil {
		t.Fatalf("a lock taken in a savepoint, there: %v", err)
	}
	if err := inSavepoint.Covers(tx, owner); !errors.Is(err, store.ErrOwnerNotLocked) {
		t.Fatalf("a lock taken in a savepoint covers the outer transaction: %v", err)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatalf("roll the savepoint back: %v", err)
	}
	if free, err := store.TryLockOwners(ctx, other, owner); err != nil || len(free) != 1 {
		t.Fatalf("the rolled back savepoint still holds the lock (%v, %v): the case shows nothing", free, err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}

	lock := holdOwner(t, tx, owner)
	if err := lock.Covers(tx, owner); err != nil {
		t.Fatalf("a lock in its own transaction: %v", err)
	}
	another := beginLocked(t, database)
	for name, refused := range map[string]error{
		"the empty value":     store.OwnerLock{}.Covers(tx, owner),
		"another transaction": lock.Covers(another, owner),
		"another owner":       lock.Covers(tx, store.IssueOwner("FLOCK-2")),
		"no transaction":      store.OwnerLock{}.Covers(nil, store.Owner{}),
	} {
		if !errors.Is(refused, store.ErrOwnerNotLocked) {
			t.Errorf("%s: %v, want ErrOwnerNotLocked", name, refused)
		}
	}
}

func TestACheckReadsWhatAWriteReadsWhileTheWriteHoldsItsOwner(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssues(t, database)
	document := seedDocument(t, database, "spec")
	closed := seedAsk(t, database, question("Who followed?"))
	settleAsk(t, database, closed, withdrawn())
	for _, test := range []struct {
		name, id, row, state string
	}{
		{name: "a question", id: seedAsk(t, database, question("Who follows?")), state: StateOpen},
		{name: "a document's block", id: seedAsk(t, database, blockQuestion(document)), state: StateOpen},
		{
			name:  "an approval request",
			id:    seedAsk(t, database, request(model.AskApprovalDocument{ArtifactID: document, Name: "spec", Version: 1, RequestedVersion: 1})),
			state: StateOpen,
		},
		{
			name: "an open ask whose row says that it closed", id: seedAsk(t, database, question("Who follows the crew?")), state: StateResolved,
			row: `update asks set state = 'resolved', resolution = '{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-01-01T00:00:00Z"}' where id = $1`,
		},
		{
			name: "a closed ask whose row says that it is open", id: closed, state: StateOpen,
			row: `update asks set state = 'open', resolution = null where id = $1`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.row != "" {
				facts.LetRowsDiffer(t, database.Pool)
				if _, err := database.Pool.Exec(ctx, test.row, test.id); err != nil {
					t.Fatalf("write the row past its node: %v", err)
				}
			}
			x := begin(t, database)
			locked, err := Locked(ctx, x.unsent, x.lock, test.id)
			if err != nil {
				t.Fatalf("read the ask for a write: %v", err)
			}
			check, err := database.Pool.Snapshot(ctx)
			if err != nil {
				t.Fatalf("begin the check: %v", err)
			}
			testcleanup.Add(t, func() { _ = check.Rollback(context.Background()) })
			if _, err := check.Exec(ctx, `set local lock_timeout = '1s'`); err != nil {
				t.Fatalf("bound the check's wait for a lock: %v", err)
			}
			read, err := StoredUnchecked(ctx, check, test.id)
			if err != nil {
				t.Fatalf("read the ask for a check while a write holds its owner: %v", err)
			}
			if read.Ask.State != test.state {
				t.Errorf("the check reads the state %s, want its row's, %s", read.Ask.State, test.state)
			}
			if !reflect.DeepEqual(read, locked) {
				t.Errorf("the check reads\n%+v\nand the write\n%+v", read, locked)
			}
		})
	}
	if _, err := StoredUnchecked(ctx, database.Pool, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("an ask that is not there: %v, want pgx.ErrNoRows", err)
	}
}
