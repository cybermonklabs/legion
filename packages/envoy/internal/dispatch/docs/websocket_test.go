package docs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func connectPeer(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID + "?" + schemapage.Query()
	return docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
}

func connectWriter(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	peer := connectPeer(t, serverURL, artifactID, login)
	if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate %s's browser: %v", login, err)
	}
	return peer
}

func socketDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, bounded := testwait.GiveUpAt(t)
	if bounded && !time.Now().Before(deadline) {
		t.Errorf("the shared wait's give-up for the socket read has passed")
	}
	return deadline
}

func documentDialer(t *testing.T) *gws.Dialer {
	t.Helper()
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		dialer.HandshakeTimeout = time.Until(deadline)
		if dialer.HandshakeTimeout <= 0 {
			t.Errorf("the shared wait's give-up for the document handshake has passed")
			dialer.HandshakeTimeout = -time.Nanosecond
		}
	}
	return &dialer
}

func authenticateHocuspocusPeer(t *testing.T, connection *gws.Conn, artifactID string) (subtype uint64, scope string) {
	t.Helper()
	sendToken(t, connection, artifactID, "0")
	decoder := readUntil(t, connection, 2)
	subtype, err := decoder.ReadVarUint()
	if err != nil {
		t.Fatalf("read Hocuspocus authentication subtype: %v", err)
	}
	scope, err = decoder.ReadVarString()
	if err != nil {
		t.Fatalf("read Hocuspocus authentication scope: %v", err)
	}
	return subtype, scope
}

func awaitServerClose(t *testing.T, connection *gws.Conn, what string) error {
	t.Helper()
	connection.SetReadDeadline(socketDeadline(t))
	for {
		_, _, err := connection.ReadMessage()
		if err == nil {
			continue
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			t.Fatalf("%s: the socket was still open at the read deadline (%v); the server never closed it", what, err)
		}
		return err
	}
}

func TestIssueCloseClosesOpenDocumentConnection(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	service.issueOpenChanged(context.Background(), "DOC-1")
	waitForNoLiveDocument(t, service, artifactID)
	awaitServerClose(t, connection, "the issue's close closing the browser's socket")
	if err := service.srv.Apply(context.Background(), artifactID, func(_ *crdt.Doc, _ func(func(*crdt.Transaction))) {}); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("server write after issue close = %v, want ErrIssueClosed", err)
	}
}

func TestIssueReopenClosesADocumentConnectionAdmittedWhileClosed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		recreated bool
	}{
		{name: "the state the close flagged closed"},
		{name: "a recreated state's default open flag", recreated: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			seedServiceText(t, service, artifactID, "before")
			httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, httpServer.Close)
			setIssueClosed := func(closed bool) {
				t.Helper()
				if _, err := service.store.Pool.Exec(context.Background(),
					`update issues set closed_at = case when $1::boolean then now() end where key = 'DOC-1'`, closed); err != nil {
					t.Fatalf("set the document issue's closed_at: %v", err)
				}
				service.issueOpenChanged(context.Background(), "DOC-1")
			}
			setIssueClosed(true)
			reader := connectWriter(t, httpServer.URL, artifactID, "alice")
			if err := reader.AwaitText(t, peerMarkdown, "before\n"); err != nil {
				t.Fatal(err)
			}

			typeOver(t, reader, "before", "refused")
			for len(reader.Answers) > 0 {
				<-reader.Answers
			}
			if err := reader.AskForDocument(); err != nil {
				t.Fatalf("ask the room for the document after the reader's keystroke: %v", err)
			}
			testwait.Until(t, "the room to answer the read-only reader after its keystroke", func() (string, bool) {
				select {
				case <-reader.Answers:
					return "the room answered", true
				case <-reader.Ended:
					t.Fatal("the room closed the read-only reader's connection over its keystroke")
				default:
				}
				return "no answer yet", false
			})
			if text := documentText(t, service, artifactID); text != "before\n" {
				t.Fatalf("the room took the read-only reader's keystroke: it holds %q, want %q", text, "before\n")
			}
			if row.recreated {
				state := service.room(artifactID)
				state.mu.Lock()
				state.closed = false
				state.mu.Unlock()
			}

			setIssueClosed(false)
			testwait.Receive(t, "the reopen to end the connection admitted while the issue was closed", reader.Ended)
			editor := connectWriter(t, httpServer.URL, artifactID, "alice")
			if err := editor.AwaitText(t, peerMarkdown, "before\n"); err != nil {
				t.Fatal(err)
			}
			typeOver(t, editor, "before", "after")
			waitForPersistedProofText(t, service.store, artifactID, "after\n")
		})
	}
}

