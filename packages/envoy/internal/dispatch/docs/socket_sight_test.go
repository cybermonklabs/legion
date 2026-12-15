package docs

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person is let into a document's room only while they see the document. To a full member a
// private project's access list does not name, its document's room answers exactly as a room
// nobody holds, and an open socket closes with contracts.DocumentAdmissionRevokedCloseCode once an
// access change takes the room from its person: the project turned private, announced, or its list
// no longer naming them, which a live window's re-check finds unannounced. While no project is
// private, neither an admission, an access change's rechecks nor a live window's re-check reads
// anything of the document's sight, and the rechecks resolve nobody's viewer; once one is, every
// round of rechecks resolves what a person sees once for all of their sockets.
func TestTheDocumentSocketAnswersAHiddenRoomAsMissing(t *testing.T) {
	t.Parallel()
	const outsider, listed = "outsider@example.com", "listed@example.com"
	database := storetest.Open(t)
	recorder := &storetest.StatementRecorder{}
	hidden := createDocuments(t, database, 1)[0]
	traced := storetest.TracedStore(t, database, recorder)
	watch := access.NewPrivateWatch(traced.Pool)
	service, server := newSightService(t, traced, watch)
	rechecked := make(chan string, 64)
	service.afterAccessRecheck = func(room string) { rechecked <- room }
	resolve, sight := access.Marker+"VisibleProjectsSQL */", access.Marker+"DocumentClause */"

	public := admitSocketAs(t, server.URL, hidden, outsider, "the outsider's first socket while no project is private")
	publicAgain := admitSocketAs(t, server.URL, hidden, outsider, "the outsider's second socket while no project is private")
	listedPublic := admitSocketAs(t, server.URL, hidden, listed, "the listed person's first socket while no project is private")
	statements := recorder.Statements()
	if !slices.ContainsFunc(statements, statementHolds(resolve)) {
		t.Fatalf("no statement of the admissions resolved what their person sees (%q) among the %d recorded, so the recorder is blind to the admission and finding no read of the document's sight proves nothing", resolve, len(statements))
	}
	if slices.ContainsFunc(statements, statementHolds(sight)) {
		t.Fatalf("the admission of a person who sees every row read the document's sight (%q), want no statement", sight)
	}
	if asked := service.recheckSocketsHeldToRows(); asked != 0 {
		t.Fatalf("a live window's re-check with no project private asked %d of the 3 sockets to read their room again, want none: each was admitted under a viewer that sees every row", asked)
	}
	watch.Moved()
	roundFrom := len(recorder.Statements())
	service.AccessChanged()
	for range 3 {
		testwait.Receive(t, "the recheck of each of the 3 sockets after an access change while no project is private", rechecked)
	}
	if resolved := countHolding(recorder.Statements()[roundFrom:], resolve); resolved != 0 {
		t.Fatalf("an access change while no project is private resolved what a person sees %d times for 3 sockets whose viewers saw every row, want none", resolved)
	}

	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into project_access (project_key, principal_kind, principal, added_by)
		values ('DOC', 'person', $1, '{"kind":"user","id":"alice"}')
	`, listed); err != nil {
		t.Fatalf("list %s on the document's project: %v", listed, err)
	}
	changedFrom := len(recorder.Statements())
	watch.Moved()
	service.AccessChanged()
	for range 3 {
		testwait.Receive(t, "the recheck of each of the 3 sockets after the access change", rechecked)
	}
	requireAccessRevoked(t, public, "the outsider's first socket once the document's project turned private")
	requireAccessRevoked(t, publicAgain, "the outsider's second socket once the document's project turned private")
	if resolved := countHolding(recorder.Statements()[changedFrom:], resolve); resolved != 2 {
		t.Fatalf("the rechecks of the 3 sockets of 2 people after one access change resolved what a person sees %d times, want twice: once a person", resolved)
	}

	admissionsFrom := len(recorder.Statements())
	missingStatus, missingBody := refusalAs(t, server.URL, uuid.NewString(), outsider, "the outsider's socket to a room no document holds")
	if missingStatus != http.StatusNotFound {
		t.Fatalf("a room no document holds was refused %d %q, want 404", missingStatus, missingBody)
	}
	hiddenStatus, hiddenBody := refusalAs(t, server.URL, hidden, outsider, "the outsider's socket to the private project's document")
	if hiddenStatus != missingStatus || hiddenBody != missingBody {
		t.Fatalf("the private project's document was refused %d %q to a person its list does not name, want %d %q, as a room no document holds is",
			hiddenStatus, hiddenBody, missingStatus, missingBody)
	}
	if !slices.ContainsFunc(recorder.Statements()[admissionsFrom:], statementHolds(sight)) {
		t.Fatalf("the admissions of a person who does not see every row read no document's sight (%q), so finding none for the person who did proves nothing", sight)
	}

	onList := admitSocketAs(t, server.URL, hidden, listed, "the listed person's second socket, opened while the project is private")
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'public' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project public again: %v", err)
	}
	publicFrom := len(recorder.Statements())
	watch.Moved()
	service.AccessChanged()
	for range 2 {
		testwait.Receive(t, "the recheck of each of the listed person's 2 sockets once no project is private", rechecked)
	}
	if resolved := countHolding(recorder.Statements()[publicFrom:], resolve); resolved != 0 {
		t.Fatalf("an access change once the last private project turned public resolved what a full member sees %d times for their 2 sockets admitted while it was private, want none", resolved)
	}
	if asked := service.recheckSocketsHeldToRows(); asked != 0 {
		t.Fatalf("a live window's re-check once no project is private asked %d sockets to read their room again, want none", asked)
	}
	if _, err := database.Pool.Exec(ctx, `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private again: %v", err)
	}
	watch.Moved()
	service.AccessChanged()
	for range 2 {
		testwait.Receive(t, "the recheck of each of the listed person's 2 sockets once the project is private again", rechecked)
	}
	tickFrom := len(recorder.Statements())
	if _, err := database.Pool.Exec(ctx, `delete from project_access where project_key = 'DOC' and principal = $1`, listed); err != nil {
		t.Fatalf("take %s off the document's project's list: %v", listed, err)
	}
	if asked := service.recheckSocketsHeldToRows(); asked != 2 {
		t.Fatalf("a live window's re-check while a project is private asked %d sockets to read their room again, want the listed person's 2", asked)
	}
	requireAccessRevoked(t, listedPublic, "the listed person's first socket once the list no longer names them, unannounced")
	requireAccessRevoked(t, onList, "the listed person's second socket once the list no longer names them, unannounced")
	if resolved := countHolding(recorder.Statements()[tickFrom:], resolve); resolved != 1 {
		t.Fatalf("a live window's rechecks of one person's 2 sockets resolved what that person sees %d times, want once", resolved)
	}
}

