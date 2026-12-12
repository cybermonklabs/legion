package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime/debug"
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
)

// The smoke's synthetic markers. Every case's document holds both in its text, and every
// controlled failure quotes both, as a store's error or a panic can quote a document and the
// credential it was read with. Neither may reach a line the candidate logs.
const (
	roomLoadDocumentMarker   = "synthetic-document-marker-3b91"
	roomLoadCredentialMarker = "synthetic-credential-marker-c47e"
)

// roomLoadFaultKind is what a case's fault does to the room load that follows its socket's
// admission. Each fault lives in the test's store and hooks; the shipped service runs unchanged.
type roomLoadFaultKind int

const (
	// roomLoadStoreFails: LoadDoc reads the store, since a head that moved after the admission
	// left the admission's preload stale (takePreload), and the read returns a controlled error
	// of a type no classifier knows.
	roomLoadStoreFails roomLoadFaultKind = iota
	// roomLoadStorePanics: that read panics with a value quoting both markers, which LoadDoc
	// recovers.
	roomLoadStorePanics
	// roomLoadStateUndecodable: that read returns the stored state cut short of its last byte,
	// which onLoadDocument's decode refuses, failing the room (bootstrapLoadedState, failRoomLoad).
	roomLoadStateUndecodable
	// roomLoadRoomFailsInLoad: the room fails with a controlled error while LoadDoc checks the
	// preload's head, which has not moved, so LoadDoc takes the preload and onLoadDocument refuses
	// the failed room before its decode, failing no room itself (roomFailure).
	roomLoadRoomFailsInLoad
)

// roomLoadSmokeError is a controlled failure of a type no classifier knows, quoting both markers.
type roomLoadSmokeError struct{ what string }

func (e *roomLoadSmokeError) Error() string {
	return e.what + ": the document holds " + roomLoadDocumentMarker + ", read with " + roomLoadCredentialMarker
}

// roomLoadFault is one case's fault and what the store and hooks saw of the load it met.
type roomLoadFault struct {
	kind       roomLoadFaultKind
	err        error
	panicValue string
	// admitted is set by the case's first admission, which arms the fault and starts counting;
	// a later admission, the case's reconnect, finds it set and arms nothing. armed is cleared as
	// the fault fires, and counting by the case once its socket's answer is read.
	admitted, armed, counting atomic.Bool
	// setup is the first admission's own outcome: the error of the append that moved the head.
	setup chan error
	// heads and stores count the head checks and store reads of the room while counting.
	heads, stores atomic.Int32
	// load is the record of the load LoadDoc began, as its head check found it, and decoded the
	// state onLoadDocument's decode was handed.
	load    atomic.Pointer[roomLoad]
	decoded atomic.Pointer[[]byte]
	// failed is what the failed room's record held as its eviction began.
	failed chan roomLoadFailure
}

// roomLoadFailure is a failed room's record as its eviction began: the cause it failed with, and
// the refusal every reader of the failed room meets.
type roomLoadFailure struct {
	cause, refusal error
}

// roomLoadFaultStore is the service's store: the real one, with a fault per case's document,
// injected only after that document's socket was admitted.
type roomLoadFaultStore struct {
	VersionedStore
	// mover appends what moves a document's head after its admission, as another process's append
	// would: a store of its own, so the service's store is told nothing of it.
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

// admitted is the service's afterSocketAdmitted, which runs once a socket's admission has read
// the document and decided it. On a case's first admission it moves the document's head where the
// case reads the store, then arms the fault.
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

// bootstrapping is the service's bootstrapping, which runs as onLoadDocument decodes the state the
// load read.
func (s *roomLoadFaultStore) bootstrapping(room string, state []byte) {
	if fault := s.fault(room); fault != nil && fault.counting.Load() {
		decoded := bytes.Clone(state)
		fault.decoded.Store(&decoded)
	}
}

// evicting is the service's beforeFailedEviction, which runs before the eviction takes the failed
// room's record out of the service: it reads the cause the record holds and the refusal readers
// meet.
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

// roomLoadCase is one row of the smoke: the fault, the callback it must reach, and the classes the
// candidate logs for it - at the stage of the load hook that returned the failure, and in the room
// failure's warning.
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
	{"a failed room onLoadDocument refuses before its decode", roomLoadRoomFailsInLoad, "onLoadDocument", "on_load_document", "unclassified", "service_unavailable"},
}

// roomLoadSmokeResponse is a socket's answer: its status, its body and its headers, less those
// two runs of one build answer differently (roomLoadVolatileHeaders).
type roomLoadSmokeResponse struct {
	Status  int                 `json:"status"`
	Body    string              `json:"body"`
	Headers map[string][]string `json:"headers"`
}

// roomLoadVolatileHeaders are the date and the generated request identifiers a layer in front
// of the route can add.
var roomLoadVolatileHeaders = []string{"Date", "X-Request-Id", "X-Correlation-Id"}

