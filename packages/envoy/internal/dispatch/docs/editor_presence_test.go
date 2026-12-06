package docs

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Editor presence (editor_presence.go): each process writes one
// document_room_editors row for each distinct actor holding an editing socket on a room it
// holds, and EditorCount counts the people the rows of every process name, or answers that the
// count is not known while a process of an earlier build serves. An editing socket is one that
// has joined its room, was admitted writable, whose latest token answer was not read-only, and
// that does not follow.

// editorRows is what process's document_room_editors rows of artifactID name, each as
// kind:id, sorted.
func editorRows(t *testing.T, database *store.Store, artifactID, process string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select actor_kind || ':' || actor_id from document_room_editors
		where artifact_id = $1 and process = $2 order by 1
	`, artifactID, process)
	if err != nil {
		t.Fatalf("read the editor rows of %s: %v", artifactID, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the editor rows of %s: %v", artifactID, err)
	}
	return named
}

// awaitEditorRows waits for service's own rows of artifactID to name want (kind:id, sorted), for
// the reason what gives.
func awaitEditorRows(t *testing.T, service *Service, artifactID, what string, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: this process's editor rows of %s to name %q", what, artifactID, want), func() ([]string, bool) {
		named := editorRows(t, service.store, artifactID, service.processID)
		return named, slices.Equal(named, want)
	})
}

// describeCount is a count as a reader of the view reads it: null while it is not known.
func describeCount(count *int) string {
	if count == nil {
		return "null"
	}
	return strconv.Itoa(*count)
}

// editorCount is service's EditorCount of artifactID, failing the test on an error.
func editorCount(t *testing.T, service *Service, artifactID string) *int {
	t.Helper()
	count, err := service.EditorCount(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("count the editors of %s: %v", artifactID, err)
	}
	return count
}

// requireEditorCount fails unless service counts want editors of artifactID now (nil: not known).
func requireEditorCount(t *testing.T, service *Service, artifactID string, want *int, what string) {
	t.Helper()
	if got := editorCount(t, service, artifactID); describeCount(got) != describeCount(want) {
		t.Fatalf("%s: the editor count of %s reads %s, want %s", what, artifactID, describeCount(got), describeCount(want))
	}
}

// awaitEditorCount waits for service to count want editors of artifactID (nil: not known).
func awaitEditorCount(t *testing.T, service *Service, artifactID string, want *int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s: the editor count of %s to read %s", what, artifactID, describeCount(want)), func() (string, bool) {
		got := describeCount(editorCount(t, service, artifactID))
		return got, got == describeCount(want)
	})
}

// requireRoomEditors fails unless the set the presence writer writes for artifactID's room on
// service (roomEditors) is want, each as kind:id.
func requireRoomEditors(t *testing.T, service *Service, artifactID, what string, want ...string) {
	t.Helper()
	held := []string{}
	for _, actor := range service.roomEditors(artifactID) {
		held = append(held, actor.Kind+":"+actor.ID)
	}
	slices.Sort(held)
	if !slices.Equal(held, append([]string{}, want...)) {
		t.Fatalf("%s: the editors of the room are %q, want %q", what, held, want)
	}
}

// insertEditorRow writes a document_room_editors row by hand: login editing artifactID on
// process, last seen seenAgo before the database's now().
func insertEditorRow(t *testing.T, database *store.Store, artifactID, process, login string, seenAgo time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into document_room_editors (artifact_id, process, actor_kind, actor_id, seen_at)
		values ($1, $2, 'user', $3, now() - make_interval(secs => $4))
	`, artifactID, process, login, seenAgo.Seconds()); err != nil {
		t.Fatalf("write %s's editor row of process %s: %v", login, process, err)
	}
}

// The heartbeats a server_processes row a test writes by hand stands at, read on the database's
// clock: live, within processes.LiveWindow, or lapsed a second past it.
var (
	liveHeartbeat   = "clock_timestamp()"
	lapsedHeartbeat = fmt.Sprintf("clock_timestamp() - make_interval(secs => %g)", (processes.LiveWindow + time.Second).Seconds())
)