// An access change that takes a room from its person while their socket's admission runs - after
// the admission read what they see, before the socket is held where the change would ask it - is
// read again before the admission gives any other answer and before anything of the room is sent:
// the socket is answered exactly as a room nobody holds, and nothing is upgraded, whether the room
// would have been joined or refused for its schema. The change is made, once, through the
// admission's hook each row names.
func TestASocketWhoseRoomTurnsHiddenDuringItsAdmissionIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// outsideSchema stores a tree only the renderer refuses, so the admission would answer it
		// with the schema's close.
		outsideSchema bool
		arm           func(service *Service, hide func(room string))
	}{
		{"a change once the document is admitted", false, func(service *Service, hide func(string)) { service.afterSocketAdmitted = hide }},
		{"a change before a document outside the schema is read", true, func(service *Service, hide func(string)) { service.afterSocketIssueRead = hide }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const outsider = "outsider@example.com"
			database := storetest.Open(t)
			hidden := createDocuments(t, database, 1)[0]
			if row.outsideSchema {
				if err := AppendRenderOnlySchemaViolationForTest(context.Background(), database, hidden); err != nil {
					t.Fatal(err)
				}
			}
			service, server := newTestServiceInstance(t, database)
			var hid atomic.Bool
			row.arm(service, func(room string) {
				if room != hidden || hid.Swap(true) {
					return
				}
				if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
					t.Errorf("make the document's project private inside the socket's admission: %v", err)
					return
				}
				service.AccessChanged()
			})

			hiddenStatus, hiddenBody := refusalAs(t, server.URL, hidden, outsider, "the outsider's socket whose room turned hidden during its admission")
			if !hid.Load() {
				t.Fatalf("the socket's admission never reached the hook that hides its room (refused %d %q before it), so nothing here is tested", hiddenStatus, hiddenBody)
			}
			missingStatus, missingBody := refusalAs(t, server.URL, uuid.NewString(), outsider, "the outsider's socket to a room no document holds")
			if missingStatus != http.StatusNotFound {
				t.Fatalf("a room no document holds was refused %d %q, want 404", missingStatus, missingBody)
			}
			if hiddenStatus != missingStatus || hiddenBody != missingBody {
				t.Fatalf("the socket whose room turned hidden during its admission was refused %d %q, want %d %q, as a room no document holds is",
					hiddenStatus, hiddenBody, missingStatus, missingBody)
			}
		})
	}
}