// roomLoadReach is what the store and hooks saw of the failing load: the head checks and store
// reads LoadDoc made, the bytes LoadDoc recorded on the load's record, whether onLoadDocument took
// them off it, and the bytes onLoadDocument's decode was handed.
type roomLoadReach struct {
	HeadChecks    int32 `json:"head_checks"`
	StoreReads    int32 `json:"store_reads"`
	RecordedBytes int   `json:"recorded_bytes"`
	HookTookState bool  `json:"hook_took_state"`
	DecodedBytes  int   `json:"decoded_bytes"`
}

// roomLoadCaseReport is one case as ROOM_LOAD_SMOKE_OUT records it. Response is what a comparison
// of the base's and the candidate's reports compares.
type roomLoadCaseReport struct {
	Name          string                `json:"name"`
	Callback      string                `json:"callback"`
	Response      roomLoadSmokeResponse `json:"response"`
	Reached       roomLoadReach         `json:"reached"`
	Cause         string                `json:"cause"`
	Logged        []string              `json:"logged"`
	MarkersLogged bool                  `json:"markers_logged"`
}

type roomLoadSmokeReport struct {
	Mode  string                `json:"mode"`
	Ygo   string                `json:"ygo"`
	Cases []*roomLoadCaseReport `json:"cases"`
}

// A document socket whose room's load fails after its admission is answered 500 "room
// unavailable", and the candidate logs each failure by a bounded class alone: at the load hook
// that returned it (logLoadFailure) and in the room failure's warning (failRoomLocked), never the
// document's text, the credential or the panic a failure quotes. Each case admits a valid cold
// document over the real route, then injects its fault through the test's store: a store failure
// of LoadDoc after a changed head left the preload stale, a panic there, an undecodable state
// onLoadDocument fails the room for, and a room failure onLoadDocument refuses before it fails any
// room. Each confirms its fault reached the callback it names, the failed room's cause and its
// recovery, and a reconnect once it recovered.
//
// The driver compiles against a build without these classes too, whose lines quote what the
// failures quote: ROOM_LOAD_SMOKE_MODE=base keeps every check but the logged classes and markers,
// so two builds run the same cases, and ROOM_LOAD_SMOKE_OUT names a file the run writes its report
// to, whose responses a comparison of the two builds' reports compares.
func TestRoomLoadDiagnosticSmokeOfEachFailedLoad(t *testing.T) {
	t.Parallel()
	mode := os.Getenv("ROOM_LOAD_SMOKE_MODE")
	switch mode {
	case "":
		mode = "candidate"
	case "base", "candidate":
	default:
		t.Fatalf("ROOM_LOAD_SMOKE_MODE=%q, want base, candidate or unset", mode)
	}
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

	report := roomLoadSmokeReport{Mode: mode, Ygo: pinnedYgo()}
	t.Logf("mode %s, ygo %s", report.Mode, report.Ygo)
	for _, row := range roomLoadCases {
		entry := &roomLoadCaseReport{Name: row.name, Callback: row.callback}
		report.Cases = append(report.Cases, entry)
		t.Run(row.name, func(t *testing.T) {
			runRoomLoadCase(t, service, faults, server.URL, logs, mode, row, entry)
		})
	}
	logged := logs.String()
	if mode == "candidate" {
		for _, marker := range []string{roomLoadDocumentMarker, roomLoadCredentialMarker} {
			if strings.Contains(logged, marker) {
				t.Errorf("the service logged the marker %s:\n%s", marker, linesHolding(logged, marker))
			}
		}
	}
	if path := os.Getenv("ROOM_LOAD_SMOKE_OUT"); path != "" {
		encoded, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			t.Fatalf("encode the smoke's report: %v", err)
		}
		if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
			t.Fatalf("write the smoke's report: %v", err)
		}
	}
}