// insertProcessRow registers instance in server_processes by hand as a process of a build whose
// room_editors is roomEditors (processes.RoomEditors for this build, 0 for an earlier build, the
// column's default), its heartbeat at heartbeat, an SQL expression. It takes no owner lock gate
// (owner_lock_protocol 1, this build's).
func insertProcessRow(t *testing.T, database *store.Store, instance string, roomEditors int, heartbeat string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into server_processes (instance, heartbeat_at, owner_lock_protocol, legion_state_intake, room_editors)
		values ($1, `+heartbeat+`, 1, 1, $2)
	`, instance, roomEditors); err != nil {
		t.Fatalf("register process %s at room_editors %d: %v", instance, roomEditors, err)
	}
}

// setHeartbeat stamps instance's server_processes row at heartbeat, an SQL expression.
func setHeartbeat(t *testing.T, database *store.Store, instance, heartbeat string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = `+heartbeat+` where instance = $1`, instance); err != nil {
		t.Fatalf("stamp process %s's heartbeat: %v", instance, err)
	}
}

// deleteProcessRow deregisters instance, as Registration.Deregister does.
func deleteProcessRow(t *testing.T, database *store.Store, instance string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, instance); err != nil {
		t.Fatalf("deregister process %s: %v", instance, err)
	}
}

// connectEditor connects login's browser as cmd/dispatch's editors connect (openEditorAs): at the
// page's schema version, sending no token, which ygo admits with the write access authorize gave
// it. It returns once the browser holds text.
func connectEditor(t *testing.T, serverURL, artifactID, login, text string) *docstest.Peer {
	t.Helper()
	editor := connectPeer(t, serverURL, artifactID, login)
	if err := editor.AwaitText(t, peerMarkdown, text); err != nil {
		t.Fatalf("%s's editor: %v", login, err)
	}
	return editor
}

// newEditedDocument is a document of one paragraph, seeded and landed, on a service of its own
// whose settlement waits an hour. It answers the service, its document socket's server, the
// document and its stored markdown.
func newEditedDocument(t *testing.T, database *store.Store, logger *slog.Logger) (*Service, string, string, string) {
	t.Helper()
	artifactID := createDocument(t, database, "Edited.")
	service, server := newTestServiceInstanceTo(t, database, logger)
	seedServiceText(t, service, artifactID, "Edited.")
	waitForLandedAppends(t, service, artifactID)
	return service, server.URL, artifactID, storedMarkdown(t, database, artifactID)
}

// One row per editor of a room, and only for an editing socket: a socket that sends no token, as
// cmd/dispatch's editors do, and one whose token is answered read-write, each write theirs; a
// second socket of the same login writes the same row, which outlives the close of the first; a
// follower writes none. A socket whose token is answered read-only stops writing its row, and
// writes it again once a later token is answered read-write. A re-check's revocation, which
// closes the socket, takes its row away. A socket of the document opened once the issue closed is
// admitted read-only and writes none, so the last editor's close leaves the room no row though a
// follower and that socket are still on it. Each wait reads the room's whole set, which the
// writer writes whole, so a socket that wrongly wrote a row would show in
// the set the next change writes.
func TestEditorPresenceWritesOneRowPerEditorOfARoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, serverURL, artifactID, stored := newEditedDocument(t, database, nil)
	routes := newDocumentRoutes(t, service)

	alice := connectEditor(t, serverURL, artifactID, "alice", stored)
	awaitEditorRows(t, service, artifactID, "alice's editor, which sends no token", "user:alice")
	bob := connectWithScope(t, serverURL, artifactID, "bob", "read-write", stored)
	awaitEditorRows(t, service, artifactID, "bob's editor, answered read-write", "user:alice", "user:bob")

	bobAgain := connectEditor(t, serverURL, artifactID, "bob", stored)
	carol := connectFollower(t, routes.URL, artifactID, "carol")
	if err := carol.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("carol's follow socket: %v", err)
	}
	awaitRegistered(t, service, 4, "bob's second editor and carol's follower to be registered beside alice and bob")
	bob.Close()
	alice.Close()
	awaitEditorRows(t, service, artifactID, "alice's and bob's first editors closing, bob's second and carol's follower open", "user:bob")

	// erin's page reads the version after this build's, so the revocation below, under a fleet
	// that creates that version, closes bob's second editor and leaves hers.
	newerPage := pmdoc.SchemaVersion() + 1
	erin := docstest.Dial(t, "ws"+strings.TrimPrefix(serverURL, "http")+"/ws/doc/"+artifactID+"?schema_version="+strconv.Itoa(newerPage),
		loginHeader("erin"), artifactID, crdt.New())
	if err := erin.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("erin's editor: %v", err)
	}
	awaitEditorRows(t, service, artifactID, "erin's editor", "user:bob", "user:erin")
	requireScope(t, erin, "not-a-schema-version", "readonly", "erin's editor sending a token that is not her page's")
	awaitEditorRows(t, service, artifactID, "erin's token answered read-only", "user:bob")
	requireScope(t, erin, strconv.Itoa(newerPage), "read-write", "erin's editor sending her page's token")
	awaitEditorRows(t, service, artifactID, "erin's next token answered read-write", "user:bob", "user:erin")

	if revoked := service.schemaAdmissions.revokeUnless(schemaFleet{minVersion: pmdoc.SchemaVersion(), maxCreatable: newerPage}); len(revoked) != 1 {
		t.Fatalf("the re-check revoked %d sockets, want bob's second editor alone", len(revoked))
	}
	requireEnds(t, bobAgain, "the re-check's revocation of bob's second editor")
	awaitEditorRows(t, service, artifactID, "the revocation closing bob's second editor", "user:erin")

	writeIssueClosed(t, database, "DOC-1", true)
	connectEditor(t, serverURL, artifactID, "frank", stored)
	awaitRegistered(t, service, 3, "frank's socket, opened on the closed issue, to be registered beside erin and carol")
	erin.Close()
	awaitEditorRows(t, service, artifactID, "erin's editor, the last, closing beside carol's follower and frank's socket of the closed issue")
}