// An access change that takes a room from its person while one of the admission's reads after the
// socket is held runs - the retirement's, and the live fleet's, which authorize takes from the
// admission rather than reading it itself - is read again after the last of them, whatever they
// answered: the socket is answered 404, as a room nobody holds, and is never handed to ygo, whose
// answer to a socket context ended before its upgrade would be its own 401. The change is made at
// the start of the row's read (storetest.StatementGate), armed in the admission's hook just before
// the socket is held (afterSocketAdmitted), so the read it stops at is that admission's.
func TestASocketWhoseRoomTurnsHiddenAsItsLastReadsRunIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		read func(data pgx.TraceQueryStartData, room string) bool
	}{
		{"the retirement's read", isRetirementReadOf},
		{"the live fleet's read", func(data pgx.TraceQueryStartData, _ string) bool {
			return strings.Contains(data.SQL, "schema_version, schema_creatable, embedder_identity")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const outsider = "outsider@example.com"
			database := storetest.Open(t)
			gate := storetest.NewStatementGate()
			hidden := createDocuments(t, database, 1)[0]
			service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, gate))
			var hid atomic.Bool
			service.afterSocketAdmitted = func(room string) {
				if room != hidden {
					return
				}
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return row.read(data, hidden)
				}, func(context.Context, *pgx.Conn) {
					hid.Store(true)
					if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
						t.Errorf("make the document's project private as %s runs: %v", row.name, err)
						return
					}
					service.AccessChanged()
				})
			}

			hiddenStatus, hiddenBody := refusalAs(t, server.URL, hidden, outsider, "the outsider's socket whose room turned hidden at "+row.name)
			if !hid.Load() {
				t.Fatalf("the admission never ran %s (refused %d %q before it), so nothing here is tested", row.name, hiddenStatus, hiddenBody)
			}
			missingStatus, missingBody := refusalAs(t, server.URL, uuid.NewString(), outsider, "the outsider's socket to a room no document holds")
			if missingStatus != http.StatusNotFound {
				t.Fatalf("a room no document holds was refused %d %q, want 404", missingStatus, missingBody)
			}
			if hiddenStatus != missingStatus || hiddenBody != missingBody {
				t.Fatalf("the socket whose room turned hidden at %s was refused %d %q, want %d %q, as a room no document holds is",
					row.name, hiddenStatus, hiddenBody, missingStatus, missingBody)
			}
		})
	}
}

// An access change heard while the admission reads again what its person sees, once that read's
// statement has taken its snapshot, is one that read could not see, so the admission reads again
// until a read spans no change (refuseLost): the socket is answered 404, as a room nobody holds, and
// never handed to ygo. A change that moves nothing comes at the start of the retirement's read,
// once the socket is held, so the admission's last read of what the person sees runs after it; the
// change that hides the room comes at the end of that read's resolve (storetest.CommitBetweenReads),
// after its snapshot.
func TestAnAccessChangeHeardWhileTheLastSightReadRunsIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	between := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL */")
	hidden := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, multitracer.New(gate, between)))
	var moved atomic.Bool
	service.afterSocketAdmitted = func(room string) {
		if room != hidden {
			return
		}
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return isRetirementReadOf(data, hidden)
		}, func(context.Context, *pgx.Conn) {
			moved.Store(true)
			between.Arm(func() {
				if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
					t.Errorf("make the document's project private once the last read of sight took its snapshot: %v", err)
					return
				}
				service.AccessChanged()
			})
			service.AccessChanged()
		})
	}

	hiddenStatus, hiddenBody := refusalAs(t, server.URL, hidden, outsider, "the outsider's socket whose room turned hidden while its last read of sight ran")
	if !moved.Load() || !between.Fired() {
		t.Fatalf("the change that moves nothing came %t and the one that hides the room %t (refused %d %q), want both, or nothing here is tested",
			moved.Load(), between.Fired(), hiddenStatus, hiddenBody)
	}
	missingStatus, missingBody := refusalAs(t, server.URL, uuid.NewString(), outsider, "the outsider's socket to a room no document holds")
	if missingStatus != http.StatusNotFound {
		t.Fatalf("a room no document holds was refused %d %q, want 404", missingStatus, missingBody)
	}
	if hiddenStatus != missingStatus || hiddenBody != missingBody {
		t.Fatalf("the socket whose room turned hidden while its last read of sight ran was refused %d %q, want %d %q, as a room no document holds is",
			hiddenStatus, hiddenBody, missingStatus, missingBody)
	}
}

