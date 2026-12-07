package docs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A follower is a document socket opened on the follow route, the document socket's URL with
// contracts.DocumentFollowSocketSuffix: it reads the room's live
// edits and writes nothing, it is answered contracts.DocumentFollowSocketScope whatever token it
// sends, and it changes no attribution. The readers of the room's record that decide presence
// keep it as they keep every socket (the awareness relay, the unused check, the caps), and the
// readers that decide who wrote what pass over it (the edit's credit, the share answer, the
// composer a mark's author holds open). A plain read-only socket, one that follows nothing,
// keeps the credit it had before followers existed.

// newDocumentRoutes serves service's two document socket routes as the api mounts them
// (api/server.go): GET /ws/doc/{room}, an editor's or a reader's socket, through ServeHTTP, and
// the same path with contracts.DocumentFollowSocketSuffix, a follower's, through
// ServeFollowHTTP, until the test ends.
func newDocumentRoutes(t *testing.T, service *Service) *httptest.Server {
	t.Helper()
	routes := http.NewServeMux()
	routes.HandleFunc("GET /ws/doc/{room}", service.ServeHTTP)
	routes.HandleFunc("GET /ws/doc/{room}"+contracts.DocumentFollowSocketSuffix, service.ServeFollowHTTP)
	server := httptest.NewServer(routes)
	testcleanup.Add(t, server.Close)
	return server
}

// pageToken is the token the dashboard's page sends once its document socket opens: its
// schema_version, which an editor's socket admitted writable is answered read-write for
// (authorizeSchemaVersion).
func pageToken() string { return strconv.Itoa(pmdoc.SchemaVersion()) }

// loginHeader names login as the caller of a document socket, as the package's header identity
// reads it.
func loginHeader(login string) http.Header {
	return http.Header{"X-Dispatch-User": []string{login}}
}

// followURL is artifactID's follow socket on serverURL: the document socket's URL with
// contracts.DocumentFollowSocketSuffix, at the schema version the dashboard presents.
func followURL(serverURL, artifactID string) string {
	return "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID + contracts.DocumentFollowSocketSuffix +
		"?schema_version=" + pageToken()
}

// connectFollower opens login's follow socket on artifactID's room through serverURL.
func connectFollower(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	return docstest.Dial(t, followURL(serverURL, artifactID), loginHeader(login), artifactID, crdt.New())
}

// joinFollower opens login's follow socket (connectFollower) and returns once the room has sent it
// the document, as connectBrowser does for a browser.
func joinFollower(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	follower := connectFollower(t, serverURL, artifactID, login)
	if err := follower.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document through %s's follow socket: %v", login, err)
	}
	testwait.Receive(t, "the room to send "+login+"'s follow socket the document", follower.Answers)
	return follower
}

// connectPlainReader opens login's document socket on artifactID's room through serverURL with no
// schema_version: a page that presents no schema is admitted read-only (schemaPageOf), so it is a
// plain read-only socket, one that follows nothing.
func connectPlainReader(t *testing.T, serverURL, artifactID, login string) *docstest.Peer {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/doc/" + artifactID
	return docstest.Dial(t, url, loginHeader(login), artifactID, crdt.New())
}

// requireScope fails unless peer's token, sent, is answered want.
func requireScope(t *testing.T, peer *docstest.Peer, token, want, what string) {
	t.Helper()
	scope, err := peer.AwaitAuthentication(t, token)
	if err != nil || scope != want {
		t.Fatalf("%s was answered %q (%v), want %q", what, scope, err, want)
	}
}

// awaitRegistered waits for service's room records to hold registered connections.
func awaitRegistered(t *testing.T, service *Service, registered int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		held := registeredConnections(service)
		return held, held == registered
	})
}