// A row the database lost - deleted under the writer, as another process's prune or an operator
// deletes it - is written again by the writer's whole resync (editorLiveWindow), with no change on
// the room to mark it dirty.
func TestEditorPresenceRewritesARowItsDatabaseLost(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, serverURL, artifactID, stored := newEditedDocument(t, database, nil)
	connectEditor(t, serverURL, artifactID, "alice", stored)
	awaitEditorRows(t, service, artifactID, "alice's editor", "user:alice")

	if _, err := database.Pool.Exec(context.Background(),
		`delete from document_room_editors where artifact_id = $1 and process = $2`, artifactID, service.processID); err != nil {
		t.Fatalf("delete alice's row under the writer: %v", err)
	}
	awaitEditorRows(t, service, artifactID, "the writer's resync after the database lost alice's row", "user:alice")
	awaitEditorCount(t, service, artifactID, new(1), "alice's row written again")
}

// editorWriteRefusal is the error the trigger a test puts on document_room_editors raises.
const editorWriteRefusal = "the test refuses this write of document editors"

// A room whose write fails is tried again at its retry, backing off, until the write lands, with
// no change of the room: here the database refuses every insert and delete of
// document_room_editors, the writer logs the refusal of alice's room twice, a first try and a
// retry, and once the database takes writes again her row lands at a later retry, though nothing
// changed on the room to mark it dirty again.
func TestEditorPresenceRetriesARoomUntilItsWriteLands(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	logs, logger := testLogger(slog.LevelWarn)
	service, serverURL, artifactID, stored := newEditedDocument(t, database, logger)
	if _, err := database.Pool.Exec(context.Background(), `
		create function refuse_editor_writes() returns trigger language plpgsql as $$
		begin
			raise exception '`+editorWriteRefusal+`';
		end;
		$$;
		create trigger refuse_editor_writes before insert or delete on document_room_editors
			for each statement execute function refuse_editor_writes();
	`); err != nil {
		t.Fatalf("make the database refuse the editors' writes: %v", err)
	}

	connectEditor(t, serverURL, artifactID, "alice", stored)
	lines := logs.Stream()
	for try := range 2 {
		testwait.Next(t, fmt.Sprintf("the refusal of try %d of the write of %s's editors, logged naming the room", try+1, artifactID), lines,
			func(line string) bool {
				return strings.Contains(line, artifactID) && strings.Contains(line, editorWriteRefusal)
			})
	}
	if named := editorRows(t, database, artifactID, service.processID); len(named) != 0 {
		t.Fatalf("the refused writes left the rows %q", named)
	}

	if _, err := database.Pool.Exec(context.Background(), `drop trigger refuse_editor_writes on document_room_editors`); err != nil {
		t.Fatalf("let the database take the editors' writes again: %v", err)
	}
	awaitEditorRows(t, service, artifactID, "the writer's retry of the room whose writes failed", "user:alice")
	requireEditorCount(t, service, artifactID, new(1), "alice's row landed")
}

