package docs

import (
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// INFRA-9179 R1, R3 (the decision is recorded on LINUX-3245): a refusal another process committed
// reaches this process's room only through the store, and the room's instance loaded before it, so
// it does not know the refused suffix. A page's later frame of the refused client is then guarded,
// and its append cuts it under the document's lock (cutRefusedGuards). The cut tells the instance
// the suffix it read (AppendGuardedUpdate) before the sender is refused: the page's first connection
// gets the refused-update close and no 1, and its next connection's resend is refused at once with
// the refusal message (refuseRefusedSuffixes), so the page parks the row. With the refusal committed
// before the room loads, the load reads it, and both connections are refused at once with the
// message. Review probe E1.
func TestALaterFrameOfASuffixAnotherProcessRefusedIsRefused(t *testing.T) {
	t.Parallel()
	for _, before := range []bool{true, false} {
		t.Run(fmt.Sprintf("refusal committed before the room loads=%t", before), func(t *testing.T) {
			t.Parallel()
			f := makeGuardedHistory(t, true)
			database, room, service, url := openRoomRefusedElsewhere(t, f, before, nil)
			for attempt := 1; attempt <= 2; attempt++ {
				page := dialWritableStatusFramePage(t, url, room)
				page.handshake()
				answered := len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(f.later))
				ended := page.readUntilEndWithin(20 * time.Second)
				requireNoOneFor(t, page, answered, ended, fmt.Sprintf("connection %d's frame of the refused suffix", attempt))
				if before || attempt == 2 {
					requireRefusalMessage(t, page, f.client, f.clock)
				}
			}
			waitForLandedAppends(t, service, room)
			for _, row := range storedRows(t, database, room) {
				requireGuardedClient(t, row.update, f.client, f.clock, false)
			}
		})
	}
}

// INFRA-9179 R1, R3 (the decision is recorded on LINUX-3245): a refusal this process wins while
// the room is resident tells the room's instance the refused suffix (refuseGuardedLater), so a
// later frame of that client on a new connection, which carries only the later structs, is refused
// at once with the refusal message (refuseRefusedSuffixes). Page a's U waits for P; page b's P
// lands, and the landing refuses U's client here. Without the instance's add, the frame would be
// guarded and cut at its append, and its page closed with no message. Review probe E4.
func TestALaterFrameAfterThisProcessWinsTheRefusalIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	f := makeGuardedHistory(t, true)
	_, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, f.base)
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	refused := make(chan []crdt.ID, 1)
	service.afterGuardedRefusal = func(_ string, won []crdt.ID, _ error) { refused <- won }
	server := newTestServer(t, service)
	a := dialWritableStatusFramePage(t, server.URL, room)
	a.handshake()
	b := dialWritableStatusFramePage(t, server.URL, room)
	b.handshake()
	a.sendSync(ygsync.EncodeUpdate(f.update))
	testwait.Until(t, "U in the room's guarded queue", func() (string, bool) {
		return "", service.srv.GetDoc(room).PendingStats().Guarded > 0
	})
	b.sendSync(ygsync.EncodeUpdate(f.predecessor))
	if won := testwait.Receive(t, "P's landing to refuse U's client", refused); len(won) != 1 {
		t.Fatalf("the landing's refusal won %v, want U's client", won)
	}
	page := dialWritableStatusFramePage(t, server.URL, room)
	page.handshake()
	answered := len(page.statuses)
	page.sendSync(ygsync.EncodeUpdate(f.later))
	page.readToTheEnd("the refused client's later frame on a new connection")
	requireRefusedUpdateClose(t, page, answered)
	requireRefusalMessage(t, page, f.client, f.clock)
	waitForLandedAppends(t, service, room)
	for _, row := range storedRows(t, database, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
}