func TestHocuspocusAuthenticationCommunicatesSchemaReadOnly(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	subtype, scope := authenticateHocuspocusPeer(t, connection, artifactID)
	if subtype != 2 || scope != "readonly" {
		t.Fatalf("schema authentication = subtype %d scope %q, want authenticated readonly", subtype, scope)
	}
}

func TestLoadFailureMakesDocumentServiceUnavailable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store:       database,
		Persistence: failingVersionedStore{VersionedStore: NewPgVersioned(database), loadErr: errors.New("load failed")},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = docstest.Shutdown(t, context.Background(), service)
	})

	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if connection != nil {
		_ = connection.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("failed-room connection: response=%#v err=%v, want HTTP 503", response, err)
	}
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("load failure = %v, want ErrServiceUnavailable", err)
	}
}

func TestCorruptLoadRefusesTheSocketAndReadsAsUnloadable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store:       database,
		Persistence: failingVersionedStore{VersionedStore: NewPgVersioned(database), loadUpdate: []byte{0xff}},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = docstest.Shutdown(t, context.Background(), service)
	})

	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if connection != nil {
		_ = connection.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("corrupt-room connection: response=%#v err=%v, want HTTP 503", response, err)
	}
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("corrupt load = %v, want ErrDocumentUnloadable", err)
	}
}

func refusedForTheItemCap(t *testing.T, what string, err error, items uint64) {
	t.Helper()
	want := itemCapRefusal(items, maxUpdateItems)
	if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want.Error()) {
		t.Fatalf("%s: %v, want %v", what, err, want)
	}
}

type panickingRoomLoadStore struct {
	VersionedStore
	room   string
	loads  atomic.Int64
	cancel func()
}

func (s *panickingRoomLoadStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	if room != s.room || s.loads.Add(1) > 1 {
		return s.VersionedStore.LoadRoom(ctx, room)
	}
	if s.cancel != nil {
		s.cancel()
	}
	panic("the store's read of this room's history panicked")
}

func (s *panickingRoomLoadStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	if room != s.room || s.loads.Add(1) > 1 {
		return s.VersionedStore.LoadForEdit(ctx, room, client)
	}
	if s.cancel != nil {
		s.cancel()
	}
	panic("the store's read of this room's history panicked")
}

func TestShutdownClosesDocumentPeers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store: database, Events: events.NewBroker(),
		Identity: headerIdentity(database),
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = docstest.Shutdown(t, context.Background(), service)
	})
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	defer connection.Close()
	testwait.Until(t, "the document's room to count the browser's connection", func() (string, bool) {
		state := service.room(artifactID)
		state.mu.Lock()
		defer state.mu.Unlock()
		return fmt.Sprintf("%d connections", len(state.connected)), len(state.connected) == 1
	})
	subtype, scope := authenticateHocuspocusPeer(t, connection, artifactID)
	if subtype != 2 {
		t.Fatalf("document authentication = subtype %d (%q), want authenticated (2)", subtype, scope)
	}

	shutdown := make(chan error, 1)
	drainToGiveUp(t, service)
	go func() { shutdown <- service.Shutdown(context.Background()) }()
	awaitServerClose(t, connection, "Shutdown closing the browser's socket")
	if err := testwait.Receive(t, "Shutdown to answer once it closed the browser's socket", shutdown); err != nil {
		t.Fatalf("shutdown with document peer: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "before\n" {
		t.Fatalf("text after closing document peer = %q (%v), want before", got, err)
	}
}