// One room whose write keeps failing holds back no other room's rows: the database refuses every
// row of the first document's room, and the writer tries that room again on a backoff of its own,
// logging the refusal at each try - four of them, the fourth's next try due 8 s later - while an
// editor that joins a second document's room meanwhile has that room's row written within R1's 2
// seconds of the join, timed from before the editor dials. Once the database takes the first
// room's rows again, its row lands at that room's next try, with no change on the room.
func TestEditorPresenceWritesOtherRoomsWhileOneRoomsWriteFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	logs, logger := testLogger(slog.LevelWarn)
	service, serverURL, failing, stored := newEditedDocument(t, database, logger)
	other := createDocument(t, database, "Other.")
	seedServiceText(t, service, other, "Other.")
	waitForLandedAppends(t, service, other)
	if _, err := database.Pool.Exec(context.Background(), `
		create function refuse_editor_rows() returns trigger language plpgsql as $$
		begin
			raise exception '`+editorWriteRefusal+`';
		end;
		$$;
		create trigger refuse_editor_rows before insert on document_room_editors
			for each row when (new.artifact_id = '`+failing+`'::uuid) execute function refuse_editor_rows();
	`); err != nil {
		t.Fatalf("make the database refuse the editor rows of %s: %v", failing, err)
	}

	connectEditor(t, serverURL, failing, "alice", stored)
	lines := logs.Stream()
	for try := range 4 {
		testwait.Next(t, fmt.Sprintf("the refusal of try %d of the write of %s's editors, logged naming the room", try+1, failing), lines,
			func(line string) bool {
				return strings.Contains(line, failing) && strings.Contains(line, editorWriteRefusal)
			})
	}

	meter := testwait.StartStallMeter(t)
	joined := time.Now()
	connectEditor(t, serverURL, other, "bob", storedMarkdown(t, database, other))
	awaitEditorRows(t, service, other, "bob's editor on the second document, beside the first room's failing write", "user:bob")
	testwait.OnTimeWithin(t, meter, "the write of bob's editor row of the second document", joined, 2*time.Second, testwait.LateSlack)
	if named := editorRows(t, database, failing, service.processID); len(named) != 0 {
		t.Fatalf("the refused writes of the first room left the rows %q", named)
	}

	if _, err := database.Pool.Exec(context.Background(), `drop trigger refuse_editor_rows on document_room_editors`); err != nil {
		t.Fatalf("let the database take the first room's editor rows again: %v", err)
	}
	awaitEditorRows(t, service, failing, "the first room's next try once the database takes its rows", "user:alice")
}

// A service that shuts down deletes its own rows, and only its own: alice's row of this process
// goes, and bob's row of another process stays.
func TestEditorPresenceDeletesItsRowsAtShutdown(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Edited.")
	deps := testServiceDeps(database)
	deps.Settle = time.Hour
	service := New(deps)
	// The test shuts the service down itself; a second Shutdown, if it failed first, is a no-op.
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	server := newTestServer(t, service)
	seedServiceText(t, service, artifactID, "Edited.")
	waitForLandedAppends(t, service, artifactID)
	other := uuid.NewString()
	insertEditorRow(t, database, artifactID, other, "bob", 0)

	connectEditor(t, server.URL, artifactID, "alice", storedMarkdown(t, database, artifactID))
	awaitEditorRows(t, service, artifactID, "alice's editor", "user:alice")
	if err := docstest.Shutdown(t, context.Background(), service); err != nil {
		t.Fatalf("shut the service down: %v", err)
	}
	if named := editorRows(t, database, artifactID, service.processID); len(named) != 0 {
		t.Errorf("the service shut down and left its rows %q", named)
	}
	if named := editorRows(t, database, artifactID, other); !slices.Equal(named, []string{"user:bob"}) {
		t.Errorf("another process's rows read %q after this one shut down, want bob's still", named)
	}
}

// editorRowDeletes is every statement of statements that deletes document_room_editors rows.
func editorRowDeletes(statements []string) []string {
	var deletes []string
	for _, statement := range statements {
		if strings.Contains(strings.ToLower(statement), "delete from document_room_editors") {
			deletes = append(deletes, statement)
		}
	}
	return deletes
}

