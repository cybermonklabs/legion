package docs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A frame whose guarded part a refusal cuts, all of it or part, gets no 1 (INFRA-9179 R1, R3; the
// decision is recorded on LINUX-3245). The page deletes a row on a 1 to a frame that carried it,
// and the cut part is one Postgres never holds. Dispatch runs ygo with Server.AnswerOnceStored, so
// the cut frame's own answer can still wait in ygo for the stores of the page's earlier frames when
// the appender returns: the room's batch of commits lingers (roomAppendLinger), while a guarded
// append starts at once. ClosePeer queues the refused-update close behind that answer, so the
// appender marks the sender refused before it counts the cut entry stored, and the hold keeps every
// SyncStatus the sender is offered from then on (holdAnswerLocked), which the close drops.

// readUntilEndWithin reads the room's messages as readOne does until the socket ends, and reports
// whether it ended within limit. A socket still open at the limit is left open.
func (s *statusFramePage) readUntilEndWithin(limit time.Duration) bool {
	s.t.Helper()
	end := time.Now().Add(limit)
	for s.ended == nil {
		if !s.readOneBefore(end) {
			return false
		}
	}
	return true
}

// requireNoOneFor fails the test where the frame whose SyncStatus is the page's index-th (from 0)
// was answered 1, and unless the socket ended with the refused-update close.
func requireNoOneFor(t *testing.T, page *statusFramePage, index int, ended bool, frame string) {
	t.Helper()
	if len(page.statuses) > index && page.statuses[index] == 1 {
		t.Fatalf("%s was answered 1 (statuses %v): the page deletes its row, which holds what Postgres never holds", frame, page.statuses)
	}
	if !ended {
		t.Fatalf("the socket that sent %s was still open 20 s after it (statuses %v)", frame, page.statuses)
	}
	var closed *gws.CloseError
	if !errors.As(page.ended, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
		t.Fatalf("the socket that sent %s ended with %v, want the refused-update close", frame, page.ended)
	}
}

// holdTheDocumentLock takes room's document lock on a session of its own, as a slow writer holds
// it, and answers the session's backend and the release, which the test's end makes too.
func holdTheDocumentLock(t *testing.T, lockStore *store.Store, room string) (pid int, release func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := lockStore.Pool.Exec(ctx, `select pg_advisory_lock(hashtext($1))`, room); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			var unlocked bool
			if err := lockStore.Pool.QueryRow(ctx, `select pg_advisory_unlock(hashtext($1))`, room).Scan(&unlocked); err != nil || !unlocked {
				t.Errorf("release the document's lock: unlocked=%t error=%v", unlocked, err)
			}
		})
	}
	testcleanup.Add(t, release)
	if err := lockStore.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid, release
}

// parkedAnswerModes are the two answers ygo can give a frame that leaves part of it past the
// store: 0, as Dispatch runs it (Server.AnswerParkedNotApplied), and 1, ygo's answer with the
// option off. Each layer of R1 keeps a cut frame's 1 back alone: with ygo's 0 the frame gets no 1
// whatever the appender does, so the cut-frame rows run a second time with ygo answering 1, where
// only the appender's refusal of the sender (refuseCutSender, refuseSender) keeps the 1 back, and
// a change that drops either layer fails a row.
var parkedAnswerModes = []struct {
	name  string
	serve func(*websocket.Server)
}{
	{name: "with ygo answering a parked frame 0"},
	{name: "with ygo answering a parked frame 1", serve: func(server *websocket.Server) { server.AnswerParkedNotApplied = false }},
}

// INFRA-9179 R1, R3 (LINUX-3245): page y's U waits for P while the document's lock is held. Page x
// sends an edit of another client that integrates, then P, whose landing refuses U's client in
// this process, then a frame of that client's later suffix. x's read loop applies that frame
// before the refusal's transaction has committed and told the room, so it is guarded, and its
// append waits on the lock. Once the lock is let go the frame's append runs first, while the
// room's batch of x's first two frames lingers, and cuts it to nothing; its answer still waits in
// ygo for those two frames' store when the appender counts the entry stored. Review probe E5.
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
			// x's first two frames, row one and P, may each be answered 1: their edits are stored.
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

// openRoomRefusedElsewhere opens a service on a document that holds f's base, with a page keeping
// its room resident, and records a refusal of f.client's suffix as another process's landing
// records it: PgVersioned.RefuseGuarded on the shared database, which tells no other process.
// With before, the refusal commits before the room loads, which reads it; without, the room's
// instance loaded before the refusal, so it does not know it. serve, where not nil, sets the
// service's ygo server before it serves.
func openRoomRefusedElsewhere(t *testing.T, f guardedHistory, before bool, serve func(*websocket.Server)) (database *store.Store, room string, service *Service, url string) {
	t.Helper()
	_, logger := testLogger(slog.LevelWarn)
	database = storetest.Open(t)
	room = createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, f.base)
	refuse := func() {
		if _, _, err := NewPgVersioned(database).RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership")); err != nil {
			t.Fatal(err)
		}
	}
	if before {
		refuse()
	}
	service = newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	if serve != nil {
		serve(service.srv.Server)
	}
	server := newTestServer(t, service)
	resident := dialWritableStatusFramePage(t, server.URL, room)
	resident.handshake()
	if !before {
		refuse()
	}
	return database, room, service, server.URL
}

// INFRA-9179 R1, R3 (LINUX-3245): a refusal another process committed is one the room's instance
// does not know, so a frame of the refused client's later suffix is guarded and its append cuts
// it: to nothing, or in part where the frame also carries another client's valid V, which the
// append stores. The page's frame just before it integrates, so ygo's own wait holds the cut
// frame's answer for that frame's lingering store when the appender returns. The cut frame gets no
// 1 either way; sent alone, its answer waits for nothing else. Review probe E2. Each row runs in
// both of parkedAnswerModes.
func TestACutFrameBehindALingeringFrameGetsNoOne(t *testing.T) {
	t.Parallel()
	type cutRow struct {
		name               string
		lingering, partial bool
	}
	for _, mode := range parkedAnswerModes {
		for _, row := range []cutRow{
			{"a frame cut to nothing sent alone", false, false},
			{"a frame cut to nothing behind a lingering frame", true, false},
			{"a frame cut in part behind a lingering frame", true, true},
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
				page := dialWritableStatusFramePage(t, url, room)
				page.handshake()
				cut := len(page.statuses)
				if row.lingering {
					writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 80)
					text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph"))
					page.sendSync(ygsync.EncodeUpdate(docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, 0, "row one ", nil) })))
					cut++ // the lingering frame's own answer may be 1: its edit is stored
				}
				page.sendSync(ygsync.EncodeUpdate(frame))
				ended := page.readUntilEndWithin(20 * time.Second)
				requireNoOneFor(t, page, cut, ended, "the frame of the refused suffix")
				waitForLandedAppends(t, service, room)
				for _, stored := range storedRows(t, database, room) {
					requireGuardedClient(t, stored.update, f.client, f.clock, false)
				}
			})
		}
	}
}