// requireFollowerKeystrokeDropped has follower type typed over the first paragraph, which its copy
// holds as old, and fails unless the room dropped the keystroke: the room answers one socket's
// frames in order, so once it has answered the ask for its document that follows the keystroke, it
// has dealt with the keystroke. Neither the room, nor the store once the room's appends have
// landed, nor editor's copy may then hold it.
func requireFollowerKeystrokeDropped(t *testing.T, service *Service, follower, editor *docstest.Peer, artifactID, old, typed string) {
	t.Helper()
	askAndAwaitAnswer := func(peer *docstest.Peer, whose string) {
		t.Helper()
		for drained := false; !drained; {
			select {
			case <-peer.Answers:
			default:
				drained = true
			}
		}
		if err := peer.AskForDocument(); err != nil {
			t.Fatalf("ask the room for its document through %s: %v", whose, err)
		}
		testwait.Until(t, "the room to answer "+whose+"'s ask for its document", func() (string, bool) {
			select {
			case <-peer.Answers:
				return "answered", true
			case <-peer.Ended:
				t.Fatalf("the room closed %s (%s) rather than answer its ask", whose, peer.Ending())
			default:
			}
			return "no answer yet", false
		})
	}
	typeOver(t, follower, old, typed)
	askAndAwaitAnswer(follower, "the follow socket")
	if markdown := residentRoomMarkdown(t, service, artifactID); strings.Contains(markdown, typed) {
		t.Fatalf("the room took what the follow socket typed: it holds %q", markdown)
	}
	waitForLandedAppends(t, service, artifactID)
	if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, typed) {
		t.Fatalf("the store took what the follow socket typed: it holds %q", stored)
	}
	askAndAwaitAnswer(editor, "the editor's socket")
	if markdown := peerMarkdown(editor); strings.Contains(markdown, typed) {
		t.Fatalf("what the follow socket typed reached the editor's browser, which holds %q", markdown)
	}
}

// newFollowedDocument is a document of one open issue whose text is "Shared.", seeded and landed,
// served by one process through both document routes (newDocumentRoutes). It answers the
// service, the routes' server, the document and its stored markdown.
func newFollowedDocument(t *testing.T) (*Service, *httptest.Server, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Shared.")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Shared.")
	waitForLandedAppends(t, service, artifactID)
	return service, newDocumentRoutes(t, service), artifactID, storedMarkdown(t, database, artifactID)
}

// The follow route is the document socket's URL with contracts.DocumentFollowSocketSuffix, the
// same query and the same token, and the server answers a follower's token with
// contracts.DocumentFollowSocketScope whatever token it sends: the page's own schema version,
// which an editor's socket of the same page is answered read-write for, or a token no page sends.
// What the follower then types reaches neither the editor's browser nor the store. The route is
// mounted in api (api/server.go), which this package does not import, so
// the docs entry point the route serves, ServeFollowHTTP, is mounted here at the route's path as
// the api mounts it (newDocumentRoutes).
func TestAFollowerSocketIsTheContractsRouteAnsweredItsScope(t *testing.T) {
	t.Parallel()
	service, routes, artifactID, stored := newFollowedDocument(t)
	editor := connectWithScope(t, routes.URL, artifactID, "alice", "read-write", stored)

	for _, sent := range []struct{ what, token string }{
		{what: "the page's own schema version", token: pageToken()},
		{what: "a token no page sends", token: "not-a-schema-version"},
	} {
		follower := connectFollower(t, routes.URL, artifactID, "bob")
		requireScope(t, follower, sent.token, contracts.DocumentFollowSocketScope,
			"a follow socket at "+followURL(routes.URL, artifactID)+" that sent "+sent.what)
		if err := follower.AwaitText(t, peerMarkdown, stored); err != nil {
			t.Fatalf("the follow socket that sent %s: %v", sent.what, err)
		}
		requireFollowerKeystrokeDropped(t, service, follower, editor, artifactID, "Shared.", "Typed by a follower that sent "+sent.what+".")
		follower.Close()
	}
}

// A follow socket is read-only on a document an editor's socket of the same login writes: its
// admission is read-only whatever the issue and the fleet allow, so the room drops what it types
// before it sends any token, and its token is answered read-only, so what it types after is
// dropped too. alice's editor, on the open issue the fleet admits her page to, is admitted
// writable and her keystroke is stored: the document the follower could not write is a writable
// one.
func TestAFollowerSocketIsReadOnlyOnAWritableDocument(t *testing.T) {
	t.Parallel()
	service, routes, artifactID, stored := newFollowedDocument(t)
	editor := connectWithScope(t, routes.URL, artifactID, "alice", "read-write", stored)
	follower := connectFollower(t, routes.URL, artifactID, "alice")
	if err := follower.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("alice's follow socket: %v", err)
	}

	requireFollowerKeystrokeDropped(t, service, follower, editor, artifactID, "Shared.", "Followed before its token.")
	requireScope(t, follower, pageToken(), contracts.DocumentFollowSocketScope, "alice's follow socket, sending her page's token")
	requireFollowerKeystrokeDropped(t, service, follower, editor, artifactID, "Followed before its token.", "Followed after its token.")

	typeOver(t, editor, "Shared.", "Alice typed this.")
	waitForPersistedProofText(t, service.store, artifactID, "Alice typed this.\n")
}