func TestShutdownReturnsAtItsDeadlineWithAnEditorConnectedAndAnAppendLocked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	fake := clocktest.New(time.Now())
	service := New(Deps{
		Store: database, Events: events.NewBroker(),
		Identity: headerIdentity(database),
		Settle:   time.Hour,
		Clock:    fake,
	})
	stop := testwait.Context(t)
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, stop, service) })
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	defer connection.Close()

	locker, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin append lock transaction: %v", err)
	}
	defer locker.Rollback(context.Background())
	if _, err := locker.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("lock document append: %v", err)
	}
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	if !service.hasDurableAppend(artifactID) {
		t.Fatal("durable append finished while its advisory lock was held")
	}
	const shutdownTimeout = 400 * time.Millisecond
	ctx, cancel := fake.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(ctx) }()
	testwait.Until(t, "Shutdown to scan the room with the locked append", func() (string, bool) {
		scanned := service.shuttingDown(artifactID)
		return fmt.Sprintf("room marked for shutdown: %t", scanned), scanned
	})
	fake.Advance(shutdownTimeout)
	if err := testwait.Receive(t, "Shutdown to return at its caller's deadline", shutdown); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("shutdown with an editor connected and an append locked = %v, want deadline exceeded", err)
	}
	if err := locker.Commit(context.Background()); err != nil {
		t.Fatalf("release append lock: %v", err)
	}
	if err := service.waitForDurableAppends(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("wait for the locked append to be stored: %v", err)
	}
	reloaded := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	drainToGiveUp(t, reloaded)
	defer docstest.Shutdown(t, context.Background(), reloaded)
	if got, err := reloaded.Text(context.Background(), artifactID); err != nil || got != "after\n" {
		t.Fatalf("text after the shutdown the locked append outlasted = %q (%v), want after", got, err)
	}
}

func TestAppendFailureClosesDocumentConnectionAndReloadsRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store:       database,
		Persistence: failingVersionedStore{VersionedStore: NewPgVersioned(database), appendErr: errors.New("append failed")},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Settle:      time.Hour,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = docstest.Shutdown(t, context.Background(), service)
	})
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	awaitServerClose(t, connection, "the failed append closing the browser's socket")
	_ = connection.Close()
	waitForNoLiveDocument(t, service, artifactID)
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "before\n" {
		t.Fatalf("reloaded text after append failure = %q (%v), want persisted text before", got, err)
	}
}

func TestFailedRoomEvictsAndReloadsOnNextAccess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store:       database,
		Persistence: &failingOnceVersionedStore{VersionedStore: NewPgVersioned(database)},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = docstest.Shutdown(t, context.Background(), service)
	})
	seedServiceText(t, service, artifactID, "before")
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID

	connection, response, err := documentDialer(t).Dial(wsURL, headers)
	if connection != nil {
		_ = connection.Close()
	}
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("first failed-room access: response=%#v err=%v, want HTTP 503", response, err)
	}
	connection, response, err = documentDialer(t).Dial(wsURL, headers)
	if err != nil {
		t.Fatalf("reloaded room access: response=%#v err=%v", response, err)
	}
	_ = connection.Close()
}

func TestUnauthenticatedDocumentRequestsDoNotAllocateRooms(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)

	for number := range 1000 {
		response := httptest.NewRecorder()
		service.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/ws/doc/random-%d", number), nil))
		if response.Code != http.StatusUnauthorized {
			t.Fatalf("request %d status = %d, want %d", number, response.Code, http.StatusUnauthorized)
		}
	}

	rooms := 0
	service.rooms.Range(func(_, _ any) bool {
		rooms++
		return true
	})
	if rooms != 0 {
		t.Fatalf("unauthenticated requests left %d room states, want 0", rooms)
	}
}
