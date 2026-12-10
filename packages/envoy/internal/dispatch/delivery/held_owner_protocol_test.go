package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldDeliveryRun is a delivery write ready to run whose transaction takes an owner lock first: its
// database, that owner, the one table it writes under the owner once it holds it where it writes
// another before (storetest.HeldWaitLock.Writing; empty for any), the write run once (an error where
// it wrote other than what it must), and whether what it writes is in the database.
type heldDeliveryRun struct {
	database *store.Store
	owner    store.Owner
	writes   string
	run      func(context.Context) error
	wrote    func(*testing.T) bool
}

// heldOwnerProtocol is one owner lock protocol a held wait is driven under: protocol 1, this
// build's owner lock, and protocol 0, an earlier build's, which serialises an owner's writers on
// the owner's row.
type heldOwnerProtocol struct {
	name   string
	legacy bool
}

var heldOwnerProtocols = []heldOwnerProtocol{{"protocol-1", false}, {"protocol-0", true}}

// lock is the lock a held wait's holder takes over owner under p: this build's owner lock
// (storetest.HeldOwner), or, with a live process of an earlier build registered
// (registerAnEarlierBuild), that build's writer's hold of owner's row, taking no owner lock
// (storetest.HeldOwnerRow), whose waiter waits on the row lock heldOwnerRowStatement spells.
func (p heldOwnerProtocol) lock(t *testing.T, database *store.Store, owner store.Owner) storetest.HeldWaitLock {
	t.Helper()
	if !p.legacy {
		return storetest.HeldOwner(owner, store.OwnerHoldStatement)
	}
	registerAnEarlierBuild(t, database)
	return storetest.HeldOwnerRow(t, database, owner, heldOwnerRowStatement(t, owner))
}

// heldOwnerRowStatement is the row lock a writer of owner takes beside an earlier build, `for no
// key update`, as owner's kind spells it: the statement a wait for that row runs while it waits,
// outside its transaction (store.WaitForOwnerRows) and, in a build that waits inside, in its owner
// call (lockOwnerRows).
func heldOwnerRowStatement(t *testing.T, owner store.Owner) string {
	t.Helper()
	switch owner.Kind {
	case store.OwnerIssue:
		return `select key from issues where key = any($1::text[]) order by key collate "C" for no key update`
	case store.OwnerArtifact:
		return `select id::text from artifacts where id = any($1::uuid[]) order by id for no key update`
	case store.OwnerProject:
		return `select key from projects where key = any($1::text[]) order by key collate "C" for no key update`
	}
	t.Fatalf("owner %s has no row", owner.LockKey())
	return ""
}

// registerAnEarlierBuild writes a server_processes row as a live process of a build before the
// owner lock protocol writes it, so every owner lock reads an earlier build in the fleet.
func registerAnEarlierBuild(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, signing_keys, heartbeat_at)
		values (gen_random_uuid(), '{fingerprint}', now())`); err != nil {
		t.Fatalf("register a process of an earlier build: %v", err)
	}
}

// requireHeldDeliveryRunOutside readies a write (ready) and holds its owner under protocol in
// another session for storetest.HeldWaitSpan once the write's backend queues behind it: this
// build's owner lock, or, beside an earlier build, that build's writer's hold of the owner's row,
// which the write only tries, so its attempt rolls back and waits for the row outside any
// transaction. It requires the wait to be on the hold's statement with no transaction older than
// storetest.HeldWaitTransactionBound, the wait and the write after the release in different
// virtualtransactions, and the write, let in by the release, to land. The write runs under a
// tracked context, as its entry point's does.
func requireHeldDeliveryRunOutside(t *testing.T, protocol heldOwnerProtocol, ready func(*testing.T) heldDeliveryRun) {
	t.Helper()
	write := ready(t)
	lock := protocol.lock(t, write.database, write.owner)
	if write.writes != "" {
		lock = lock.Writing(write.writes)
	}
	got, samples := storetest.HoldPastTries(t, write.database, 0, lock, func() error {
		return write.run(store.WithTransactionTracking(context.Background()))
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the write after the hold: %v", got)
	}
	if !write.wrote(t) {
		t.Fatal("the write answered nil but what it writes is not in the database")
	}
}

// TestADeliveryWriteWhoseRowWaitIsCancelledLeavesNothingBehind: beside an earlier build whose writer
// holds the owner's row, the head write that moves a pull request (UpsertPullRequestHead) and the
// deploy fan-out (FanOutDeploys), cancelled while each waits for that row outside its transaction,
// answer the cancellation, leave no backend waiting and no advisory lock held, and wrote nothing;
// once the row is given back each writes all it must.
func TestADeliveryWriteWhoseRowWaitIsCancelledLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(*testing.T) heldDeliveryRun
	}{
		{"head-move/UpsertPullRequestHead", readyHeldHeadMove},
		{"fan-out/FanOutDeploys", readyHeldFanOut},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			write := row.ready(t)
			database, owner := write.database, write.owner
			registerAnEarlierBuild(t, database)
			statement := heldOwnerRowStatement(t, owner)
			holder, err := database.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(context.Background(), statement, []string{owner.Key}); err != nil {
				t.Fatalf("hold the row of %s as an earlier build's writer does: %v", owner.LockKey(), err)
			}
			ctx, cancel := context.WithCancel(store.WithTransactionTracking(context.Background()))
			defer cancel()
			answered := make(chan error, 1)
			go func() { answered <- write.run(ctx) }()
			storetest.WaitForStatementBehind(t, database, holder, statement)
			cancel()
			if err := testwait.Receive(t, "the cancelled write", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the write cancelled while it waited for the row answered %v, want its context's end", err)
			}
			testwait.Until(t, "nothing of the cancelled write to remain", func() (string, bool) {
				var waiting, advisory int
				if err := database.Pool.QueryRow(context.Background(), `
					select (select count(*) from pg_stat_activity where datname = current_database() and cardinality(pg_blocking_pids(pid)) > 0),
					       (select count(*) from pg_locks where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting, &advisory); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("waiting %d advisory %d", waiting, advisory), waiting == 0 && advisory == 0
			})
			if write.wrote(t) {
				t.Fatal("the cancelled write wrote what it writes")
			}
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := write.run(store.WithTransactionTracking(context.Background())); err != nil {
				t.Fatalf("the write once the row is given back: %v", err)
			}
			if !write.wrote(t) {
				t.Fatal("the write answered nil once the row was given back but what it writes is not in the database")
			}
		})
	}
}