// An access change that takes a room from its person while ygo loads the room - after the
// admission's last read of what the person sees, before ygo answers - is read again at ygo's first
// answer, the upgrade (upgradeWriter): the socket is answered 404 with the body a room nobody holds
// gets, byte for byte, and is never upgraded. The change is made at the start of the load's read of
// the document's retired clients (readRetiredClients, storetest.StatementGate), armed in the
// admission's hook just before the socket is held (afterSocketAdmitted); no room of the document
// is resident (createDocuments), so this socket's request is what loads it.
func TestASocketWhoseRoomTurnsHiddenAsItsRoomLoadsIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	hidden := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, gate))
	hid := hideAsRoomLoads(t, database, service, gate, hidden)

	hiddenStatus, hiddenBody := refusalAs(t, server.URL, hidden, outsider, "the outsider's socket whose room turned hidden as it loaded")
	if !hid.Load() {
		t.Fatalf("the room's load never read the document's retired clients (refused %d %q before it), so nothing here is tested", hiddenStatus, hiddenBody)
	}
	missingStatus, missingBody := refusalAs(t, server.URL, uuid.NewString(), outsider, "the outsider's socket to a room no document holds")
	if missingStatus != http.StatusNotFound {
		t.Fatalf("a room no document holds was refused %d %q, want 404", missingStatus, missingBody)
	}
	if hiddenStatus != missingStatus || hiddenBody != missingBody {
		t.Fatalf("the socket whose room turned hidden as it loaded was refused %d %q, want %d %q, as a room no document holds is",
			hiddenStatus, hiddenBody, missingStatus, missingBody)
	}
}

// A request that is no websocket handshake reaches ygo's upgrade too, whose refusal sets a header
// of gorilla's own (Sec-Websocket-Version) before its answer: once an access change took the room
// from the person while ygo loaded it, the answer is still the missing room's 404, its headers
// included. The change is made as TestASocketWhoseRoomTurnsHiddenAsItsRoomLoadsIsAnsweredAsMissing
// makes it.
func TestAPlainRequestWhoseRoomTurnsHiddenAsItsRoomLoadsIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	hidden := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, gate))
	hid := hideAsRoomLoads(t, database, service, gate, hidden)

	answer := func(room, what string) (int, http.Header, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodGet, server.URL+"/ws/doc/"+room, nil)
		if err != nil {
			t.Fatalf("%s: build the request: %v", what, err)
		}
		request.Header.Set("X-Dispatch-User", outsider)
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			t.Fatalf("%s: read the answer's body: %v", what, err)
		}
		response.Header.Del("Date")
		return response.StatusCode, response.Header, string(body)
	}
	hiddenStatus, hiddenHeader, hiddenBody := answer(hidden, "the outsider's plain request whose room turned hidden as it loaded")
	if !hid.Load() {
		t.Fatalf("the room's load never read the document's retired clients (answered %d %q before it), so nothing here is tested", hiddenStatus, hiddenBody)
	}
	missingStatus, missingHeader, missingBody := answer(uuid.NewString(), "the outsider's plain request to a room no document holds")
	if missingStatus != http.StatusNotFound {
		t.Fatalf("a room no document holds was answered %d %q, want 404", missingStatus, missingBody)
	}
	if hiddenStatus != missingStatus || hiddenBody != missingBody || !maps.EqualFunc(hiddenHeader, missingHeader, slices.Equal[[]string]) {
		t.Fatalf("the plain request whose room turned hidden as it loaded was answered %d %v %q, want %d %v %q, as a room no document holds is",
			hiddenStatus, hiddenHeader, hiddenBody, missingStatus, missingHeader, missingBody)
	}
}

