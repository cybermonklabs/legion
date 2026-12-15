package docs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A person is let into a document's room only while they see the document. To a full member a
// private project's access list does not name, its document's room answers exactly as a room
// nobody holds, and an open socket closes with contracts.DocumentAdmissionRevokedCloseCode once an
// access change takes the room from its person: the project turned private, or its list no longer
// naming them. While no project is private, a person's admission reads nothing of the document's
// sight, and an access change resolves what a person sees once for all of that person's sockets.
func TestTheDocumentSocketAnswersAHiddenRoomAsMissing(t *testing.T) {
	t.Parallel()
	const outsider, listed = "outsider@example.com", "listed@example.com"
	database := storetest.Open(t)
	recorder := &storetest.StatementRecorder{}
	hidden := createDocument(t, database, "Hidden once its project is private.")
	service, server := newTestServiceInstance(t, storetest.TracedStore(t, database, recorder))
	resolve, sight := access.Marker+"VisibleProjectsSQL */", access.Marker+"DocumentClause */"

	public := admitSocketAs(t, server.URL, hidden, outsider, "the outsider's socket while no project is private")
	statements := recorder.Statements()
	if !slices.ContainsFunc(statements, statementHolds(resolve)) {
		t.Fatalf("no statement of the admission resolved what the outsider sees (%q) among the %d recorded, so the recorder is blind to the admission and finding no read of the document's sight proves nothing", resolve, len(statements))
	}
	if slices.ContainsFunc(statements, statementHolds(sight)) {
		t.Fatalf("the admission of a person who sees every row read the document's sight (%q), want no statement", sight)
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
	service.AccessChanged()
	requireAccessRevoked(t, public, "the outsider's socket once the document's project turned private")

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

	onList := admitSocketAs(t, server.URL, hidden, listed, "the listed person's first socket")
	onListAgain := admitSocketAs(t, server.URL, hidden, listed, "the listed person's second socket")
	rechecksFrom := len(recorder.Statements())
	if _, err := database.Pool.Exec(ctx, `delete from project_access where project_key = 'DOC' and principal = $1`, listed); err != nil {
		t.Fatalf("take %s off the document's project's list: %v", listed, err)
	}
	service.AccessChanged()
	requireAccessRevoked(t, onList, "the listed person's first socket once the list no longer names them")
	requireAccessRevoked(t, onListAgain, "the listed person's second socket once the list no longer names them")
	rechecks := recorder.Statements()[rechecksFrom:]
	if resolved := len(slices.DeleteFunc(rechecks, func(sql string) bool { return !strings.Contains(sql, resolve) })); resolved != 1 {
		t.Fatalf("the rechecks of one person's two sockets after one access change resolved what that person sees %d times, want once", resolved)
	}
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