// A follower gets the room's live edits, here across processes: bob's follow socket is task B's
// only socket on the document, and alice edits on task A. Her edit reaches his follower through
// task B's room, which catches up to the head task A stored, and her cursor reaches it through
// the awareness relay, which applies another process's awareness only to a room a reader of this
// process is in (holdsRoomForReaders): both keep the follower as they keep every socket.
func TestAFollowerGetsTheEditorsEdits(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.runRoomSync(t)
	routesB := newDocumentRoutes(t, pair.taskB)
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	follower := connectFollower(t, routesB.URL, pair.artifactID, "bob")
	requireScope(t, follower, pageToken(), contracts.DocumentFollowSocketScope, "bob's follow socket on task B")
	if err := follower.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("bob's follow socket on task B: %v", err)
	}

	editor := connectWithScope(t, pair.serverA.URL, pair.artifactID, "alice", "read-write", stored)
	typeOver(t, editor, "First.", "Alice typed this on task A.")
	if err := follower.AwaitText(t, peerMarkdown, strings.Replace(stored, "First.", "Alice typed this on task A.", 1)); err != nil {
		t.Fatalf("bob's follow socket on task B never got alice's edit on task A: %v", err)
	}
	setAwareness(t, editor, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, follower, holdsAwareness(aliceClient, cursorOf("alice", 1)),
		"alice's cursor on task A reaching bob's follow socket on task B")
}

// A follow socket takes a connection's place and its room's place under the caps, as every
// socket does, and gives both back when it ends. With one room and one connection allowed, bob's
// follower holds both: another document's socket is refused, and so is a second socket of the
// followed document. Once he leaves, his connection's place is free at once, his room idles out
// and frees its place, and another document's socket is admitted.
func TestAFollowerReleasesItsRoomAndConnectionPlaces(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deps := testServiceDeps(database)
	deps.Settle, deps.MaxLiveRooms, deps.MaxDocConnections = time.Hour, 1, 1
	deps.RoomIdleTimeout = 100 * time.Millisecond
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	routes := newDocumentRoutes(t, service)
	ids := createDocuments(t, database, 2)
	followed, other := ids[0], ids[1]

	follower := connectFollower(t, routes.URL, followed, "bob")
	requireScope(t, follower, pageToken(), contracts.DocumentFollowSocketScope, "bob's follow socket")
	if err := follower.AwaitText(t, peerMarkdown, storedMarkdown(t, database, followed)); err != nil {
		t.Fatalf("bob's follow socket: %v", err)
	}
	if figures := service.RoomFigures(); figures.Connections != 1 || figures.ResidentRooms != 1 {
		t.Fatalf("with bob's follow socket open the service holds %d connections and %d rooms, want 1 and 1", figures.Connections, figures.ResidentRooms)
	}
	refuseSocket(t, routes.URL, other, "another document's socket while bob's follower holds the one room place")
	refuseSocket(t, routes.URL, followed, "a second socket of the followed document while bob's follower holds the one connection place")

	follower.Close()
	testwait.Until(t, "bob's follower to give its connection's place back and its room to idle out", func() (RoomFigures, bool) {
		figures := service.RoomFigures()
		return figures, figures.Connections == 0 && figures.ResidentRooms == 0 && registeredConnections(service) == 0
	})
	leaveDocument(admitSocket(t, routes.URL, other, "another document's socket once bob's follower left"))
}

// creditAsk is an ask block a browser's edit adds below the seeded text, whose author the room's
// update observer records from the sockets on the room (observeAskBlocksForUpdate).
const creditAsk = ":::ask{#credit-ask urgency=\"med\" multiple=\"false\"}\nShip it today?\n:::\n"

// newCreditedDocument is a document of two paragraphs, seeded and landed, served by one process
// whose settlement waits an hour, so the credit alice's edit leaves stays where the test reads it.
// It answers the service, the routes' server (newDocumentRoutes), the document and its stored
// markdown.
func newCreditedDocument(t *testing.T) (*Service, *httptest.Server, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	waitForLandedAppends(t, service, artifactID)
	return service, newDocumentRoutes(t, service), artifactID, storedMarkdown(t, database, artifactID)
}