// Every process prunes each editorLiveWindow, whether or not a row is stale, so a prune writes
// only where a row was last seen editorPruneAge ago: one beside alice's fresh row alone runs no
// delete and leaves her row, and one beside bob's row of a process gone past the prune age
// deletes his row and leaves hers. Each prune is read off a tracer on the pool it runs on, which
// must see the prune's statements, so a prune that ran nothing cannot pass for one that wrote
// nothing.
func TestEditorPresencePrunesOnlyWhereARowIsStale(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recorder := &storetest.StatementRecorder{}
	presence := &editorPresence{service: &Service{store: storetest.TracedStore(t, database, recorder)}}
	artifactID := createDocument(t, database, "Edited.")
	live, gone := uuid.NewString(), uuid.NewString()
	insertEditorRow(t, database, artifactID, live, "alice", 0)

	presence.prune(context.Background())
	fresh := recorder.Statements()
	if len(fresh) == 0 {
		t.Fatal("the tracer saw no statement of the prune beside a fresh row")
	}
	if deletes := editorRowDeletes(fresh); len(deletes) != 0 {
		t.Errorf("a prune beside no stale row ran %q, want no delete", deletes)
	}
	if named := editorRows(t, database, artifactID, live); !slices.Equal(named, []string{"user:alice"}) {
		t.Errorf("the live process's rows read %q after a prune beside no stale row, want alice's still", named)
	}

	insertEditorRow(t, database, artifactID, gone, "bob", editorPruneAge+time.Minute)
	presence.prune(context.Background())
	if deletes := editorRowDeletes(recorder.Statements()[len(fresh):]); len(deletes) != 1 {
		t.Errorf("a prune beside bob's stale row ran the deletes %q, want one", deletes)
	}
	if named := editorRows(t, database, artifactID, gone); len(named) != 0 {
		t.Errorf("the rows of the process gone past the prune age read %q after the prune, want none", named)
	}
	if named := editorRows(t, database, artifactID, live); !slices.Equal(named, []string{"user:alice"}) {
		t.Errorf("the live process's rows read %q after a prune beside bob's stale row, want alice's still", named)
	}
}

// A killed process's rows stop counting once their seen_at is editorLiveWindow old, which no
// heartbeat of theirs renews, and every row a process left a prune age ago is deleted by
// whichever process prunes: here alice's row of a killed process is past the window, bob's of a
// live process is fresh, and carol's of a long-gone process is past the prune age. The count is
// bob alone until alice edits on a live process too.
func TestTheEditorCountLeavesOutALapsedProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _, artifactID, _ := newEditedDocument(t, database, nil)
	requireEditorCount(t, service, artifactID, new(0), "no editor row and no registered process")

	killed, live, gone := uuid.NewString(), uuid.NewString(), uuid.NewString()
	insertEditorRow(t, database, artifactID, killed, "alice", editorLiveWindow+time.Second)
	insertEditorRow(t, database, artifactID, live, "bob", 0)
	insertEditorRow(t, database, artifactID, gone, "carol", editorPruneAge+time.Minute)
	requireEditorCount(t, service, artifactID, new(1), "bob's fresh row beside alice's row of a killed process and carol's of a long-gone one")
	insertEditorRow(t, database, artifactID, live, "alice", 0)
	requireEditorCount(t, service, artifactID, new(2), "alice editing on a live process too")

	testwait.Until(t, "this service's writer to prune the rows of the process gone past the prune age", func() ([]string, bool) {
		named := editorRows(t, database, artifactID, gone)
		return named, len(named) == 0
	})
	if named := editorRows(t, database, artifactID, killed); !slices.Equal(named, []string{"user:alice"}) {
		t.Fatalf("the killed process's row, inside the prune age, reads %q after the prune, want alice's still", named)
	}
}

// One person on two processes is one editor: alice edits on task A and on task B, each process
// writes its own row, and the count is 1; bob on task B makes 2; alice leaving task A keeps her
// on task B and the count at 2; her leaving task B too makes 1. Each process answers the same.
func TestTheEditorCountCountsOnePersonOnTwoProcessesOnce(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	stored := storedMarkdown(t, pair.database, pair.artifactID)
	requireEachCount := func(want int, what string) {
		t.Helper()
		requireEditorCount(t, pair.taskA, pair.artifactID, new(want), what+", read on task A")
		requireEditorCount(t, pair.taskB, pair.artifactID, new(want), what+", read on task B")
	}
	requireEachCount(0, "before anyone connects")

	aliceA := connectEditor(t, pair.serverA.URL, pair.artifactID, "alice", stored)
	aliceB := connectEditor(t, pair.serverB.URL, pair.artifactID, "alice", stored)
	awaitEditorRows(t, pair.taskA, pair.artifactID, "alice's editor on task A", "user:alice")
	awaitEditorRows(t, pair.taskB, pair.artifactID, "alice's editor on task B", "user:alice")
	requireEachCount(1, "alice on both processes")

	connectEditor(t, pair.serverB.URL, pair.artifactID, "bob", stored)
	awaitEditorRows(t, pair.taskB, pair.artifactID, "bob's editor on task B", "user:alice", "user:bob")
	requireEachCount(2, "alice on both processes and bob on task B")

	aliceA.Close()
	awaitEditorRows(t, pair.taskA, pair.artifactID, "alice's editor on task A closing")
	requireEachCount(2, "alice still on task B")
	aliceB.Close()
	awaitEditorRows(t, pair.taskB, pair.artifactID, "alice's editor on task B closing", "user:bob")
	requireEachCount(1, "bob alone")
}

