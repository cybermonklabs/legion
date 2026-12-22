package projectowners

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// The project the boot gives the person DISPATCH_PROJECT_OWNER_FALLBACK names in these tests
// (ownerFallback), which has no owner.
const heldOwnerless = "LOST"

// heldOwnerlessProject is the owner lock of heldOwnerless as another writer of the project holds
// it: the lock store.LockOwner takes, which an earlier build's grant takes inside its transaction.
var heldOwnerlessProject = storetest.HeldOwner(store.ProjectOwner(heldOwnerless), store.OwnerHoldStatement)

// ownerlessStore is a store at the latest migration with the fallback's full member and project
// LOST, which the access migration (projectAccessVersion) left with no owner: a project it found
// with a default assignee nobody signed in as has no owner, and every project inserted after it
// takes an owner as it is inserted.
func ownerlessStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	db := openBeforeProjectAccess(t)
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'No owner', 'left@example.com')`, heldOwnerless); err != nil {
		t.Fatalf("seed a project before %d: %v", projectAccessVersion, err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full')`, ownerFallback); err != nil {
		t.Fatalf("seed the fallback: %v", err)
	}
	var owner *string
	if err := db.Pool.QueryRow(context.Background(), `select owner from projects where key = $1`, heldOwnerless).Scan(&owner); err != nil || owner != nil {
		t.Fatalf("project %s's owner before the boot = %v (%v), want none", heldOwnerless, owner, err)
	}
	return db
}

// giveOwnerless is the boot's giver (cmd/dispatch's giveOwnerlessProject): access.GiveOwnerless.
func giveOwnerless(ctx context.Context, tx pgx.Tx, key, owner string) error {
	return access.GiveOwnerless(ctx, tx, events.NewBroker(), key, owner, model.Actor{Kind: "system", ID: "DISPATCH_PROJECT_OWNER_FALLBACK"})
}

// requireGiven fails the test unless the boot's fill answered nil and the fallback owns LOST.
func requireGiven(t *testing.T, db *store.Store, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("EnsureProjectOwners: %v", err)
	}
	var owner string
	if err := db.Pool.QueryRow(context.Background(), `select owner from projects where key = $1`, heldOwnerless).Scan(&owner); err != nil || owner != ownerFallback {
		t.Fatalf("project %s's owner after the boot = %q (%v), want %s", heldOwnerless, owner, err, ownerFallback)
	}
}

// TestTheBootsOwnerFillWaitsForTheProjectOutsideItsTransaction runs the boot's fill of projects
// with no owner (EnsureProjectOwners) while another writer holds project LOST's owner lock for
// storetest.HeldWaitSpan: the grant's transaction waits for it before it begins, so every sample of
// its backend shows no transaction older than storetest.HeldWaitTransactionBound and a wait on the
// owner's session-level hold, and its write of the project ran in another virtualtransaction than
// that wait. Once the holder ends, the fallback owns LOST.
func TestTheBootsOwnerFillWaitsForTheProjectOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct grant miss.
	db := ownerlessStore(t)
	got, samples := storetest.HoldPastTries(t, db, 0, heldOwnerlessProject, func() error {
		return EnsureProjectOwners(poolguard.WithTransactionTracking(context.Background()), db.Pool, ownerFallback, giveOwnerless)
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	requireGiven(t, db, got)
}

// TestABootGrantThatWaitedForTheProjectWritesInAnotherTransaction runs the boot's fill while
// another writer holds project LOST's owner lock, and releases it the moment a sample of pg_locks
// sees the grant wait (storetest.ContendedWrite): the fill gives LOST to the fallback, and the
// grant's wait and its write ran in different virtualtransactions.
func TestABootGrantThatWaitedForTheProjectWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it reads pg_locks every 20 ms through a wait and a write it holds back, timing
	// the parallel tests' load could stretch past a sample.
	db := ownerlessStore(t)
	got, witnessed := storetest.ContendedWrite(t, db, heldOwnerlessProject, func() error {
		return EnsureProjectOwners(poolguard.WithTransactionTracking(context.Background()), db.Pool, ownerFallback, giveOwnerless)
	})
	witnessed.RequireSeparate(t)
	requireGiven(t, db, got)
}

// TestABootGrantCancelledWhileItWaitsForTheProjectLeavesNothing cancels the boot's fill while its
// grant waits, outside its transaction, behind another writer's hold of project LOST's owner lock.
// The fill answers the cancellation, LOST keeps no owner, the store's pool holds the holder's
// connection alone and no session but the holder's holds or waits for an advisory lock or waits for
// any lock; once the holder ends the fill gives LOST to the fallback.
func TestABootGrantCancelledWhileItWaitsForTheProjectLeavesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held func(*testing.T, *store.Store) storetest.HeldWaitLock
	}{
		{"the project's owner lock", func(*testing.T, *store.Store) storetest.HeldWaitLock { return heldOwnerlessProject }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			db := ownerlessStore(t)
			held := row.held(t, db)
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if err := held.Take(ctx, holder); err != nil {
				t.Fatalf("hold project %s: %v", heldOwnerless, err)
			}
			var holderPID uint32
			if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatal(err)
			}
			waiting, cancel := context.WithCancel(poolguard.WithTransactionTracking(ctx))
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- EnsureProjectOwners(waiting, db.Pool, ownerFallback, giveOwnerless) }()
			storetest.WaitForLockWaiters(t, holder, 1)
			cancel()
			if err := testwait.Receive(t, "the cancelled fill to answer", ended); !errors.Is(err, context.Canceled) && !pgconn.Timeout(err) {
				t.Fatalf("the cancelled fill answered %v, want its cancellation", err)
			}
			var owner *string
			if err := db.Pool.QueryRow(ctx, `select owner from projects where key = $1`, heldOwnerless).Scan(&owner); err != nil || owner != nil {
				t.Fatalf("project %s's owner after the cancelled fill = %v (%v), want none", heldOwnerless, owner, err)
			}
			testwait.Until(t, "the store's pool to hold the holder's connection alone after the cancel (the count last read)", func() (int32, bool) {
				acquired := db.Pool.Stat().AcquiredConns()
				return acquired, acquired == 1
			})
			testwait.Until(t, "no session but the holder to hold or wait for an advisory lock, or wait for any lock (the sessions last read)", func() (int, bool) {
				var others int
				if err := db.Pool.QueryRow(ctx, `
					select count(*) from pg_locks
					where (locktype = 'advisory' or not granted) and pid <> $1 and pid <> pg_backend_pid()
					  and (database = (select oid from pg_database where datname = current_database()) or locktype = 'transactionid')
				`, holderPID).Scan(&others); err != nil {
					t.Fatal(err)
				}
				return others, others == 0
			})
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("end the holder: %v", err)
			}
			requireGiven(t, db, EnsureProjectOwners(poolguard.WithTransactionTracking(ctx), db.Pool, ownerFallback, giveOwnerless))
		})
	}
}
