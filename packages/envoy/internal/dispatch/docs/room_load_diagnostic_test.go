package docs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
)

const (
	roomLoadDocumentMarker   = "synthetic-document-marker-3b91"
	roomLoadCredentialMarker = "synthetic-credential-marker-c47e"
)

type roomLoadFaultKind int

const (
	roomLoadStoreFails roomLoadFaultKind = iota
	roomLoadStorePanics
	roomLoadStateUndecodable
	roomLoadRoomFailsInLoad
)

type roomLoadSmokeError struct{ what string }

func (e *roomLoadSmokeError) Error() string {
	return e.what + ": the document holds " + roomLoadDocumentMarker + ", read with " + roomLoadCredentialMarker
}

type roomLoadFault struct {
	kind                      roomLoadFaultKind
	err                       error
	panicValue                string
	admitted, armed, counting atomic.Bool
	setup                     chan error
	heads, stores             atomic.Int32
	load                      atomic.Pointer[roomLoad]
	decoded                   atomic.Pointer[[]byte]
	failed                    chan roomLoadFailure
}

type roomLoadFailure struct {
	cause, refusal error
}

type roomLoadFaultStore struct {
	VersionedStore
	mover   *PgVersioned
	service atomic.Pointer[Service]
	faults  sync.Map
}

func (s *roomLoadFaultStore) fault(room string) *roomLoadFault {
	value, ok := s.faults.Load(room)
	if !ok {
		return nil
	}
	return value.(*roomLoadFault)
}

func (s *roomLoadFaultStore) admitted(room string) {
	fault := s.fault(room)
	if fault == nil || !fault.admitted.CompareAndSwap(false, true) {
		return
	}
	var err error
	if fault.kind != roomLoadRoomFailsInLoad {
		_, err = s.mover.AppendUpdate(context.Background(), room, crdt.EncodeStateAsUpdateV1(crdt.New(), nil))
	}
	if err == nil {
		fault.counting.Store(true)
		fault.armed.Store(true)
	}
	fault.setup <- err
}

// Head is the head check LoadDoc makes of an admission's preload (takePreload).
func (s *roomLoadFaultStore) Head(ctx context.Context, room string) (persistence.Version, error) {
	if fault := s.fault(room); fault != nil && fault.counting.Load() {
		fault.heads.Add(1)
		service := s.service.Load()
		if value, ok := service.roomLoads.Load(room); ok {
			fault.load.Store(value.(*roomLoad))
		}
		if fault.kind == roomLoadRoomFailsInLoad && fault.armed.CompareAndSwap(true, false) {
			service.failRoom(room, fault.err)
		}
	}
	return s.VersionedStore.Head(ctx, room)
}

// Load is the store read an admission makes and, where the preload is stale, LoadDoc's.
func (s *roomLoadFaultStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	fault := s.fault(room)
	if fault == nil || !fault.counting.Load() {
		return s.VersionedStore.Load(ctx, room)
	}
	fault.stores.Add(1)
	if fault.kind == roomLoadRoomFailsInLoad || !fault.armed.CompareAndSwap(true, false) {
		return s.VersionedStore.Load(ctx, room)
	}
	switch fault.kind {
	case roomLoadStoreFails:
		return persistence.LoadResult{}, fault.err
	case roomLoadStorePanics:
		panic(fault.panicValue)
	}
	result, err := s.VersionedStore.Load(ctx, room)
	if err == nil && len(result.Update) > 0 {
		result.Update = result.Update[:len(result.Update)-1]
	}
	return result, err
}

func (s *roomLoadFaultStore) bootstrapping(room string, state []byte) {
	if fault := s.fault(room); fault != nil && fault.counting.Load() {
		decoded := bytes.Clone(state)
		fault.decoded.Store(&decoded)
	}
}

func (s *roomLoadFaultStore) evicting(room string) {
	fault := s.fault(room)
	if fault == nil {
		return
	}
	service := s.service.Load()
	var read roomLoadFailure
	if state := service.lockExistingState(room); state != nil {
		read = roomLoadFailure{cause: state.failed, refusal: state.failureLocked()}
		service.unlockState(room, state)
	}
	select {
	case fault.failed <- read:
	default:
	}
}

type roomLoadCase struct {
	name        string
	kind        roomLoadFaultKind
	callback    string
	stage       string
	failedClass string
	loadClass   string
}

var roomLoadCases = []roomLoadCase{
	{"a store failure of LoadDoc after a changed head left the preload stale", roomLoadStoreFails, "LoadDoc", "load_doc", "unclassified", "unclassified"},
	{"a panic in LoadDoc's store read, which LoadDoc recovers", roomLoadStorePanics, "LoadDoc", "load_doc", "panic", "panic"},
	{"an undecodable state onLoadDocument fails the room for", roomLoadStateUndecodable, "onLoadDocument", "on_load_document", "invalid_update", "invalid_update"},
	{"a failed room onLoadDocument refuses before its decode", roomLoadRoomFailsInLoad, "onLoadDocument", "on_load_document", "unclassified", "room_failed"},
}

