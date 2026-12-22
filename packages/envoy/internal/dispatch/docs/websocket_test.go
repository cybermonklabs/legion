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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// connectPeer connects login's browser to artifactID's room through the document server at
// serverURL, at the schema version the dashboard presents. The socket joins read-only and sends
// no token: the room applies none of its updates until the answer to one (connectWriter).
func connectPeer(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID +
		"?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
	return docstest.Dial(t, url, http.Header{"X-Dispatch-User": []string{login}}, artifactID, crdt.New())
}

// connectWriter connects login's browser as connectPeer does and sends its token as the dashboard's
// provider does as its socket opens, so the room takes its edits once the answer comes: a socket
// joins its room read-only and is made writable by the answer to its token
// (Service.authorizeSchemaVersion). It does not check the scope the answer grants.
func connectWriter(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	peer := connectPeer(t, serverURL, artifactID, login)
	if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate %s's browser: %v", login, err)
	}
	return peer
}

// socketDeadline is the shared wait's give-up for a socket read, or zero under -timeout 0.
// A caller can read on a goroutine other than the test's, where t.Fatalf may not be called,
// so a give-up that has already passed is reported with t.Errorf.
// A gorilla connection cannot read again after a timeout, so this deadline ends the read
// rather than polling it.
func socketDeadline(t *testing.T) time.Time {
	t.Helper()
	deadline, bounded := testwait.GiveUpAt(t)
	if bounded && !time.Now().Before(deadline) {
		t.Errorf("the shared wait's give-up for the socket read has passed")
	}
	return deadline
}

// documentDialer is the dialer a test opens a document socket with: gorilla's DefaultDialer, but
// with its handshake bounded by the shared wait's give-up, not DefaultDialer's fixed 45 s.
// The server's whole admission of the socket runs inside that handshake - the issue read,
// the room's load and the browser's registration (Service.authorize) all come before its 101 - and
// takes as long as the store and the machine take, so a dial that is merely slow on a loaded
// machine is not read as one that failed. It is safe on a goroutine other than the test's: a
// deadline already used up is reported with t.Error, and the dial then fails at once.
func documentDialer(t *testing.T) *gws.Dialer {
	t.Helper()
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	if deadline, bounded := testwait.GiveUpAt(t); bounded {
		dialer.HandshakeTimeout = time.Until(deadline)
		if dialer.HandshakeTimeout <= 0 {
			t.Errorf("the shared wait's give-up for the document handshake has passed")
			// Zero disables Gorilla's handshake deadline; a negative timeout expires at once.
			dialer.HandshakeTimeout = -time.Nanosecond
		}
	}
	return &dialer
}

// authenticateHocuspocusPeer completes token authentication and returns the server's reply.
func authenticateHocuspocusPeer(t *testing.T, connection *gws.Conn, artifactID string) (subtype uint64, scope string) {
	t.Helper()
	sendToken(t, connection, artifactID, "0")
	decoder := readUntil(t, connection, 2) // Hocuspocus authentication.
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

// awaitServerClose reads connection, discarding every frame, until the server ends the socket,
// and fails the test, naming what, when the read ended on socketDeadline instead. The two ends
// are different facts, and a read loop that stops at the first error cannot tell them apart: a
// server that never closed the socket would end the loop at the deadline as surely as one that
// closed it at once. The server's end is any error that is not a timeout - a close frame
// (*websocket.CloseError), or the connection closed under the read - and the error it ended on is
// returned for a row that wants a particular one.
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

// A browser that connects while its issue is closed is admitted read-only, and a connection keeps
// the admission it was authorized with. So a reopen closes the issue's rooms as a close does: the
// browser reconnects and is admitted writable, rather than staying read-only until the person
// reloads, whichever side of the reopen its reconnect after the close happened to land. It does so
// whatever the room's state says: a state a connection's own registration (addConnection) or a
// load after the reopen committed makes holds the default flag, open, while a browser on it was
// admitted read-only.
func TestIssueReopenClosesADocumentConnectionAdmittedWhileClosed(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// recreated gives the room's state the flag a recreated state starts with.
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

			// The premise: the room admitted the reader read-only, so it drops what the reader
			// types and keeps the connection. The room handles one connection's frames in order, so
			// once it answers the request the reader sends after its keystroke, it has handled the
			// keystroke.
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
			// The regression check: the reopen ends the connection admitted read-only, which the
			// browser's provider answers by reconnecting.
			testwait.Receive(t, "the reopen to end the connection admitted while the issue was closed", reader.Ended)
			// The room a connection now loads takes edits. It loads from the store, so its copy
			// also shows the read-only reader's keystroke never reached the store.
			editor := connectWriter(t, httpServer.URL, artifactID, "alice")
			if err := editor.AwaitText(t, peerMarkdown, "before\n"); err != nil {
				t.Fatal(err)
			}
			typeOver(t, editor, "before", "after")
			waitForPersistedProofText(t, service.store, artifactID, "after\n")
		})
	}
}

