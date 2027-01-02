//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

type heldRefusalWrite struct {
	reached <-chan struct{}
	written <-chan error
	release func()
}

func holdRefusalWrite(t *testing.T, service *Service) heldRefusalWrite {
	t.Helper()
	reached, let, written := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	reach, release := sync.OnceFunc(func() { close(reached) }), sync.OnceFunc(func() { close(let) })
	testcleanup.Add(t, release)
	service.beforeGuardedRefusal = func(string, []crdt.ID) {
		reach()
		<-let
	}
	service.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { written <- err }
	return heldRefusalWrite{reached: reached, written: written, release: release}
}

func (w heldRefusalWrite) requireEndOnlyAfter(t *testing.T, page *statusFramePage) {
	t.Helper()
	testwait.Receive(t, "the refusal to reach its durable write", w.reached)
	ended := make(chan struct{}, 1)
	go func() {
		defer func() { ended <- struct{}{} }()
		page.readToTheEnd("the end of the socket whose refusal is written")
	}()
	testwait.Quiet(t, "the end of the socket before its refusal is stored", ended, time.Second,
		"a socket that waits for the write changes nothing that a test can read")
	w.release()
	testwait.Receive(t, "the end of the socket after the write", ended)
}

func TestACutFrameBehindALingeringFrameGetsNoOne(t *testing.T) {
	t.Parallel()
	type cutRow struct {
		name                            string
		lingering, partial, held, fails bool
	}
	for _, mode := range parkedAnswerModes {
		for _, row := range []cutRow{
			{name: "a frame cut to nothing sent alone"},
			{name: "a frame cut to nothing behind a lingering frame", lingering: true},
			{name: "a frame cut in part behind a lingering frame", lingering: true, partial: true},
			{name: "a frame cut in part while the refusal of its rest is written", partial: true, held: true},
			{name: "a frame cut in part whose refusal of its rest is not stored", partial: true, held: true, fails: true},
		} {
			t.Run(row.name+", "+mode.name, func(t *testing.T) {
				t.Parallel()
				f := makeGuardedHistory(t, true)
				database, room, service, url := openRoomRefusedElsewhere(t, f, false, mode.serve)
				frame := f.later
				if row.partial {
					state, err := mergeUpdates([][]byte{f.base, f.predecessor})
					if err != nil {
						t.Fatal(err)
					}
					writer := copyPageDocument(t, state, 74)
					text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "requirement"))
					valid := docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, text.Len(), " landed by V", nil) })
					if frame, err = mergeUpdates([][]byte{f.later, valid}); err != nil {
						t.Fatal(err)
					}
				}
				var write heldRefusalWrite
				if row.held {
					write = holdRefusalWrite(t, service)
				}
				if row.fails {
					failTheFirstRefusalWrite(t, sizeRoom{service: service, room: room})
				}
				live := service.srv.GetDoc(room)
				page := dialWritableStatusFramePage(t, url, room)
				page.handshake()
				cut := len(page.statuses)
				if row.lingering {
					writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 80)
					text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph"))
					page.sendSync(ygsync.EncodeUpdate(docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, 0, "row one ", nil) })))
					cut++
				}
				page.sendSync(ygsync.EncodeUpdate(frame))
				if row.held {
					write.requireEndOnlyAfter(t, page)
				}
				if row.fails {
					if err := testwait.Receive(t, "the failed refusal of the rest", write.written); err == nil {
						t.Fatal("the refusal of the rest was stored, want its write to fail")
					}
					requireEditKept(t, page, cut)
					if closed, _ := page.closeFrame(); closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
						t.Fatalf("the page whose refusal was not stored ended with %v, want the store-hold close", page.ended)
					}
					requireRefusedClients(t, database, room, map[crdt.ClientID]uint64{f.client: f.clock})
					awaitRecovered(t, service, room)
					if service.srv.GetDoc(room) == live {
						t.Fatal("the room stays open after a refusal that no store holds")
					}
					return
				}
				ended := page.readUntilEndWithin(20 * time.Second)
				requireNoOneFor(t, page, cut, ended, "the frame of the refused suffix")
				if row.held {
					if err := testwait.Receive(t, "the refusal of the rest", write.written); err != nil {
						t.Fatal(err)
					}
					requireRefusedClients(t, database, room, map[crdt.ClientID]uint64{f.client: f.clock, 74: 0})
					again := dialWritableStatusFramePage(t, url, room)
					again.handshake()
					again.sendSync(ygsync.EncodeUpdate(frame))
					again.readToTheEnd("the cut frame sent again")
					requireSizeClose(t, again, "the cut frame again", contracts.DocumentUpdateRefusedCloseReason,
						[][2]uint64{{uint64(f.client), f.clock}, {74, 0}})
				}
				waitForLandedAppends(t, service, room)
				for _, stored := range storedRows(t, database, room) {
					requireGuardedClient(t, stored.update, f.client, f.clock, false)
				}
			})
		}
	}
}