// While a live process runs a build that does not report its editors - a server_processes row at
// room_editors 0 whose heartbeat is within processes.LiveWindow - the count is not known, whatever
// the rows say; an empty fleet, and a fleet of this build alone, count. The row's lapse makes the
// count known again, its renewal unknown, and its deregistration known.
func TestTheEditorCountIsUnknownWhileAnEarlierBuildServes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _, artifactID, _ := newEditedDocument(t, database, nil)
	requireEditorCount(t, service, artifactID, new(0), "an empty fleet and no editor row")
	other := uuid.NewString()
	insertEditorRow(t, database, artifactID, other, "alice", 0)
	insertEditorRow(t, database, artifactID, other, "bob", 0)
	requireEditorCount(t, service, artifactID, new(2), "an empty fleet and two editors of another process")
	insertProcessRow(t, database, uuid.NewString(), processes.RoomEditors, liveHeartbeat)
	requireEditorCount(t, service, artifactID, new(2), "a live process of this build")

	earlier := uuid.NewString()
	insertProcessRow(t, database, earlier, 0, liveHeartbeat)
	requireEditorCount(t, service, artifactID, nil, "a live process of an earlier build")
	setHeartbeat(t, database, earlier, lapsedHeartbeat)
	requireEditorCount(t, service, artifactID, new(2), "the earlier build's row lapsed out of the live window")
	setHeartbeat(t, database, earlier, liveHeartbeat)
	requireEditorCount(t, service, artifactID, nil, "the earlier build's lapsed row renewed")
	deleteProcessRow(t, database, earlier)
	requireEditorCount(t, service, artifactID, new(2), "the earlier build deregistered")
}

// registryLockKey is processes.registryLock ("DPROCREG"), the transaction advisory lock every
// registration and every heartbeat's renewal of a server_processes row takes before it writes.
const registryLockKey int64 = 0x4450524F43524547

