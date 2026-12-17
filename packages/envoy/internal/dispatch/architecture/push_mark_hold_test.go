package architecture

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// markApplication names the pool of the importer whose mark of a branch's sources a test holds a
// source row against.
const markApplication = "architecture-mark"

// heldSourceRow is a transaction shaped as an import's write, which holds its source's row from its
// start (lockSourceRow's `for update`).
var heldSourceRow = storetest.InvocationRows(`select 1 from architecture_sources where repo = '` + archRepo + `' and branch = 'main' for update`)

// The mark of a push's sources for the next import (readAtNextPass), beside a transaction shaped as
// an import's write that holds the source's row for 6 s, past markDueTimeout, waits for that row
// outside any transaction, in tries (Verification v30, a moved lock wait's head test): its update
// is a try (store.TryWrite) that rolls back, and it waits for the row in rolled-back tries of
// store.SessionLockTry, more than one transaction seen waiting, until markDueTimeout ends the wait
// before the holder lets go. Every transaction of the importer's ends within 5 s, and it commits
// no write of architecture_sources while the row is held.
func TestTheMarkOfAPushsSourcesWaitsForAHeldSourceRowInTriesOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, succeeded_at)
		values ('CORE', $1, 'main', 1, '{"kind":"user","id":"alice"}', now())`, archRepo); err != nil {
		t.Fatalf("seed source: %v", err)
	}
	importer := NewImporter(storetest.InvocationStore(t, database, markApplication), nil, events.NewBroker())
	t.Cleanup(importer.Close)
	storetest.RecordInvocationWrites(t, database, "architecture_sources")
	_, invocation := storetest.WitnessInvocation(t, database, markApplication, heldSourceRow, func(context.Context) struct{} {
		importer.readAtNextPass(archRepo, "main")
		return struct{}{}
	})
	invocation.RequireNoWait(t)
	if len(invocation.Waiting) < 2 {
		t.Errorf("%d transactions of the mark were seen waiting for the held row, want more than one: it waited inside one transaction rather than in tries outside it", len(invocation.Waiting))
	}
}