// hideAsRoomLoads arms gate, in service's admission hook just before a socket of room is held
// (afterSocketAdmitted), to make the document's project private and announce it at the start of
// the room's load's read of the document's retired clients (readRetiredClients), and answers
// whether it has. No room of the document may be resident, so the socket's request is what loads
// it.
func hideAsRoomLoads(t *testing.T, database *store.Store, service *Service, gate *storetest.StatementGate, room string) *atomic.Bool {
	t.Helper()
	hid := &atomic.Bool{}
	service.afterSocketAdmitted = func(admitted string) {
		if admitted != room {
			return
		}
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "select client from doc_retired_clients where artifact_id = $1") &&
				len(data.Args) == 1 && data.Args[0] == room
		}, func(context.Context, *pgx.Conn) {
			hid.Store(true)
			if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
				t.Errorf("make the document's project private as the room loads: %v", err)
				return
			}
			service.AccessChanged()
		})
	}
	return hid
}

// An announcement heard while ygo loads the room, with no project private, costs the socket of a
// full member no read of what that person sees: the judgment at ygo's first answer (refuseLost)
// and the recheck the announcement asks (stillReads) each take the private watch's one read for
// that announcement, and the socket is admitted. The announcement is made at the start of the
// load's read of the document's retired clients (storetest.StatementGate), armed in the
// admission's hook just before the socket is held (afterSocketAdmitted).
func TestAnAnnouncementDuringTheRoomLoadWhileNoProjectIsPrivateResolvesNobody(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	recorder := &storetest.StatementRecorder{}
	hidden := createDocuments(t, database, 1)[0]
	traced := storetest.TracedStore(t, database, multitracer.New(gate, recorder))
	watch := access.NewPrivateWatch(traced.Pool)
	service, server := newSightService(t, traced, watch)
	rechecked := make(chan string, 8)
	service.afterAccessRecheck = func(room string) { rechecked <- room }
	var from atomic.Int64
	var announced atomic.Bool
	service.afterSocketAdmitted = func(room string) {
		if room != hidden {
			return
		}
		gate.Arm(func(data pgx.TraceQueryStartData) bool {
			return strings.Contains(data.SQL, "select client from doc_retired_clients where artifact_id = $1") &&
				len(data.Args) == 1 && data.Args[0] == hidden
		}, func(context.Context, *pgx.Conn) {
			from.Store(int64(len(recorder.Statements())))
			announced.Store(true)
			watch.Moved()
			service.AccessChanged()
		})
	}

	admitSocketAs(t, server.URL, hidden, outsider, "the outsider's socket whose room load an announcement overtook")
	if !announced.Load() {
		t.Fatal("the room's load never read the document's retired clients, so no announcement came during it and nothing here is tested")
	}
	testwait.Receive(t, "the outsider's socket's recheck of the announcement", rechecked)
	resolve := access.Marker + "VisibleProjectsSQL */"
	if resolved := countHolding(recorder.Statements()[from.Load():], resolve); resolved != 0 {
		t.Fatalf("an announcement during the room's load, with no project private, resolved what a full member sees %d times, want none", resolved)
	}
}

