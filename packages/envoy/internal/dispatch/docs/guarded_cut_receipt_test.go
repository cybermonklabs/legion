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

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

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

var parkedAnswerModes = []struct {
	name  string
	serve func(*websocket.Server)
}{
	{name: "with ygo answering a parked frame 0"},
	{name: "with ygo answering a parked frame 1", serve: func(server *websocket.Server) { server.AnswerParkedNotApplied = false }},
}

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

// A refusal another process committed is one the room's instance
// does not know, so a frame of the refused client's later suffix is guarded and its append cuts
// it: to nothing, or in part where the frame also carries another client's valid V, which the
// append stores. The page's frame just before it integrates, so ygo's own wait holds the cut
// frame's answer for that frame's lingering store when the appender returns. The cut frame gets no
// 1 either way; sent alone, its answer waits for nothing else. Each row runs in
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