// requireEditCredit fails unless alice's landed edit of artifactID is credited as it reads here:
// the document's pending authors hold alice and, by credited, bob or not; the room's latest edit
// source is last (nil for none); and the ask block her edit added (creditAsk) is owed to asker.
func requireEditCredit(t *testing.T, service *Service, artifactID string, bobCredited bool, last *model.Actor, asker model.Actor) {
	t.Helper()
	pending := actorKeysOf(pendingAuthorRows(t, service.store, artifactID))
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	if !slices.Contains(pending, actorKey(alice)) {
		t.Errorf("the document's pending authors are %q, without alice, who made the edit", pending)
	}
	if credited := slices.Contains(pending, actorKey(bob)); credited != bobCredited {
		t.Errorf("the document's pending authors are %q: bob credited %t, want %t", pending, credited, bobCredited)
	}
	if source := recordLastActor(service, artifactID); (source == nil) != (last == nil) || (source != nil && actorKey(*source) != actorKey(*last)) {
		t.Errorf("the room's latest edit source is %s, want %s", describeActor(source), describeActor(last))
	}
	if owed, recorded := recordedAskAuthors(t, service.store, artifactID)["credit-ask"]; !recorded || actorKey(owed) != actorKey(asker) {
		t.Errorf("the ask block alice's edit added is owed to %+v (recorded %t), want %+v", owed, recorded, asker)
	}
}

// A follower takes no credit for an edit: alice edits with bob's follow socket on the room, and
// ygo does not say which socket sent an update, so the room credits the sockets on it, but not a
// follower, which writes nothing (connectedCreditLocked): alice alone is the edit's pending
// author, the room pins the edit on her as its latest edit source (soleConnectedActor), and the
// ask block her edit added is hers rather than SettlementActor's, which an edit made while two
// people are on the room is owed to (soleConnectedActor, at observeAskBlocksForUpdate).
func TestAFollowerTakesNoCreditForAnEdit(t *testing.T) {
	t.Parallel()
	service, routes, artifactID, stored := newCreditedDocument(t)
	alice := connectWithScope(t, routes.URL, artifactID, "alice", "read-write", stored)
	follower := connectFollower(t, routes.URL, artifactID, "bob")
	if err := follower.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("bob's follow socket: %v", err)
	}
	awaitRegistered(t, service, 2, "alice's editor and bob's follower to be registered on the room")

	editAsBrowser(t, service, artifactID, alice, stored+"\n"+creditAsk)
	waitForLandedAppends(t, service, artifactID)
	aliceActor := model.Actor{Kind: "user", ID: "alice"}
	requireEditCredit(t, service, artifactID, false, &aliceActor, aliceActor)
}

// A plain read-only socket keeps its credit from before followers existed: bob's socket presents no schema, so it is
// admitted read-only and its token is answered read-only, and it follows nothing. alice edits,
// and the room credits both sockets on it, as it credits every socket it cannot tell from the
// sender: both are pending authors, the edit is pinned on neither, and the ask block her edit
// added is SettlementActor's. A follower changes this (TestAFollowerTakesNoCreditForAnEdit); a
// client that joins no room as a follower sees no change.
func TestAReadOnlySocketKeepsItsCreditAsAtMain(t *testing.T) {
	t.Parallel()
	service, routes, artifactID, stored := newCreditedDocument(t)
	alice := connectWithScope(t, routes.URL, artifactID, "alice", "read-write", stored)
	reader := connectPlainReader(t, routes.URL, artifactID, "bob")
	requireScope(t, reader, pageToken(), "readonly", "bob's socket, which presented no schema")
	if err := reader.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("bob's read-only socket: %v", err)
	}
	awaitRegistered(t, service, 2, "alice's editor and bob's read-only socket to be registered on the room")

	editAsBrowser(t, service, artifactID, alice, stored+"\n"+creditAsk)
	waitForLandedAppends(t, service, artifactID)
	requireEditCredit(t, service, artifactID, true, nil, SettlementActor)
}

// A follower takes no credit in the share answer another process asks for: task B's answer names
// the actors on its room (connectedActors), which the asker names as the participants of a write
// the room's state lost (lostWriteParticipants). bob edits on task B and carol follows there; the
// answer names bob alone.
func TestAFollowerTakesNoCreditInAnotherProcessesShareAnswer(t *testing.T) {
	t.Parallel()
	pair := newQueryProcesses(t)
	routesB := newDocumentRoutes(t, pair.taskB)
	pair.openReader(t, routesB, "bob")
	follower := connectFollower(t, routesB.URL, pair.artifactID, "carol")
	if err := follower.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
		t.Fatalf("carol's follow socket on task B: %v", err)
	}
	awaitRegistered(t, pair.taskB, 2, "bob's editor and carol's follower to be registered on task B's room")

	answers, asked, err := pair.taskA.roomQueries.ask(context.Background(), pair.database.Pool, pair.artifactID, roomQueryShare)
	if err != nil || !asked || len(answers) != 1 || !answers[0].holds {
		t.Fatalf("task A's share = %+v, asked %t, %v; want task B's one answer, holding the room", answers, asked, err)
	}
	if named, want := actorKeysOf(answers[0].actors), []string{actorKey(model.Actor{Kind: "user", ID: "bob"})}; !slices.Equal(named, want) {
		t.Fatalf("task B's share answer names %q, want %q: carol only follows", named, want)
	}
}