// A page that leaves while an access judgment asked of its socket waits on a stalled read does not
// hold the socket's handler: the read side's end stops the socket's end (socketEnd.stop), which
// drops the frame ygo's writer was holding for the judgment, so ygo's teardown, which waits for
// that writer, ends, and the handler returns while the judgment's read is still held. The read is
// held at its start (storetest.StatementGate) until the test lets it go or its context ends, as a
// stalled statement ends at its context's cancel.
func TestAPageThatLeavesIsNotHeldByAPendingAccessJudgment(t *testing.T) {
	// Not parallel: it holds the handler to returning within leftPageReturnBound of the page's
	// leaving, a wall-clock bound the parallel tests' load could make it miss.
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	hidden := createDocuments(t, database, 1)[0]
	service, _ := newTestServiceInstance(t, storetest.TracedStore(t, database, gate))
	held := make(chan struct{}, 8)
	service.afterFrameHeld = func(room string) {
		if room == hidden {
			select {
			case held <- struct{}{}:
			default:
			}
		}
	}
	returned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(w, r)
		close(returned)
	}))
	testcleanup.Add(t, server.Close)
	connection := admitSocketAs(t, server.URL, hidden, outsider, "the outsider's socket while no project is private")
	requireRoomServes(t, connection, hidden, "the outsider's socket before the access change")

	if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	stopped, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	testcleanup.Add(t, func() { released.Do(func() { close(release) }) })
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL */")
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(stopped)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	service.AccessChanged()
	testwait.Receive(t, "the recheck's read of what the outsider sees, held at its start", stopped)
	sendSyncStep1(t, connection, hidden)
	testwait.Receive(t, "the room's answer to the page's request, held for the judgment", held)

	_ = connection.Close()
	requireReturnsWithin(t, returned, leftPageReturnBound, "the page left", "a writer waits on the judgment (socketEnd.stop never ran)")
}

// leftPageReturnBound is how long after its page leaves the test above gives the socket's handler
// to return: far longer than the teardown takes, and far shorter than the production write
// deadline (peerWriteTimeout), which would otherwise end the wait of a frame no stop reached.
const leftPageReturnBound = 10 * time.Second

// judgmentWriteBound is the span the test below gives ygo's deadline on each write to a socket
// (Deps.PeerWriteDeadline), which also bounds how long a frame waits on an access judgment
// (socketEnd.awaitJudgments), and refusedPageReturnBound how long after the page's refused frame
// it gives the socket's handler to return: that deadline, counted from the held write's start,
// which came before the frame, and a margin for the teardown.
const (
	judgmentWriteBound     = 3 * time.Second
	refusedPageReturnBound = judgmentWriteBound + 10*time.Second
)

// A page whose read loop gorilla ends on a frame it refuses - one the page left unmasked, which
// the awareness filter passes through unread - while an access judgment asked of its socket waits
// on a stalled read does not hold the socket's handler past its write's deadline: that read loop
// ends through none of the paths that stop the socket's end, and ygo's teardown waits for its
// writer, whose frame is held for the judgment until the deadline drops it and closes the socket as
// unjudged, which ends the stalled read too. The read is held at its start
// (storetest.StatementGate) until the test lets it go or its context ends, as a stalled statement
// ends at its context's cancel.
func TestAPageGorillaRefusesIsNotHeldPastItsWriteDeadlineByAPendingAccessJudgment(t *testing.T) {
	// Not parallel: it holds every write to its socket to judgmentWriteBound and the handler to
	// returning within refusedPageReturnBound of the page's refused frame, wall-clock bounds the
	// parallel tests' load could make it miss.
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	hidden := createDocuments(t, database, 1)[0]
	deps := testServiceDeps(storetest.TracedStore(t, database, gate))
	deps.Settle, deps.PeerWriteDeadline = time.Hour, clock.DeadlineAt(time.Now().Add(judgmentWriteBound), true)
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	held := make(chan struct{}, 8)
	service.afterFrameHeld = func(room string) {
		if room == hidden {
			select {
			case held <- struct{}{}:
			default:
			}
		}
	}
	returned := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(w, r)
		close(returned)
	}))
	testcleanup.Add(t, server.Close)
	connection := admitSocketAs(t, server.URL, hidden, outsider, "the outsider's socket while no project is private")
	requireRoomServes(t, connection, hidden, "the outsider's socket before the access change")

	if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	stopped, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	testcleanup.Add(t, func() { released.Do(func() { close(release) }) })
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL */")
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(stopped)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	service.AccessChanged()
	testwait.Receive(t, "the recheck's read of what the outsider sees, held at its start", stopped)
	sendSyncStep1(t, connection, hidden)
	testwait.Receive(t, "the room's answer to the page's request, held for the judgment", held)

	// A final binary frame of one byte with no mask, which gorilla refuses as "bad MASK".
	if _, err := connection.NetConn().Write([]byte{0x82, 0x01, 0x00}); err != nil {
		t.Fatalf("send the page's unmasked frame: %v", err)
	}
	requireReturnsWithin(t, returned, refusedPageReturnBound, "the page's refused frame, past the write deadline,", "awaitJudgments has no bound")
}

