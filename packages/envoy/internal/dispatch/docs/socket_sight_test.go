package docs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A person is let into a document's room only while they see the document. To a full member a
// private project's access list does not name, its document's room answers exactly as a room
// nobody holds, and an open socket closes with contracts.DocumentAdmissionRevokedCloseCode once an
// access change takes the room from its person: the project turned private, announced, or its list
// no longer naming them, which a live window's re-check finds unannounced. While no project is
// private, neither an admission nor a live window's re-check reads anything of the document's
// sight, and every round of rechecks resolves what a person sees once for all of their sockets.
func TestTheDocumentSocketAnswersAHiddenRoomAsMissing(t *testing.T) {
	t.Parallel()
	const outsider, listed = "outsider@example.com", "listed@example.com"
	database := storetest.Open(t)
	recorder := &storetest.StatementRecorder{}
	hidden := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, recorder))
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
// read again before anything of the room is sent: the socket is answered exactly as a room nobody
// holds, and nothing is upgraded. The change is made in that gap, once, through the service's hook
// (afterSocketAdmitted).
func TestASocketWhoseRoomTurnsHiddenDuringItsAdmissionIsAnsweredAsMissing(t *testing.T) {
	t.Parallel()
	const outsider = "outsider@example.com"
	database := storetest.Open(t)
	hidden := createDocuments(t, database, 1)[0]
	service, server := newTestServiceInstance(t, database)
	var hid atomic.Bool
	service.afterSocketAdmitted = func(room string) {
		if room != hidden || hid.Swap(true) {
			return
		}
		if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = 'DOC'`); err != nil {
			t.Errorf("make the document's project private inside the socket's admission: %v", err)
			return
		}
		service.AccessChanged()
	}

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
// and answers the refusal's status and body.
func refusalAs(t *testing.T, serverURL, id, login, what string) (int, string) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, id), http.Header{"X-Dispatch-User": []string{login}})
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
