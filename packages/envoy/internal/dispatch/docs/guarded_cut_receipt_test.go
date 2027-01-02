package docs

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

func requireRefusedClients(t *testing.T, database *store.Store, room string, want map[crdt.ClientID]uint64) {
	t.Helper()
	refused, _, err := readRefusedSuffixes(context.Background(), database.Pool, room)
	if err != nil || !maps.Equal(refused, want) {
		t.Fatalf("the database holds the refused clients %v (%v), want %v", refused, err, want)
	}
}