type roomLoadReach struct {
	HeadChecks    int32
	StoreReads    int32
	RecordedBytes int
	HookTookState bool
	DecodedBytes  int
}

// A document socket whose room's load fails after its admission is answered 500 "room
// unavailable", and the service logs each failure by a bounded class alone: at the load hook
// that returned it (logLoadFailure) and in the room failure's warning (failRoomLocked), never the
// document's text, the credential or the panic a failure quotes. Each case admits a valid cold
// document over the real route, then injects its fault through the test's store: a store failure
// of LoadDoc after a changed head left the preload stale, a panic there, an undecodable state
// onLoadDocument fails the room for, and a room failure onLoadDocument refuses before it fails any
// room. Each confirms its fault reached the callback it names, the failed room's cause and its
// recovery, and a reconnect once it recovered.
// If this test fails because it is brittle, delete it.
func TestRoomLoadDiagnosticSmokeOfEachFailedLoad(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	logs, logger := testLogger(slog.LevelDebug)
	stored := NewPgVersioned(database)
	stored.logger = logger
	mover := NewPgVersioned(database)
	mover.logger = logger
	faults := &roomLoadFaultStore{VersionedStore: stored, mover: mover}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Logger, deps.Settle = faults, logger, time.Hour
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	faults.service.Store(service)
	service.afterSocketAdmitted = faults.admitted
	service.bootstrapping = faults.bootstrapping
	service.beforeFailedEviction = faults.evicting
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)

	for _, row := range roomLoadCases {
		t.Run(row.name, func(t *testing.T) {
			runRoomLoadCase(t, service, faults, server.URL, logs, row)
		})
	}
	logged := logs.String()
	for _, marker := range []string{roomLoadDocumentMarker, roomLoadCredentialMarker} {
		if strings.Contains(logged, marker) {
			t.Errorf("the service logged the marker %s:\n%s", marker, linesHolding(logged, marker))
		}
	}
}

func runRoomLoadCase(t *testing.T, service *Service, faults *roomLoadFaultStore, serverURL string, logs *logtest.Buffer, row roomLoadCase) {
	artifactID := createDocument(t, service.store, "")
	seedServiceText(t, service, artifactID, "# Synthetic document\n\nIt holds "+roomLoadDocumentMarker+" beside "+roomLoadCredentialMarker+".\n")
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("the document's room is resident before its socket opens, so no cold load follows the admission")
	}
	fault := &roomLoadFault{
		kind:       row.kind,
		err:        &roomLoadSmokeError{what: "a controlled failure of the room's load"},
		panicValue: "a controlled panic quoting " + roomLoadDocumentMarker + " and " + roomLoadCredentialMarker,
		setup:      make(chan error, 1),
		failed:     make(chan roomLoadFailure, 1),
	}
	faults.faults.Store(artifactID, fault)

	status, body := dialFailedLoad(t, serverURL, artifactID)
	fault.counting.Store(false)
	t.Logf("%s: answered %d %q", row.callback, status, body)
	select {
	case err := <-fault.setup:
		if err != nil {
			t.Fatalf("move the document's head after its admission: %v", err)
		}
	default:
		t.Fatalf("the socket was answered %d %q before its admission decided, so no load followed an admission", status, body)
	}
	if status != http.StatusInternalServerError || body != "room unavailable\n" {
		t.Errorf("the socket was answered %d %q, want 500 %q, ygo's answer to a failed room load", status, body, "room unavailable\n")
	}

	reach := roomLoadReached(fault)
	t.Logf("reached: %+v", reach)
	requireRoomLoadReached(t, row, fault, reach)

	failure := testwait.Receive(t, "the failed room's eviction to read its record", fault.failed)
	requireRoomLoadCause(t, row, fault, failure)
	awaitRecovered(t, service, artifactID)
	testwait.Until(t, "the failed socket to give back its place under the connection cap", func() (int64, bool) {
		held := service.connections.Load()
		return held, held == 0
	})
	if _, kept := service.preloads.Load(artifactID); kept {
		t.Error("the admission's preload outlived the failed load")
	}
	if _, kept := service.roomLoads.Load(artifactID); kept {
		t.Error("the failed load's record outlived it")
	}

	lines := linesHolding(logs.String(), "room="+artifactID)
	failedLines := loggedLines(lines, `msg="dispatch: a document room failed"`)
	loadLines := loggedLines(lines, `msg="dispatch: a document room's load failed"`)
	failed := `level=WARN msg="dispatch: a document room failed" room=` + artifactID + ` error=` + row.failedClass
	if !slices.Equal(failedLines, []string{failed}) {
		t.Errorf("the room failure's warnings are\n%s\nwant, after its time, the one line\n%s", strings.Join(failedLines, "\n"), failed)
	}
	loaded := `level=WARN msg="dispatch: a document room's load failed" room=` + artifactID + ` stage=` + row.stage + ` error=` + row.loadClass
	if !slices.Equal(loadLines, []string{loaded}) {
		t.Errorf("the failed load's warnings are\n%s\nwant, after its time, the one line\n%s", strings.Join(loadLines, "\n"), loaded)
	}

	connection := admitSocket(t, serverURL, artifactID, "the document's socket once its failed room recovered")
	leaveDocument(connection)
}

