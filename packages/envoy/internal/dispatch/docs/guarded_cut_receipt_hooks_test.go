//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Page y's U waits for P while the document's lock is held. Page x
// sends an edit of another client that integrates, then P, whose landing refuses U's client in
// this process, then a frame of that client's later suffix. x's read loop applies that frame
// before the refusal's transaction has committed and told the room, so it is guarded, and its
// append waits on the lock. Once the lock is let go the frame's append runs first, while the
// room's batch of x's first two frames lingers, and cuts it to nothing; its answer still waits in
// ygo for those two frames' store when the appender counts the entry stored.
func TestACutFrameWhoseAnswerWaitsForItsPagesEarlierFramesGetsNoOne(t *testing.T) {
	t.Parallel()
	for _, mode := range parkedAnswerModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			f := makeGuardedHistory(t, true)
			database := storetest.Open(t)
			room := createDocument(t, database, "Earlier.")
			lockStore := storetest.SingleConnection(t, database)
			versioned := NewPgVersioned(lockStore)
			_, logger := testLogger(slog.LevelWarn)
			versioned.logger = logger
			appendUpdates(t, versioned, room, f.base)
			deps := testServiceDeps(database)
			deps.Persistence, deps.Logger, deps.Settle = versioned, logger, time.Hour
			service := New(deps)
			if mode.serve != nil {
				mode.serve(service.srv.Server)
			}
			service.SetFormGate(formKept)
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				if err := service.Shutdown(context.Background()); err != nil {
					t.Errorf("shut the document service down: %v", err)
				}
			})
			server := newTestServer(t, service)
			y := dialWritableStatusFramePage(t, server.URL, room)
			y.handshake()
			x := dialWritableStatusFramePage(t, server.URL, room)
			x.handshake()
			waitForLandedAppends(t, service, room)
			_, release := holdTheDocumentLock(t, lockStore, room)
			refused := make(chan []crdt.ID, 1)
			service.afterGuardedRefusal = func(_ string, won []crdt.ID, _ error) { refused <- won }

			y.sendSync(ygsync.EncodeUpdate(f.update))
			testwait.Until(t, "U in the room's guarded queue", func() (string, bool) {
				return "", service.srv.GetDoc(room).PendingStats().Guarded > 0
			})
			cut := len(x.statuses) + 2
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(x.doc, nil), 80)
			text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph"))
			x.sendSync(ygsync.EncodeUpdate(docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, 0, "row one ", nil) })))
			x.sendSync(ygsync.EncodeUpdate(f.predecessor))
			x.sendSync(ygsync.EncodeUpdate(f.later))
			if won := testwait.Receive(t, "P's landing to refuse U's client", refused); len(won) != 1 {
				t.Fatalf("the landing's refusal won %v, want U's client", won)
			}
			release()
			ended := x.readUntilEndWithin(20 * time.Second)
			requireNoOneFor(t, x, cut, ended, "the frame of the refused client's later suffix")
			waitForLandedAppends(t, service, room)
			for _, stored := range storedRows(t, database, room) {
				requireGuardedClient(t, stored.update, f.client, f.clock, false)
			}
		})
	}
}
