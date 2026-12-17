package docs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// heldDocumentRun is a pass of the document service ready to run, whose transactions take an owner
// lock first: its database, that owner, the pass run once (an error where it wrote other than what
// it must), and whether what it writes is in the database (nil where no read tells).
type heldDocumentRun struct {
	database *store.Store
	owner    store.Owner
	run      func(context.Context) error
	wrote    func(*testing.T) bool
}

// requireHeldDocumentRunOutside readies a pass (ready) and holds its owner under protocol in another
// session for span once the pass's backend queues behind it: this build's owner lock, or, beside an
// earlier build, that build's writer's hold of the owner's row, which the pass's own owner call only
// tries, so its attempt rolls back and waits for the row outside any transaction
// (store.RetryHeld). It requires the wait to be on the hold's statement with no transaction older
// than storetest.HeldWaitTransactionBound, the wait and the pass's write after the release in
// different virtualtransactions, and the pass, let in by the release, to write. The pass runs under
// a tracked context, as its entry point's does.
func requireHeldDocumentRunOutside(t *testing.T, protocol heldOwnerProtocol, span time.Duration, ready func(*testing.T) heldDocumentRun) {
	t.Helper()
	pass := ready(t)
	lock := protocol.lock(t, pass.database, pass.owner)
	got, samples := storetest.HoldPastTriesFor(t, pass.database, 0, span, lock, func() error {
		return pass.run(poolguard.WithTransactionTracking(context.Background()))
	})
	samples.RequireOutside(t, lock.Statement)
	if got != nil {
		t.Fatalf("the pass after the hold: %v", got)
	}
	if pass.wrote != nil && !pass.wrote(t) {
		t.Fatal("the pass answered nil but what it writes is not in the database")
	}
}

// TestADocumentPassWhoseRowWaitIsCancelledLeavesNothingBehind: beside an earlier build whose writer
// holds the owner's row, each pass of the document service that now waits for that row outside its
// transaction - the window arm's two writes, the tick's comment read, the anchor backfill, the
// decisions step's restore and the block index of an owed document - answers its context's end
// while it waits, leaves no backend waiting and no lock of the owner held, and wrote nothing; once
// the row is given back the same pass writes all it must (requireCancelledRowWaitLeavesNothing).
func TestADocumentPassWhoseRowWaitIsCancelledLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ready func(*testing.T) heldDocumentRun
	}{
		{"window/windowDocument", readyHeldDocumentWindows},
		{"window/windowItem", readyHeldItemWindows},
		{"tick/readEventsAfterCursor", readyHeldTickComment},
		{"anchor-blocks/BackfillAnchorBlocks", readyHeldAnchorBackfill},
		{"decisions-step/restoreIssue", readyHeldIssueRestore},
		{"block-index/indexOwedDocument", readyHeldOwedDocumentIndex},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pass := row.ready(t)
			requireCancelledRowWaitLeavesNothing(t, pass.database, pass.owner, pass.run, pass.wrote)
		})
	}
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
// (storetest.HeldOwner), or, with an earlier build in the fleet (publishAsAnEarlierBuild), that
// build's writer's hold of owner's row, taking no owner lock (storetest.HeldOwnerRow): the waiter's
// own owner call only tries that row, its attempt rolls back and it waits for the row outside any
// transaction (store.RetryHeld), on the row lock heldOwnerRowStatement spells.
func (p heldOwnerProtocol) lock(t *testing.T, database *store.Store, owner store.Owner) storetest.HeldWaitLock {
	t.Helper()
	if !p.legacy {
		return storetest.HeldOwner(owner, store.OwnerHoldStatement)
	}
	publishAsAnEarlierBuild(t, database)
	return storetest.HeldOwnerRow(t, database, owner, heldOwnerRowStatement(t, owner))
}

// publishAsAnEarlierBuild publishes a dashboard build as a build before the owner lock protocol
// publishes one (a dashboard_builds row of its own), which stamps that build's arrival mark, so every
// owner lock reads an earlier build in the fleet for the mark's window. It registers no process, so
// a pass that waits while a process of another build is live (the decisions step's restore,
// anotherBuildLive) still runs.
func publishAsAnEarlierBuild(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`insert into dashboard_builds (build, entry) values ($1, '')`, "earlier-"+t.Name()); err != nil {
		t.Fatalf("publish as an earlier build: %v", err)
	}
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

// requireCancelledRowWaitLeavesNothing registers an earlier build and holds owner's row as that
// build's writer does, starts run under a tracked context, and cancels that context once a backend
// waits for the row: run must answer the cancellation, no backend may wait behind the holder, no
// advisory lock of owner's may stay held (the service's own background work may hold others), and
// wrote, where it is not nil, must answer false. Then the row is given back and run, under a context
// of its own, must answer nil and leave wrote true.
func requireCancelledRowWaitLeavesNothing(t *testing.T, database *store.Store, owner store.Owner, run func(context.Context) error, wrote func(*testing.T) bool) {
	t.Helper()
	publishAsAnEarlierBuild(t, database)
	statement := heldOwnerRowStatement(t, owner)
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(context.Background(), statement, []string{owner.Key}); err != nil {
		t.Fatalf("hold the row of %s as an earlier build's writer does: %v", owner.LockKey(), err)
	}
	ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- run(ctx) }()
	storetest.WaitForStatementBehind(t, database, holder, statement)
	cancel()
	if err := testwait.Receive(t, "the cancelled pass", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("the pass cancelled while it waited for the row answered %v, want its context's end", err)
	}
	testwait.Until(t, "nothing of the cancelled pass to remain", func() (string, bool) {
		waiting, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		var held int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_locks
			where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database())
			  and classid = ($1::int::bigint & 4294967295)::oid and objid = (hashtext($2::text)::bigint & 4294967295)::oid and objsubid = 2`,
			store.OwnerLockNamespace, owner.LockKey()).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("waiting behind the row %d, holding %s's lock %d", waiting, owner.LockKey(), held), waiting == 0 && held == 0
	})
	if wrote != nil && wrote(t) {
		t.Fatal("the cancelled pass wrote what it writes")
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := run(poolguard.WithTransactionTracking(context.Background())); err != nil {
		t.Fatalf("the pass once the row is given back: %v", err)
	}
	if wrote != nil && !wrote(t) {
		t.Fatal("the pass answered nil once the row was given back but what it writes is not in the database")
	}
}
