package docs

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// documentLockHolderStateStatement reads the pg_stat_activity state of each backend of this
// database holding room $1's advisory lock (lockDocumentRoom, a room batch's session lock), comma
// separated: 'idle' for a session that holds the lock with no transaction open, 'idle in
// transaction' for one inside a transaction.
const documentLockHolderStateStatement = `
	select coalesce(string_agg(a.state, ','), '')
	from pg_locks l join pg_stat_activity a on a.pid = l.pid
	where l.locktype = 'advisory' and l.granted and l.objsubid = 1
	  and l.database = (select oid from pg_database where datname = current_database())
	  and l.classid = ((hashtext($1)::bigint >> 32) & 4294967295)::oid
	  and l.objid = (hashtext($1)::bigint & 4294967295)::oid`

// A browser's keystroke that meets a history a compaction folded past its room's cursor is
// admitted once the stored history is decoded and found to hold everything the keystroke builds on
// (heldHistoryHolds): a decode of the whole stored document, which the room's batch makes holding
// the document's lock at session level and no transaction. Its read transaction has ended before
// the decode begins, and the writes that follow begin one of their own, so the keystroke is still
// stored, once, and the room is still reloaded at the head.
func TestAReplacedHistoryCheckDecodesTheStoreWithNoTransactionOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no seam for the folded-history path", service.persistence)
	}
	// The store's hooks are set before the service writes or loads the document, so no load or
	// append of it reads them while they are being assigned.
	var held atomic.Int32
	appends.storedHistoryHeld = func(room string) {
		if room == artifactID {
			held.Add(1)
		}
	}
	// armed is set once the fold is in place, so the first fold of the document's rows after it is
	// the keystroke's check; observed is what the lock's holder was doing while that fold ran.
	var armed atomic.Bool
	var observed atomic.Pointer[string]
	appends.beforeFold = func(room string) {
		if room != artifactID || !armed.CompareAndSwap(true, false) {
			return
		}
		var states string
		if err := database.Pool.QueryRow(context.Background(), documentLockHolderStateStatement, artifactID).Scan(&states); err != nil {
			states = "read failed: " + err.Error()
		}
		observed.Store(&states)
	}
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", "before\n")
	head := storedHead(t, database, artifactID)
	room := service.srv.GetDoc(artifactID)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the document's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := lockDocumentRoom(ctx, holder, artifactID); err != nil {
		t.Fatalf("hold the document's lock: %v", err)
	}
	typeOver(t, alice, "before", "first keystroke")
	storetest.WaitForLockWaiters(t, holder, 1)
	foldHistoryPastRoom(t, holder, artifactID, head)
	armed.Store(true)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the document's lock: %v", err)
	}
	waitFor(t, roomWait(t), "alice's first keystroke to be stored", func() bool {
		return strings.Contains(storedMarkdown(t, database, artifactID), "first keystroke")
	})
	if got := held.Load(); got != 1 {
		t.Fatalf("%d appends were admitted on the folded history, want alice's first keystroke's alone", got)
	}
	states := observed.Load()
	if states == nil {
		t.Fatal("the keystroke's check of the folded history read no rows as a load does: it decoded the history inside the append's transaction")
	}
	if *states != "idle" {
		t.Fatalf("the holder of the document's lock was %q while the folded history was decoded, want one session idle outside any transaction", *states)
	}
	waitFor(t, roomWait(t), "the room whose history was folded under it to be closed", func() bool {
		return service.srv.GetDoc(artifactID) != room
	})
}