// requireReturnsWithin fails t naming cause unless returned closes within bound of now, after
// what happened last (after). The tests above prove their handler's return by the order of events,
// with the judgment's read still held; the bound makes a missing fix fail by naming it rather than
// at the test binary's deadline.
func requireReturnsWithin(t *testing.T, returned <-chan struct{}, bound time.Duration, after, cause string) {
	t.Helper()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-returned:
	case <-timer.C:
		t.Fatalf("the handler is still running %s after %s while the access judgment's read is held: %s", bound, after, cause)
	}
}

// socketEvent is what a test's reader of a document socket meets: a frame the server let out (held
// false), a frame held by the socket's end for an access judgment (held true, from the service's
// hook), or the socket's end (err).
type socketEvent struct {
	held    bool
	message []byte
	err     error
}

// No frame of the document goes out to a socket while an access judgment asked of it is
// unanswered: an answer to the page's request for the document, written while the recheck's read
// of what the person sees is held at its start (storetest.StatementGate), waits (afterFrameHeld),
// and once that judgment takes the room it is dropped and the socket's first frame is the close
// with contracts.DocumentAdmissionRevokedCloseCode.
func TestNoDocumentFrameOvertakesAnAccessJudgmentItsSocketAwaits(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	hidden := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, gate))
	events := make(chan socketEvent, 64)
	service.afterFrameHeld = func(room string) {
		if room == hidden {
			events <- socketEvent{held: true}
		}
	}
	connection := admitSocketAs(t, server.URL, hidden, outsider, "the outsider's socket while no project is private")
	requireRoomServes(t, connection, hidden, "the outsider's socket before the access change")

	if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
		t.Fatalf("make the document's project private: %v", err)
	}
	stopped, release := make(chan struct{}), make(chan struct{})
	var released sync.Once
	testcleanup.Add(t, func() { released.Do(func() { close(release) }) })
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL */")
	}, func(context.Context, *pgx.Conn) {
		close(stopped)
		<-release
	})
	service.AccessChanged()
	testwait.Receive(t, "the recheck's read of what the outsider sees, held at its start", stopped)

	_ = connection.SetReadDeadline(socketDeadline(t))
	go func() {
		for {
			_, message, err := connection.ReadMessage()
			events <- socketEvent{message: message, err: err}
			if err != nil {
				return
			}
		}
	}()
	sendSyncStep1(t, connection, hidden)
	if first := testwait.Receive(t, "the room's answer to the page's request, held or let out", events); !first.held {
		t.Fatalf("while the access judgment was unanswered the socket met %q (%v) before any frame was held, want the room's answer held", first.message, first.err)
	}
	released.Do(func() { close(release) })
	for {
		event := testwait.Receive(t, "the socket's end once the judgment took the room", events)
		if event.held {
			continue
		}
		var closed *gws.CloseError
		if event.err == nil {
			t.Fatalf("the socket was sent %q once the judgment took the room, want no frame of the document before the close", event.message)
		}
		if !errors.As(event.err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
			t.Fatalf("the socket ended with %v once the judgment took the room, want a close with %d", event.err, contracts.DocumentAdmissionRevokedCloseCode)
		}
		return
	}
}

// isRetirementReadOf matches the admission's read of whether the document room is retired
// (documentRetired).
func isRetirementReadOf(data pgx.TraceQueryStartData, room string) bool {
	return strings.Contains(data.SQL, "from artifact_retirements r where r.artifact_id = a.id) from artifacts a where a.id = $1") &&
		len(data.Args) == 1 && data.Args[0] == room
}