// An earlier build's server_processes row wakes every watch of this process (WatchDocument,
// through dispatch_document_editors' `*`) as it joins, renews from outside the live window, or
// leaves, since each changes whether the count is known; a renewal inside the window and a row of
// this build wake nothing. One renewal crosses the expiry while it waits: it begins inside the
// window, waits on the registry's lock while a second transaction holds it past the row's lapse,
// and writes after: the trigger reads the clock as the write runs, not the renewal's now(), so it
// wakes the watches, and the count reads null once they wake. Each watch that must not wake is read after a
// notice for the other document alone, sent after the write, has woken that document's watch:
// the hub delivers one channel's notices in order, so by then any wake the write sent has
// arrived.
func TestAnEarlierBuildsRowWakesEveryWatchAsItJoinsRenewsOrLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service, _, watched, _ := newEditedDocument(t, database, nil)
	bystander := createIssueDocument(t, database, 2, "Bystander.")
	runRoomSync(t, newRoomSync(service))
	wakeWatched, stopWatched := service.WatchDocument(watched)
	testcleanup.Add(t, stopWatched)
	wakeBystander, stopBystander := service.WatchDocument(bystander)
	testcleanup.Add(t, stopBystander)

	woken := func(what string) {
		t.Helper()
		testwait.Receive(t, what+": the watch of the document to wake", wakeWatched)
		testwait.Receive(t, what+": the watch of another document to wake", wakeBystander)
	}
	quiet := func(what string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, documentEditorsChannel, bystander); err != nil {
			t.Fatalf("%s: notify the other document's editors: %v", what, err)
		}
		testwait.Receive(t, what+": the other document's own notice to wake its watch", wakeBystander)
		select {
		case <-wakeWatched:
			t.Fatalf("%s woke the watch of the document", what)
		default:
		}
	}
	// The editors' lane wakes every watch as its LISTEN stands (wakeEveryWatch), which may come
	// after the watches began. A notice for the other document, handled on that lane after it, is
	// the bracket, and the watched document's wake is drained after it.
	if _, err := database.Pool.Exec(ctx, `select pg_notify($1, $2)`, documentEditorsChannel, bystander); err != nil {
		t.Fatalf("notify the other document's editors: %v", err)
	}
	testwait.Receive(t, "the other document's own notice to wake its watch", wakeBystander)
	select {
	case <-wakeWatched:
	default:
	}

	earlier := uuid.NewString()
	insertProcessRow(t, database, earlier, 0, liveHeartbeat)
	woken("an earlier build's registration")
	requireEditorCount(t, service, watched, nil, "an earlier build registered")
	setHeartbeat(t, database, earlier, liveHeartbeat)
	quiet("the earlier build's renewal inside the live window")
	setHeartbeat(t, database, earlier, lapsedHeartbeat)
	quiet("the earlier build's heartbeat set back past the window by an update from inside it")
	requireEditorCount(t, service, watched, new(0), "the earlier build's row lapsed")
	setHeartbeat(t, database, earlier, liveHeartbeat)
	woken("the earlier build's renewal of its lapsed row")
	requireEditorCount(t, service, watched, nil, "the earlier build's lapsed row renewed")
	deleteProcessRow(t, database, earlier)
	woken("the earlier build's deregistration")
	requireEditorCount(t, service, watched, new(0), "the earlier build deregistered")

	current := uuid.NewString()
	insertProcessRow(t, database, current, processes.RoomEditors, liveHeartbeat)
	quiet("a registration of this build")
	setHeartbeat(t, database, current, lapsedHeartbeat)
	quiet("this build's heartbeat set back past the window")
	setHeartbeat(t, database, current, liveHeartbeat)
	quiet("this build's renewal of its lapsed row")
	deleteProcessRow(t, database, current)
	quiet("this build's deregistration")

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the registry's lock: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLockKey); err != nil {
		t.Fatalf("hold the registry's lock: %v", err)
	}
	crossing := uuid.NewString()
	insertProcessRow(t, database, crossing, 0, fmt.Sprintf("clock_timestamp() - make_interval(secs => %g)", (processes.LiveWindow-5*time.Second).Seconds()))
	woken("an earlier build's registration ten seconds into its window")
	renewal, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the renewal: %v", err)
	}
	defer renewal.Rollback(ctx)
	var began bool
	if err := renewal.QueryRow(ctx, `select now() - heartbeat_at < make_interval(secs => $2) from server_processes where instance = $1`,
		crossing, processes.LiveWindow.Seconds()).Scan(&began); err != nil || !began {
		t.Fatalf("the renewal began with the row inside the window: %t (%v), want true, or nothing here is tested", began, err)
	}
	renewed := make(chan error, 1)
	go func() {
		if _, err := renewal.Exec(ctx, `select pg_advisory_xact_lock($1)`, registryLockKey); err != nil {
			renewed <- fmt.Errorf("take the registry's lock: %w", err)
			return
		}
		if _, err := renewal.Exec(ctx, `
			insert into server_processes (instance, owner_lock_protocol, legion_state_intake) values ($1, 1, 1)
			on conflict (instance) do update set heartbeat_at = now()
		`, crossing); err != nil {
			renewed <- fmt.Errorf("renew the row: %w", err)
			return
		}
		renewed <- renewal.Commit(ctx)
	}()
	testwait.Until(t, "the renewal to wait on the registry's lock", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database())
		`).Scan(&waiting); err != nil {
			t.Fatalf("read the advisory lock waits: %v", err)
		}
		return waiting, waiting > 0
	})
	testwait.Until(t, "the waiting renewal's row to lapse out of the live window", func() (bool, bool) {
		var lapsed bool
		if err := database.Pool.QueryRow(ctx, `select clock_timestamp() - heartbeat_at > make_interval(secs => $2) from server_processes where instance = $1`,
			crossing, processes.LiveWindow.Seconds()).Scan(&lapsed); err != nil {
			t.Fatalf("read the row's age: %v", err)
		}
		return lapsed, lapsed
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the registry's lock: %v", err)
	}
	woken("the renewal that began inside the window and wrote once its row had lapsed")
	requireEditorCount(t, service, watched, nil, "the earlier build's row renewed across its lapse")
	if err := testwait.Receive(t, "the renewal to commit", renewed); err != nil {
		t.Fatalf("the renewal: %v", err)
	}
	deleteProcessRow(t, database, crossing)
	woken("the renewed earlier build's deregistration")
}

// An editor counts from the provider's join hook to its leave hook, never from its admission.
// alice's tokenless editor is admitted and registered by authorize while
// the room's load is held (HoldRoomLoad): it counts nothing until its join, then 1, then 0 once it
// closes. With the room's peer cap at its one peer, a read-only reader, a writable socket that
// authorize admitted is refused "room full" and counts nothing. An upgrade that fails after the
// provider hijacked the connection (failHijackedWrites) registers no peer, calls no join hook and
// counts nothing. Each count after a join is waited for: the provider runs its join hook on a
// goroutine of its own, beside the socket's handshake.
func TestAnEditorCountsFromItsJoinNotItsAdmission(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// A document with its Proof state stored and no room loaded, so alice's socket loads it.
	artifactID := createDocuments(t, database, 1)[0]
	deps := testServiceDeps(database)
	deps.Settle, deps.TestHooks = time.Hour, true
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	// ygo reads the room's peer cap as it makes the room, so it is set before any room is made.
	service.srv.MaxPeersPerRoom = 1
	var joins atomic.Int64
	service.afterPeerJoin = func(room string) {
		if room == artifactID {
			joins.Add(1)
		}
	}
	server := newTestServer(t, service)
	stored := storedMarkdown(t, database, artifactID)

	held, release, err := service.HoldRoomLoad(artifactID)
	if err != nil {
		t.Fatalf("hold the room's load: %v", err)
	}
	dialed := connectBrowserAsync(server.URL, artifactID, "alice")
	testcleanup.Add(t, func() {
		release()
		select {
		case late := <-dialed:
			if late.peer != nil {
				late.peer.Close()
			}
		default:
		}
	})
	testwait.Receive(t, "the room's load to be held with alice's socket admitted", held)
	if registered := registeredConnections(service); registered != 1 {
		t.Fatalf("%d sockets are registered with the room's load held, want alice's, which authorize registers before the load", registered)
	}
	requireRoomEditors(t, service, artifactID, "alice's editor admitted and registered, its room's load held before its join")
	requireEditorCount(t, service, artifactID, new(0), "alice's editor admitted, not joined")
	release()
	alice := awaitConnectedBrowser(t, dialed, "alice")
	if err := alice.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("alice's editor: %v", err)
	}
	awaitEditorCount(t, service, artifactID, new(1), "alice's tokenless editor joined")
	requireRoomEditors(t, service, artifactID, "alice's editor joined", "user:alice")
	awaitJoins := func(want int64, what string) {
		t.Helper()
		testwait.Until(t, what, func() (int64, bool) {
			got := joins.Load()
			return got, got == want
		})
	}
	awaitJoins(1, "alice's open to have called the join hook once")
	alice.Close()
	awaitEditorCount(t, service, artifactID, new(0), "alice's editor closed")
	awaitRegistered(t, service, 0, "alice's editor to leave the room")

	reader := connectPlainReader(t, server.URL, artifactID, "bob")
	if err := reader.AwaitText(t, peerMarkdown, stored); err != nil {
		t.Fatalf("bob's read-only socket: %v", err)
	}
	awaitJoins(2, "bob's reader's open to have called the join hook")
	connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), loginHeader("alice"))
	if connection != nil {
		leaveDocument(connection)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("alice's editor beside the room's one peer: response %v, %v; want the join refused 503, room full", response, err)
	}
	awaitRegistered(t, service, 1, "the refused editor to leave, bob's reader still on the room")
	requireRoomEditors(t, service, artifactID, "an editor refused room full after authorize admitted it")
	requireEditorCount(t, service, artifactID, new(0), "an editor refused room full")
	if got := joins.Load(); got != 2 {
		t.Fatalf("the join hook ran %d times in all, want alice's and bob's reader's: the editor refused room full called it", got)
	}
	reader.Close()
	awaitRegistered(t, service, 0, "bob's reader to leave the room")

	service.failHijackedWrites.Store(true)
	connection, _, err = documentDialer(t).Dial(socketURL(server.URL, artifactID), loginHeader("alice"))
	service.failHijackedWrites.Store(false)
	if connection != nil {
		leaveDocument(connection)
	}
	if err == nil {
		t.Fatal("alice's editor whose upgrade the test failed after the hijack was upgraded, so nothing here is tested")
	}
	awaitRegistered(t, service, 0, "the editor whose upgrade failed to leave")
	requireRoomEditors(t, service, artifactID, "an editor whose upgrade failed after the hijack")
	requireEditorCount(t, service, artifactID, new(0), "an editor whose upgrade failed after the hijack")
	if got := joins.Load(); got != 2 {
		t.Fatalf("the join hook ran %d times in all, want alice's and bob's reader's: a failed upgrade called it", got)
	}
}
