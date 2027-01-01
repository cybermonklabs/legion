//go:build testhooks

package docs

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAGuardedInsertLaterRefusedGetsTheRefusalAndNoOne(t *testing.T) {
	t.Parallel()
	s, room, a, b, f, _ := openGuardedPageRoom(t, true)
	refused := make(chan error, 1)
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refused <- err }
	a.sendOwnEdit(f.update)
	a.awaitAnsweredZero(1, "U, whose predecessor the room lacks")
	b.sendSync(ygsync.EncodeUpdate(f.predecessor))
	b.readUntil("P's answer", func() bool { return len(b.statuses) == 2 })
	if b.statuses[1] != 1 {
		t.Fatalf("P was answered %v, want 1", b.statuses)
	}
	if err := testwait.Receive(t, "the landing's durable refusal of U", refused); err != nil {
		t.Fatal(err)
	}
	if !a.readUntilEndWithin(resyncWait) {
		t.Fatalf("the page's socket was still open %s after the refusal (statuses %v, SyncStep1 after %v answers)", resyncWait, a.statuses, a.step1At)
	}
	requireRefusedUpdateClose(t, a, 1)
	requireRefusalMessage(t, a, f.client, f.clock)
	if slices.Contains(a.statuses[1:], 1) {
		t.Fatalf("the page was answered 1 after its handshake (statuses %v): it deletes a row of U, which Postgres never holds", a.statuses)
	}
	waitForLandedAppends(t, s, room)
	for _, row := range storedRows(t, s.store, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	requirePageStillOpen(t, b)
}
