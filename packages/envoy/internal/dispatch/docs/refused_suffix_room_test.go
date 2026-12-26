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