// newUnrecordedMarkSocketService is newUnrecordedMarkService with document sockets: a service
// whose clock the sweep of unrecorded marks reads is held by the returned age function, with the
// package's header identity, served through both document routes (newDocumentRoutes).
func newUnrecordedMarkSocketService(t *testing.T) (*Service, string, func(age time.Duration), *httptest.Server) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	deps := testServiceDeps(database)
	deps.Settle, deps.UnrecordedMarkTTL = time.Hour, markSweepTTL
	service := New(deps)
	started := time.Now()
	var aged atomic.Int64
	service.now = func() time.Time { return started.Add(time.Duration(aged.Load())) }
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	return service, artifactID, func(age time.Duration) { aged.Store(int64(age)) }, newDocumentRoutes(t, service)
}

// A follower holds no composer open: bob's only socket on the room follows it, so his unrecorded
// marks are no open composer of his (connectedMarkAuthors). Each ages from its first sighting and
// is swept a TTL after it, whichever spelling of bob it carries, as it would be with bob not on
// the room at all (TestSettleSweepsUnrecordedMarksAfterTTL).
func TestAFollowerTakesNoMarkCredit(t *testing.T) {
	t.Parallel()
	service, artifactID, age, routes := newUnrecordedMarkSocketService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	marks := map[string]string{"bob": "bare", "user:bob": "reference"}
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(marks["bob"]), By: pmdoc.Some("bob")}})
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "brown", pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(marks["user:bob"]), By: pmdoc.Some("user:bob")}})
	joinFollower(t, routes.URL, artifactID, "bob")
	awaitRegistered(t, service, 1, "bob's follower to be registered on the room")

	settleCurrentGeneration(t, service, artifactID)
	age(markSweepTTL / 2)
	settleCurrentGeneration(t, service, artifactID)
	for by, id := range marks {
		if !markIsInTheDocument(t, service, artifactID, id) {
			t.Fatalf("the unrecorded mark by %s was swept half a TTL after it was first seen", by)
		}
	}
	age(markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	for by, id := range marks {
		if markIsInTheDocument(t, service, artifactID, id) {
			t.Errorf("the unrecorded mark by %s outlived a TTL from its first sighting: bob's follow socket kept it as his open composer", by)
		}
	}
}

// A follower keeps no departed composer present: bob writes in a composer through his editor's
// socket and follows the document through another. His editor's socket closing is his departure
// (recordMarkAuthorDeparture), though his follower is still on the room, and his mark ages from
// it: it survives a second after the departure, a TTL after the sweep that last saw his editor,
// and goes a TTL after the departure, as it does when his last browser leaves
// (TestAnUnrecordedMarkOutlivesASweepRunJustAfterItsAuthorDropped).
func TestAFollowerKeepsNoDepartedComposerPresent(t *testing.T) {
	t.Parallel()
	service, artifactID, age, routes := newUnrecordedMarkSocketService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("composing"), By: pmdoc.Some("bob")}})
	editor := connectBrowser(t, routes.URL, artifactID, "bob")
	joinFollower(t, routes.URL, artifactID, "bob")
	awaitRegistered(t, service, 2, "bob's editor and his follower to be registered on the room")
	age(markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)

	age(2*markSweepTTL - time.Second)
	editor.Close()
	awaitRegistered(t, service, 1, "bob's editor to leave the room, his follower still on it")
	age(2 * markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark went a second after bob's editor left, a TTL after the sweep that last saw it: his departure beside his follower was not recorded")
	}
	age(3*markSweepTTL - 2*time.Second)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark went a second short of a TTL after bob's editor left")
	}
	age(3*markSweepTTL - time.Second)
	settleCurrentGeneration(t, service, artifactID)
	if markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark outlived a TTL of bob's editor leaving: his follow socket kept his composer present")
	}
}