// admittedRequest is request on a request context of its own carrying the admission ServeHTTP
// puts on every document socket's context, that context's cancel included, and the one read of
// the document's issue ServeHTTP makes for it, for the person the request's header names, as the
// header identity ServeHTTP falls back to resolves them (requestCaller), so that only the document
// service's own conditions can leave it read-only: authorize fills the admission in and takes that
// read, and cancelling the context with errSchemaRevoked is how a re-check closes the socket
// (revokeUnless).
func admittedRequest(t *testing.T, service *Service, request *http.Request) *http.Request {
	t.Helper()
	ctx, cancel := context.WithCancelCause(request.Context())
	testcleanup.Add(t, func() { cancel(nil) })
	issue, err := service.readIssue(ctx, service.queryFrom(ctx), request.PathValue("room"))
	if err != nil {
		t.Fatalf("read the document's issue as the socket's admission does: %v", err)
	}
	connection := &connectionState{caller: PersonCaller(request.Header.Get("X-Dispatch-User")), issue: issue, admission: &schemaAdmission{cancel: cancel}}
	return request.WithContext(context.WithValue(ctx, connectionContextKey{}, connection))
}

func TestClosedColdRoomAuthorizesReadOnly(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	if _, err := service.store.Pool.Exec(context.Background(), `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close document issue: %v", err)
	}
	request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+artifactID, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.SetPathValue("room", artifactID)
	request = admittedRequest(t, service, request)
	config, ok := service.authorize(request)
	if !ok || !config.ReadOnly {
		t.Fatalf("cold closed room authorization = %#v, %t; want read-only acceptance", config, ok)
	}
}

func TestSchemaVersionAdmissionAuthorizesMismatchAndVersionlessClientsReadOnly(t *testing.T) {
	t.Parallel()
	for _, schemaVersion := range []string{"0", ""} {
		t.Run(schemaVersion, func(t *testing.T) {
			service, artifactID := newTestService(t)
			request := httptest.NewRequest(
				http.MethodGet,
				"/ws/doc/"+artifactID+"?schema_version="+schemaVersion,
				nil,
			)
			request.Header.Set("X-Dispatch-User", "alice")
			request.SetPathValue("room", artifactID)
			request = admittedRequest(t, service, request)

			config, ok := service.authorize(request)
			if !ok || !config.ReadOnly {
				t.Fatalf(
					"schema version %q authorization = %#v, %t; want read-only acceptance",
					schemaVersion,
					config,
					ok,
				)
			}
		})
	}
}

// The page presents its schema in the socket's query as schema_version and schema_creatable, and
// in its Hocuspocus token as the version alone. The socket of a page of this build joins read-only
// whatever it presents, and its token makes it writable on an open issue, where the room is the
// document's.
func TestSchemaAdmissionAuthorizesAPagePresentingItsCreatableVersionReadWrite(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	request := httptest.NewRequest(
		http.MethodGet,
		"/ws/doc/"+artifactID+"?schema_creatable="+strconv.Itoa(pmdoc.SchemaCreatable())+"&schema_version="+version,
		nil,
	)
	request.Header.Set("X-Dispatch-User", "alice")
	request.SetPathValue("room", artifactID)
	request = admittedRequest(t, service, request)

	accepted, ok := service.authorize(request)
	if !ok || !accepted.ReadOnly {
		t.Fatalf("socket authorization = %#v, %t; want read-only acceptance, the token's answer being what makes a socket writable", accepted, ok)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	// The token's answer is the admission the socket's own context carries, so it is asked on that
	// context, as ygo asks it on the one it served the connection on.
	authenticated, err := service.authorizeSchemaVersion(request.Context(), artifactID, version)
	if err != nil || authenticated.ReadOnly {
		t.Fatalf("token authorization = %#v, %v; want read-write", authenticated, err)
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
		Dedicated:   storetest.Dedicated(t, database.Pool),
		Persistence: failingVersionedStore{VersionedStore: testVersioned(t, database), loadErr: errors.New("load failed")},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })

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

// A history that does not decode refuses the socket before any upgrade, and a read of it is the
// state a rebuild repairs (ErrDocumentUnloadable) rather than any failed room's ErrServiceUnavailable.
func TestCorruptLoadRefusesTheSocketAndReadsAsUnloadable(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store:       database,
		Dedicated:   storetest.Dedicated(t, database.Pool),
		Persistence: failingVersionedStore{VersionedStore: testVersioned(t, database), loadUpdate: []byte{0xff}},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })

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

// refusedForTheItemCap checks a refusal naming the item count an update's header declares, the
// count read from that header alone: the refusal the store writes for that count
// (itemCapRefusal), rather than the sentence written again here.
func refusedForTheItemCap(t *testing.T, what string, err error, items uint64) {
	t.Helper()
	want := itemCapRefusal(items, maxUpdateItems)
	if !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want.Error()) {
		t.Fatalf("%s: %v, want %v", what, err, want)
	}
}

// The store judges an update by the item count its header declares (updateItems) rather than by
// decoding it: a transaction's append of an update this process encoded is refused past the cap
// from that header (AppendUpdateTx, refuseUpdateItemCap), and so is a stored history a room is
// about to take (servicePersistenceAdapter.LoadDoc, loadableHistory), which took that decode off
// every cold load of a document one client wrote (sjawhar/legion#2519).
//
// A header that reads says nothing about the body behind it, so the append of a malformed update
// is taken, and the refusal comes when the room's own load applies that history to its document
// (onLoadDocument, bootstrapLoadedState). That refusal is the load's own failure, not one of this
// service's answers, so the hook fails the room there and drops the record the load began: the
// room is left failed for the next access to reload, and the record goes because no instance will
// ever take it (beginRoomLoad, keepInstance).
func TestTheStoreJudgesAnUpdateByItsHeader(t *testing.T) {
	t.Parallel()
	overTheCap := encoding.NewEncoder()
	overTheCap.WriteVarUint(1)
	overTheCap.WriteVarUint(maxUpdateItems + 1)
	malformed := encoding.NewEncoder()
	malformed.WriteVarUint(1)
	malformed.WriteVarUint(1)
	malformed.WriteRaw([]byte{0xff, 0xff, 0xff})
	for _, test := range []struct {
		name     string
		update   []byte
		appended func(*testing.T, error)
		loaded   func(*testing.T, error)
	}{
		{
			name:   "a header declaring more items than one update may hold",
			update: overTheCap.Bytes(),
			appended: func(t *testing.T, err error) {
				refusedForTheItemCap(t, "a transaction's append of an update over the cap", err, maxUpdateItems+1)
			},
			loaded: func(t *testing.T, err error) {
				refusedForTheItemCap(t, "a room's load of a history over the cap", err, maxUpdateItems+1)
			},
		},
		{
			name:   "a header that reads over a body that does not",
			update: malformed.Bytes(),
			appended: func(t *testing.T, err error) {
				if err != nil {
					t.Fatalf("a transaction's append of a malformed update: %v, want it taken: its header is all this check reads", err)
				}
			},
			loaded: func(t *testing.T, err error) {
				if err == nil {
					t.Fatal("a room took a history ygo cannot decode, want its load refused")
				}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			ctx := context.Background()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the append: %v", err)
			}
			defer tx.Rollback(ctx)
			_, appended := testVersioned(t, database).AppendUpdateTx(ctx, tx, artifactID, test.update, true)
			test.appended(t, appended)

			service := New(Deps{
				Store:       database,
				Dedicated:   storetest.Dedicated(t, database.Pool),
				Persistence: failingVersionedStore{VersionedStore: testVersioned(t, database), loadUpdate: test.update},
				Events:      events.NewBroker(),
				Identity:    headerIdentity(database),
				Settle:      time.Hour,
			})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
			// The failed room's eviction is held, so the failure it carries is still the room's
			// to read below: the eviction releases the room's state as it goes.
			hold := make(chan struct{})
			defer close(hold)
			service.beforeFailedEviction = func(room string) {
				if room == artifactID {
					<-hold
				}
			}

			test.loaded(t, service.warmLiveDocument(ctx, artifactID))
			if failure := service.roomFailure(artifactID); failure == nil {
				t.Error("the refused load left the room healthy, so nothing reloads the document")
			}
			if _, kept := service.roomLoads.Load(artifactID); kept {
				t.Error("the refused load left its record behind, which no instance will take")
			}
		})
	}
}

// panickingRoomLoadStore panics in the store read a room's load makes
// (servicePersistenceAdapter.LoadDoc), for the first load of one room and no other read. That
// panic is the one way a load fails with nothing of this service still to run on its goroutine:
// the read hands ygo no bytes, so ygo decodes nothing after it, and a panic out of the hook ygo
// calls next is recovered there (bootstrapLoadedState) or swallowed by ygo's own safeHook.
//
// cancel, where a row sets one, ends the caller's context inside that read and before the panic,
// so the caller whose Apply meets ygo's answer has gone and can fail nothing.
type panickingRoomLoadStore struct {
	VersionedStore
	room   string
	loads  atomic.Int64
	cancel func()
}

func (s *panickingRoomLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	if room != s.room || s.loads.Add(1) > 1 {
		return s.VersionedStore.Load(ctx, room)
	}
	if s.cancel != nil {
		s.cancel()
	}
	panic("the store's read of this room's history panicked")
}

// A load that panics is failed where the panic is met, on the load's own goroutine and before ygo
// closes the room's barrier (LoadDoc), as the store's refusal and a history the room's document
// cannot take are failed there (loadableHistory, bootstrapLoadedState). It was once left to whichever
// caller's Apply met ygo's recovery of it (sjawhar/ygo v1.55.1-sami.2,
// provider/websocket/server.go:2004-2023), and such a caller can answer for no load: ygo removes
// the room and closes its barrier before any waiter wakes (server.go:2025-2034), so the record
// under the room's name by the time that caller looks can be a later load's, and failing that
// room would fail the room the later load is building, while dropping its record would leave its
// instance holding none, so the versions appended while it ran would reach no cursor
// (keepInstance, sjawhar/legion#2519). A caller whose own context ended meanwhile answered for
// nothing at all, and the room stayed healthy behind a load that never made one.
//
// So no caller answers for a load now. Whoever is waiting, the panicking load fails its room and
// drops its own record, and the load that begins after it is left alone: it keeps its own record
// and finds a room it can build.
func TestALoadThatPanicsFailsItsRoomWhereThePanicIsMet(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// callerGone ends the caller's context inside the read that panics.
		callerGone bool
	}{
		{name: "a caller still waiting for the load"},
		{name: "a caller whose context ended while the load ran", callerGone: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			panicking := &panickingRoomLoadStore{VersionedStore: testVersioned(t, database), room: artifactID}
			service := New(Deps{
				Store:       database,
				Dedicated:   storetest.Dedicated(t, database.Pool),
				Persistence: panicking,
				Events:      events.NewBroker(),
				Identity:    headerIdentity(database),
				Settle:      time.Hour,
			})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
			// The failed room's eviction is held, so the failure the load leaves is still the
			// room's to read below: the eviction releases the room's state as it goes.
			evicting := make(chan struct{})
			releaseEviction := sync.OnceFunc(func() { close(evicting) })
			defer releaseEviction()
			service.beforeFailedEviction = func(room string) {
				if room == artifactID {
					<-evicting
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if row.callerGone {
				panicking.cancel = cancel
			}

			if err := service.warmLiveDocument(ctx, artifactID); err == nil {
				t.Fatal("the load's read panicked, want the load refused")
			}
			if failure := service.roomFailure(artifactID); failure == nil {
				t.Error("the panicking load left the room healthy, so nothing reloads the document")
			}
			if _, kept := service.roomLoads.Load(artifactID); kept {
				t.Error("the panicking load left its record behind, which no instance will take")
			}

			// The load that begins after it. Its caller waits for the failed room's eviction
			// (awaitRoomRecovery), so this reads what that load left, not what the one before it did.
			releaseEviction()
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("the load after the one that panicked: %v, want the document loaded", err)
			}
			if _, kept := service.roomLoads.Load(artifactID); !kept {
				t.Error("the load after the one that panicked kept no record, so an append while it ran reaches no cursor")
			}
			if failure := service.roomFailure(artifactID); failure != nil {
				t.Errorf("the load after the one that panicked met a failed room: %v", failure)
			}
		})
	}
}

// A cold socket's admission check hands the room's load the history it decoded, so the history
// is read once and the room loads with that very state - but only while it is still the stored
// one. An update appended in between raises the head, and the load reads the store again rather
// than open the room without that update.
func TestASocketsPreloadIsServedOnlyWhileTheHistoryHasNotMoved(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	var mu sync.Mutex
	var recording bool
	var decoded [][]byte
	service.bootstrapping = func(room string, state []byte) {
		mu.Lock()
		defer mu.Unlock()
		if recording && room == artifactID {
			decoded = append(decoded, state)
		}
	}
	seedServiceText(t, service, artifactID, "before")
	waitForLandedAppends(t, service, artifactID)
	closeDocumentRoom(t, service, artifactID)
	preload := func(t *testing.T) []byte {
		t.Helper()
		_, loaded, err := service.loadTree(context.Background(), artifactID)
		if err != nil || loaded == nil || len(loaded.Update) == 0 {
			t.Fatalf("load cold document: loaded=%v err=%v, want its durable history", loaded, err)
		}
		service.preloads.Store(artifactID, &preloadedDocument{loaded: *loaded})
		return loaded.Update
	}
	loadRoom := func(t *testing.T, want string) []byte {
		t.Helper()
		mu.Lock()
		recording, decoded = true, nil
		mu.Unlock()
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the room: %v", err)
		}
		if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, want) {
			t.Fatalf("the loaded room reads %q (%v), want %q", text, err, want)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(decoded) != 1 {
			t.Fatalf("the room's load decoded %d states, want one", len(decoded))
		}
		return decoded[0]
	}

	held := preload(t)
	if served := loadRoom(t, "before"); &served[0] != &held[0] {
		t.Fatalf("the room loaded a %d-byte state, want the preloaded history itself", len(served))
	}
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Fatal("a served preload stayed behind for a later load")
	}
	closeDocumentRoom(t, service, artifactID)

	held = preload(t)
	moved, err := encodeDocumentTree(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "appended"}},
	}}})
	if err != nil {
		t.Fatalf("encode appended update: %v", err)
	}
	if _, err := service.persistence.AppendUpdate(context.Background(), artifactID, moved); err != nil {
		t.Fatalf("append update after the check: %v", err)
	}
	if served := loadRoom(t, "appended"); &served[0] == &held[0] {
		t.Fatal("the room loaded the stale preload")
	}
}

// A browser editor normalizes a tree it cannot represent and writes the result back, so the
// document websocket admits no connection to a room outside the Proof schema: resident or only
// stored, refused by the tree reader or only by the renderer. It completes the upgrade only to
// close with documentSchemaCloseCode before any sync, a code a browser can read, and neither loads
// nor fails the room.
func TestDocumentSocketRefusesARoomOutsideTheSchema(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		corrupt func(*testing.T, *Service, string)
	}{
		{"a resident room the reader refuses", writeSchemaInvalidElement},
		{"a stored history only the renderer refuses", func(t *testing.T, service *Service, artifactID string) {
			if err := AppendRenderOnlySchemaViolationForTest(context.Background(), service.store, artifactID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			// The refused socket's close takes the service's close-frame span (closeRefusedSocket),
			// which ends at the shared give-up rather than production's one second of the wall clock.
			service.srv.CloseFrameTimeout = socketWriteTimeout(clock.DeadlineAt(testwait.GiveUpAt(t)), 0)
			seedServiceText(t, service, artifactID, "before")
			test.corrupt(t, service, artifactID)
			httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
			testcleanup.Add(t, httpServer.Close)
			headers := http.Header{"X-Dispatch-User": []string{"alice"}}
			wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/ws/doc/" + artifactID
			connection, response, err := documentDialer(t).Dial(wsURL, headers)
			if err != nil {
				t.Fatalf("connect outside-schema document: response=%#v err=%v, want an upgrade the server closes", response, err)
			}
			testcleanup.Add(t, func() { _ = connection.Close() })
			connection.SetReadDeadline(socketDeadline(t))
			_, message, err := connection.ReadMessage()
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
				t.Fatalf("first frame = %q (%v), want close %d before any sync", message, err, documentSchemaCloseCode)
			}
			if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
				t.Fatalf("read after refused socket: %v, want ErrDocOutsideSchema", err)
			}
		})
	}
}

func TestShutdownClosesDocumentPeers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service := New(Deps{
		Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(),
		Identity: headerIdentity(database),
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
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
	// The server counts the browser in the socket's authorization (Service.authorize), which ygo
	// runs before the upgrade, so the count stands before the dial above returns and the read finds
	// it at once. The read is bounded by the test binary's deadline alone, and its failure prints
	// the last count.
	testwait.Until(t, "the document's room to count the browser's connection", func() (string, bool) {
		state := service.room(artifactID)
		state.mu.Lock()
		defer state.mu.Unlock()
		return fmt.Sprintf("%d connections", len(state.connected)), len(state.connected) == 1
	})
	// Sending the Hocuspocus token, the peer's first message, clears ygo's 30-second first-read
	// HandshakeTimeout deadline, and awaiting its authentication reply confirms ygo has read it,
	// so awaitServerClose observes Service.Shutdown's close rather than a handshake timeout.
	subtype, scope := authenticateHocuspocusPeer(t, connection, artifactID)
	if subtype != 2 {
		t.Fatalf("document authentication = subtype %d (%q), want authenticated (2)", subtype, scope)
	}

	shutdown := make(chan error, 1)
	go func() { shutdown <- service.Shutdown(context.Background()) }()
	awaitServerClose(t, connection, "Shutdown closing the browser's socket")
	if err := testwait.Receive(t, "Shutdown to answer once it closed the browser's socket", shutdown); err != nil {
		t.Fatalf("shutdown with document peer: %v", err)
	}
	// Shutdown has closed the pools the service declared (ClosePools), so a service of its own over
	// the same store reads the text the shutdown left, as the next process reads it.
	reloaded := New(Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(), Settle: time.Hour})
	defer func() {
		if err := docstest.Shutdown(t, context.Background(), reloaded); err != nil {
			t.Errorf("shutdown the reloaded document service: %v", err)
		}
	}()
	if got, err := reloaded.Text(context.Background(), artifactID); err != nil || got != "before\n" {
		t.Fatalf("text after closing document peer = %q (%v), want before", got, err)
	}
}

// Shutdown returns at its caller's deadline while an editor is connected and a durable append waits
// on a lock, and the append still reaches the store once the lock is released.
// The caller and service share a fake clock. The test reaches the caller's deadline but never
// the service's drain budget, so a Shutdown that waits out its drain will not answer.
func TestShutdownReturnsAtItsDeadlineWithAnEditorConnectedAndAnAppendLocked(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	fake := clocktest.New(time.Now())
	service := New(Deps{
		Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(),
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
	// Not waitForPersistedUpdates: Shutdown's CloseRoom evicts this room once the append lands
	// (room.connected), and the eviction compacts the rows it can (compactRoom), so a row count is
	// not what says the append landed. The durable-append signal alone proves the locked write
	// reached the store; the content check below proves what it reached the store as.
	if err := service.waitForDurableAppends(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("wait for the locked append to be stored: %v", err)
	}
	reloaded := New(Deps{Store: database, Dedicated: storetest.Dedicated(t, database.Pool), Events: events.NewBroker(), Settle: time.Hour})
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
		Dedicated:   storetest.Dedicated(t, database.Pool),
		Persistence: failingVersionedStore{VersionedStore: testVersioned(t, database), appendErr: errors.New("append failed")},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Settle:      time.Hour,
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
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
		Dedicated:   storetest.Dedicated(t, database.Pool),
		Persistence: &failingOnceVersionedStore{VersionedStore: testVersioned(t, database)},
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
	})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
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

func TestWebsocketRejectsUnauthenticatedConnection(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)
	wsURL := "ws" + strings.TrimPrefix(httpServer.URL, "http") + "/room"
	connection, response, err := documentDialer(t).Dial(wsURL, nil)
	if connection != nil {
		_ = connection.Close()
	}
	if err == nil {
		t.Fatal("unauthenticated websocket connection succeeded")
	}
	if response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated websocket response = %#v, want HTTP 401", response)
	}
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