// runRoomLoadCase runs row on its own document of service, served at serverURL, and fills entry.
func runRoomLoadCase(t *testing.T, service *Service, faults *roomLoadFaultStore, serverURL string, logs *storetest.LockedLog, mode string, row roomLoadCase, entry *roomLoadCaseReport) {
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

	entry.Response = dialFailedLoad(t, serverURL, artifactID)
	fault.counting.Store(false)
	t.Logf("%s: answered %d %q with headers %v", row.callback, entry.Response.Status, entry.Response.Body, entry.Response.Headers)
	select {
	case err := <-fault.setup:
		if err != nil {
			t.Fatalf("move the document's head after its admission: %v", err)
		}
	default:
		t.Fatalf("the socket was answered %d %q before its admission decided, so no load followed an admission", entry.Response.Status, entry.Response.Body)
	}
	if entry.Response.Status != http.StatusInternalServerError || entry.Response.Body != "room unavailable\n" {
		t.Errorf("the socket was answered %d %q, want 500 %q, ygo's answer to a failed room load", entry.Response.Status, entry.Response.Body, "room unavailable\n")
	}

	entry.Reached = roomLoadReached(fault)
	t.Logf("reached: %+v", entry.Reached)
	requireRoomLoadReached(t, row, fault, entry.Reached)

	failure := testwait.Receive(t, "the failed room's eviction to read its record", fault.failed)
	entry.Cause = requireRoomLoadCause(t, row, fault, failure)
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
	entry.MarkersLogged = strings.Contains(lines, roomLoadDocumentMarker) || strings.Contains(lines, roomLoadCredentialMarker)
	failedLines := loggedLines(lines, `msg="dispatch: a document room failed"`)
	loadLines := loggedLines(lines, `msg="dispatch: a document room's load failed"`)
	entry.Logged = append(slices.Clone(failedLines), loadLines...)
	t.Logf("logged:\n%s", strings.Join(entry.Logged, "\n"))
	if mode == "candidate" {
		failed := `level=WARN msg="dispatch: a document room failed" room=` + artifactID + ` error=` + row.failedClass
		if !slices.Equal(failedLines, []string{failed}) {
			t.Errorf("the room failure's warnings are\n%s\nwant, after its time, the one line\n%s", strings.Join(failedLines, "\n"), failed)
		}
		loaded := `level=WARN msg="dispatch: a document room's load failed" room=` + artifactID + ` stage=` + row.stage + ` error=` + row.loadClass
		if !slices.Equal(loadLines, []string{loaded}) {
			t.Errorf("the failed load's warnings are\n%s\nwant, after its time, the one line\n%s", strings.Join(loadLines, "\n"), loaded)
		}
	}

	connection := admitSocket(t, serverURL, artifactID, "the document's socket once its failed room recovered")
	leaveDocument(connection)
}

// dialFailedLoad opens room's document socket as alice's browser does and returns its refused
// answer.
func dialFailedLoad(t *testing.T, serverURL, room string) roomLoadSmokeResponse {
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
	headers := response.Header.Clone()
	for _, name := range roomLoadVolatileHeaders {
		headers.Del(name)
	}
	return roomLoadSmokeResponse{Status: response.StatusCode, Body: string(body), Headers: headers}
}

// roomLoadReached reads what fault saw of the load that followed the admission.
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

// requireRoomLoadReached fails t unless the fault reached the callback row names, after the
// admission. LoadDoc's head check is the first call of the load past it; LoadDoc reads the store
// only for a stale preload; onLoadDocument alone takes the state LoadDoc recorded off the load's
// record (takeLoadedState), and ygo calls it only after a LoadDoc that succeeded.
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

// requireRoomLoadCause fails t unless the failed room's record holds the cause the load failed
// with, unchanged, and refuses its readers with ErrServiceUnavailable wrapping it, and describes
// that cause for the report.
func requireRoomLoadCause(t *testing.T, row roomLoadCase, fault *roomLoadFault, failure roomLoadFailure) string {
	t.Helper()
	if failure.cause == nil || !errors.Is(failure.refusal, failure.cause) || !errors.Is(failure.refusal, ErrServiceUnavailable) {
		t.Fatalf("the failed room holds %v and refuses with %v, want a cause its ErrServiceUnavailable refusal wraps", failure.cause, failure.refusal)
	}
	switch row.kind {
	case roomLoadStoreFails, roomLoadRoomFailsInLoad:
		if failure.cause != fault.err {
			t.Fatalf("the failed room holds %v, want the controlled failure itself", failure.cause)
		}
		return "the controlled failure itself"
	case roomLoadStorePanics:
		if want := "panic: " + fault.panicValue; failure.cause.Error() != want {
			t.Fatalf("the failed room holds %q, want LoadDoc's recovery %q", failure.cause, want)
		}
		return "LoadDoc's recovery, reading panic: and the panic's value"
	default:
		if !errors.Is(failure.cause, crdt.ErrInvalidUpdate) {
			t.Fatalf("the failed room holds %v, want the decode's crdt.ErrInvalidUpdate", failure.cause)
		}
		return "the decode's crdt.ErrInvalidUpdate"
	}
}

// loggedLines is each line of lines that holds msg, after its time.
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

// pinnedYgo names the ygo module this test binary was built with, the replacement go.mod pins
// where one stands, so each build's report names the ygo whose answer it recorded.
func pinnedYgo() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown: the binary carries no build information"
	}
	for _, module := range info.Deps {
		if module.Path != "github.com/reearth/ygo" {
			continue
		}
		if module.Replace != nil {
			module = module.Replace
		}
		return fmt.Sprintf("%s@%s %s", module.Path, module.Version, module.Sum)
	}
	return "unknown: the build information lists no ygo"
}