// An access change that takes a room from its person while the delete fence reads the document's
// count of deletes (admitDeleteFence) is read again before the fence answers: a page that read the
// document before a delete since restored is answered 404, as a room nobody holds, and not with the
// delete's close. The change is made at the start of that read (storetest.StatementGate): no room
// of the document is resident (documentOfIssue), so the first such read once the gate is armed is
// the fence's.
func TestASocketWhoseRoomTurnsHiddenAsItsDeleteFenceReadsIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, gate))
	hidden := documentOfIssue(t, database, service, 1)
	markDocumentDeleted(t, database, "DOC-1", hidden)
	if err := restoreDocument(context.Background(), database, "DOC-1", hidden); err != nil {
		t.Fatal(err)
	}
	var hid atomic.Bool
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "coalesce(d.delete_count, 0)")
	}, func(context.Context, *pgx.Conn) {
		hid.Store(true)
		if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
			t.Errorf("make the document's project private as the delete fence reads: %v", err)
			return
		}
		service.AccessChanged()
	})

	hiddenStatus, hiddenBody := refusalAt(t, countedSocketURL(server.URL, hidden, "0"), outsider, "the outsider's page that read the document before its delete")
	if !hid.Load() {
		t.Fatalf("the delete fence never read the document's count of deletes (refused %d %q before it), so nothing here is tested", hiddenStatus, hiddenBody)
	}
	missingStatus, missingBody := refusalAs(t, server.URL, uuid.NewString(), outsider, "the outsider's socket to a room no document holds")
	if missingStatus != http.StatusNotFound {
		t.Fatalf("a room no document holds was refused %d %q, want 404", missingStatus, missingBody)
	}
	if hiddenStatus != missingStatus || hiddenBody != missingBody {
		t.Fatalf("the page whose room turned hidden as the delete fence read was refused %d %q, want %d %q, as a room no document holds is",
			hiddenStatus, hiddenBody, missingStatus, missingBody)
	}
}

// newSightService is a document service on database whose access changes' rechecks ask watch
// whether any project is private (Deps.PrivateWatch), served for the test's browsers, and shut down
// when the test ends.
func newSightService(t *testing.T, database *store.Store, watch *access.PrivateWatch) (*Service, *httptest.Server) {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Settle, deps.PrivateWatch = time.Hour, watch
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, newTestServer(t, service)
}

// countHolding is how many of statements hold fragment.
func countHolding(statements []string, fragment string) int {
	count := 0
	for _, sql := range statements {
		if strings.Contains(sql, fragment) {
			count++
		}
	}
	return count
}

// statementHolds matches a statement whose SQL holds fragment.
func statementHolds(fragment string) func(string) bool {
	return func(sql string) bool { return strings.Contains(sql, fragment) }
}

// admitSocketAs opens id's document socket as login's browser and returns it once the room has
// sent the first frame of its sync, so the socket's admission is done.
func admitSocketAs(t *testing.T, serverURL, id, login, what string) *gws.Conn {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, id), http.Header{"X-Dispatch-User": []string{login}})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("%s: the socket was refused (%s: %v), want it admitted", what, status, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(socketDeadline(t))
	if _, message, err := connection.ReadMessage(); err != nil {
		t.Fatalf("%s: the socket's first frame = %q (%v), want the room's sync", what, message, err)
	}
	_ = connection.SetReadDeadline(time.Time{})
	return connection
}

// refusalAs opens id's document socket as login's browser, requires it refused before any upgrade
// and answers the refusal's status and body (refusalAt).
func refusalAs(t *testing.T, serverURL, id, login, what string) (int, string) {
	t.Helper()
	return refusalAt(t, socketURL(serverURL, id), login, what)
}

// refusalAt opens the document socket at url as login's browser, requires it refused before any
// upgrade and answers the refusal's status and body.
func refusalAt(t *testing.T, url, login, what string) (int, string) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(url, http.Header{"X-Dispatch-User": []string{login}})
	if err == nil {
		leaveDocument(connection)
		t.Fatalf("%s: the socket was admitted, want it refused", what)
	}
	if response == nil {
		t.Fatalf("%s: the dial failed with no response (%v), want a refusal", what, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatalf("%s: read the refusal's body: %v", what, readErr)
	}
	return response.StatusCode, string(body)
}

// requireAccessRevoked requires the server to close connection with
// contracts.DocumentAdmissionRevokedCloseCode and its reason, waiting for the close as long as the
// test binary's deadline lets it.
func requireAccessRevoked(t *testing.T, connection *gws.Conn, what string) {
	t.Helper()
	err := awaitServerClose(t, connection, what)
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode || closed.Text != contracts.DocumentAdmissionRevokedCloseReason {
		t.Fatalf("%s ended with %v, want a close with %d %q", what, err, contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason)
	}
}
