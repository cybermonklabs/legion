package store_test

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
)

// The person DISPATCH_PROJECT_OWNER_FALLBACK names in these tests, and the project the boot gives
// them, which has no owner.
const (
	heldFallback  = "operator@example.com"
	heldOwnerless = "LOST"
)

// heldOwnerlessProject is the owner lock of heldOwnerless as another writer of the project holds
// it: the lock store.LockOwner takes, which an earlier build's grant takes inside its transaction.
var heldOwnerlessProject = storetest.HeldOwner(store.ProjectOwner(heldOwnerless), store.OwnerHoldStatement)

// projectAccessMigration is the migration that gave projects owners
// (20261116015736_project_access): a project it found with a default assignee nobody signed in as
// has no owner, and every project inserted after it takes an owner as it is inserted.
const projectAccessMigration = 20261116015736

// ownerlessStore is a store at the latest migration with the fallback's full member and project
// LOST, which the access migration left with no owner.
func ownerlessStore(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	db := store.OpenMigratedTestStoreForTest(t, projectAccessMigration-1)
	if _, err := db.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'No owner', 'left@example.com')`, heldOwnerless); err != nil {
		t.Fatalf("seed a project before %d: %v", projectAccessMigration, err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatalf("migrate to head: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `insert into people (email, member_kind) values ($1, 'full')`, heldFallback); err != nil {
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
	if err := db.Pool.QueryRow(context.Background(), `select owner from projects where key = $1`, heldOwnerless).Scan(&owner); err != nil || owner != heldFallback {
		t.Fatalf("project %s's owner after the boot = %q (%v), want %s", heldOwnerless, owner, err, heldFallback)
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
		return store.EnsureProjectOwners(store.WithTransactionTracking(context.Background()), db.Pool, heldFallback, giveOwnerless)
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	requireGiven(t, db, got)
}

// heldProjectRowStatement is the row wait the boot's grant waits in outside its transaction beside
// a build before owner locks, whose writers hold an owner's row rather than its lock: LOST's row,
// `for no key update`, as every owner lock beside such a build takes it (store.WaitForOwnerRows).
// The tests write it out rather than reading the store's, so each runs as it stands against a
// build that waits for that row inside the grant's transaction.
const heldProjectRowStatement = `select key from projects where key = any($1::text[]) order by key collate "C" for no key update`

// earlierBuildLive registers a live process of a build before owner locks in db's registry of
// server processes (no owner_lock_protocol), so every owner lock beside it takes the owner's row
// too, until t ends.
func earlierBuildLive(t *testing.T, db *store.Store) {
	t.Helper()
	var instance string
	if err := db.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now()) returning instance::text
	`).Scan(&instance); err != nil {
		t.Fatalf("register a live process of an earlier build: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance)
	})
}

// TestABootGrantBesideAnEarlierBuildWaitsForTheProjectsRowOutsideItsTransaction runs the boot's
// fill beside a live process of a build before owner locks while a writer of that build holds
// LOST's row for storetest.HeldWaitSpan. The grant holds LOST's owner lock before it begins; its
// owner call only tries the row there, finds it held, and the grant rolls back, waits for the row
// with no transaction open and runs whole again (store.RetryHeld): every sample of the waiting
// backend shows no transaction older than storetest.HeldWaitTransactionBound and a wait on the row
// alone, and once the writer ends the grant's write of LOST, under LOST's owner lock, runs in
// another virtualtransaction than the wait, and the fallback owns LOST.
func TestABootGrantBesideAnEarlierBuildWaitsForTheProjectsRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold, a wall-clock
	// bound the parallel tests' load could make a correct grant miss.
	db := ownerlessStore(t)
	earlierBuildLive(t, db)
	held := storetest.HeldOwnerRow(t, db, store.ProjectOwner(heldOwnerless), heldProjectRowStatement).Writing("projects")
	got, samples := storetest.HoldPastTries(t, db, 0, held, func() error {
		return store.EnsureProjectOwners(store.WithTransactionTracking(context.Background()), db.Pool, heldFallback, giveOwnerless)
	})
	samples.RequireOutside(t, heldProjectRowStatement)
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
		return store.EnsureProjectOwners(store.WithTransactionTracking(context.Background()), db.Pool, heldFallback, giveOwnerless)
	})
	witnessed.RequireSeparate(t)
	requireGiven(t, db, got)
}

// TestABootGrantBesideAnEarlierBuildThatWaitedForTheProjectsRowWritesInAnotherTransaction runs the
// boot's fill beside a live process of a build before owner locks while a writer of that build
// holds LOST's row, and releases it the moment a sample of pg_locks sees the grant wait for the row
// (storetest.ContendedWrite): the fill gives LOST to the fallback, and the grant's wait for the row
// and its write of LOST under LOST's owner lock ran in different virtualtransactions. A build whose
// grant waits for the row inside its transaction shows one for both.
func TestABootGrantBesideAnEarlierBuildThatWaitedForTheProjectsRowWritesInAnotherTransaction(t *testing.T) {
	// Not parallel: it reads pg_locks every 20 ms through a wait and a write it holds back, timing
	// the parallel tests' load could stretch past a sample.
	db := ownerlessStore(t)
	earlierBuildLive(t, db)
	held := storetest.HeldOwnerRow(t, db, store.ProjectOwner(heldOwnerless), heldProjectRowStatement).Writing("projects")
	got, witnessed := storetest.ContendedWrite(t, db, held, func() error {
		return store.EnsureProjectOwners(store.WithTransactionTracking(context.Background()), db.Pool, heldFallback, giveOwnerless)
	})
	witnessed.RequireSeparate(t)
	requireGiven(t, db, got)
}

// TestABootGrantCancelledWhileItWaitsForTheProjectLeavesNothing cancels the boot's fill while its
// grant waits, outside its transaction, behind another writer's hold of project LOST: its owner
// lock, or, beside a live process of a build before owner locks, its row as that build's writer
// holds it. The fill answers the cancellation, LOST keeps no owner, the store's pool holds the
// holder's connection alone and no session but the holder's holds or waits for an advisory lock or
// waits for any lock; once the holder ends the fill gives LOST to the fallback.
func TestABootGrantCancelledWhileItWaitsForTheProjectLeavesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held func(*testing.T, *store.Store) storetest.HeldWaitLock
	}{
		{"the project's owner lock", func(*testing.T, *store.Store) storetest.HeldWaitLock { return heldOwnerlessProject }},
		{"the project's row beside an earlier build", func(t *testing.T, db *store.Store) storetest.HeldWaitLock {
			earlierBuildLive(t, db)
			return storetest.HeldOwnerRow(t, db, store.ProjectOwner(heldOwnerless), heldProjectRowStatement)
		}},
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
			waiting, cancel := context.WithCancel(store.WithTransactionTracking(ctx))
			defer cancel()
			ended := make(chan error, 1)
			go func() { ended <- store.EnsureProjectOwners(waiting, db.Pool, heldFallback, giveOwnerless) }()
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
			requireGiven(t, db, store.EnsureProjectOwners(store.WithTransactionTracking(ctx), db.Pool, heldFallback, giveOwnerless))
		})
	}
}