func dialFailedLoad(t *testing.T, serverURL, room string) (int, string) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, room), http.Header{"X-Dispatch-User": []string{"alice"}})
	if connection != nil {
		leaveDocument(connection)
		t.Fatal("the socket was admitted to a room whose load fails")
	}
	if response == nil || !errors.Is(err, gws.ErrBadHandshake) {
		t.Fatalf("the socket's dial = %v with no refused answer, want the handshake refused", err)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the refused answer's body: %v", err)
	}
	return response.StatusCode, string(body)
}

func roomLoadReached(fault *roomLoadFault) roomLoadReach {
	reach := roomLoadReach{HeadChecks: fault.heads.Load(), StoreReads: fault.stores.Load()}
	if load := fault.load.Load(); load != nil {
		load.mu.Lock()
		reach.RecordedBytes = load.size
		reach.HookTookState = load.size > 0 && load.state == nil
		load.mu.Unlock()
	}
	if decoded := fault.decoded.Load(); decoded != nil {
		reach.DecodedBytes = len(*decoded)
	}
	return reach
}

func requireRoomLoadReached(t *testing.T, row roomLoadCase, fault *roomLoadFault, reach roomLoadReach) {
	t.Helper()
	if reach.HeadChecks < 1 || fault.load.Load() == nil {
		t.Fatalf("LoadDoc checked the preload's head %d times, with a load record %t, want at least once with one: the load never followed the admission", reach.HeadChecks, fault.load.Load() != nil)
	}
	switch row.kind {
	case roomLoadStoreFails, roomLoadStorePanics:
		if reach.StoreReads != 1 || reach.RecordedBytes != 0 || reach.DecodedBytes != 0 {
			t.Fatalf("LoadDoc read the store %d times and recorded %d bytes, and %d were decoded, want one failed read of the stale preload's store and nothing recorded or decoded", reach.StoreReads, reach.RecordedBytes, reach.DecodedBytes)
		}
	case roomLoadStateUndecodable:
		decoded := fault.decoded.Load()
		if reach.StoreReads != 1 || decoded == nil || !reach.HookTookState {
			t.Fatalf("LoadDoc read the store %d times, onLoadDocument decoded %d bytes and took the recorded state %t, want one read and onLoadDocument decoding what it took", reach.StoreReads, reach.DecodedBytes, reach.HookTookState)
		}
		if !bytes.Contains(*decoded, []byte(roomLoadDocumentMarker)) || !bytes.Contains(*decoded, []byte(roomLoadCredentialMarker)) {
			t.Fatal("the undecodable state onLoadDocument decoded holds neither marker, so it does not carry the document's text")
		}
	case roomLoadRoomFailsInLoad:
		if reach.StoreReads != 0 || !reach.HookTookState || reach.DecodedBytes != 0 {
			t.Fatalf("LoadDoc read the store %d times, onLoadDocument took the recorded state %t and decoded %d bytes, want LoadDoc to take the preload and onLoadDocument to take it and refuse before its decode", reach.StoreReads, reach.HookTookState, reach.DecodedBytes)
		}
	}
}

func requireRoomLoadCause(t *testing.T, row roomLoadCase, fault *roomLoadFault, failure roomLoadFailure) {
	t.Helper()
	if failure.cause == nil || !errors.Is(failure.refusal, failure.cause) || !errors.Is(failure.refusal, ErrServiceUnavailable) {
		t.Fatalf("the failed room holds %v and refuses with %v, want a cause its ErrServiceUnavailable refusal wraps", failure.cause, failure.refusal)
	}
	switch row.kind {
	case roomLoadStoreFails, roomLoadRoomFailsInLoad:
		if failure.cause != fault.err {
			t.Fatalf("the failed room holds %v, want the controlled failure itself", failure.cause)
		}
	case roomLoadStorePanics:
		if want := "panic: " + fault.panicValue; failure.cause.Error() != want {
			t.Fatalf("the failed room holds %q, want LoadDoc's recovery %q", failure.cause, want)
		}
	default:
		if !errors.Is(failure.cause, crdt.ErrInvalidUpdate) {
			t.Fatalf("the failed room holds %v, want the decode's crdt.ErrInvalidUpdate", failure.cause)
		}
	}
}

func loggedLines(lines, msg string) []string {
	var held []string
	for line := range strings.Lines(lines) {
		if !strings.Contains(line, msg) {
			continue
		}
		_, after, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		held = append(held, after)
	}
	return held
}
