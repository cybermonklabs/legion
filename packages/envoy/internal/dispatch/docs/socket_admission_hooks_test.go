//go:build testhooks

package docs

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func refuseSpelling(t *testing.T, serverURL, spelling, canonical, what string) {
	t.Helper()
	connection, response, err := documentDialer(t).Dial(socketURL(serverURL, spelling), http.Header{"X-Dispatch-User": []string{"alice"}})
	if connection != nil {
		leaveDocument(connection)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("%s: response=%v err=%v, want the socket refused 404", what, response, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil {
		t.Fatalf("%s: read the refusal's body: %v", what, readErr)
	}
	want := "document not found: a document's address is its id as Dispatch writes it, lower case with dashes, here " + canonical
	if got := strings.TrimRight(string(body), "\n"); got != want {
		t.Fatalf("%s: the refusal says %q, want %q", what, got, want)
	}
}

func TestASocketNamingADocumentByAnotherSpellingOfItsIdIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Shared.")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "Shared.")
	waitForLandedAppends(t, service, artifactID)
	stored := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", stored)
	bob := connectWithScope(t, server.URL, artifactID, "bob", "read-write", stored)
	if rooms := service.ResidentRooms(); !slices.Equal(rooms, []string{artifactID}) {
		t.Fatalf("the process holds the rooms %v, want the one room %s", rooms, artifactID)
	}
	typeOver(t, alice, "Shared.", "Alice typed this.")
	if err := bob.AwaitText(t, peerMarkdown, "Alice typed this.\n"); err != nil {
		t.Fatalf("bob's browser, on the canonical id %s, never saw what alice typed in the same room: %v", artifactID, err)
	}

	for _, spelling := range []struct{ what, room string }{
		{"the id in upper case", strings.ToUpper(artifactID)},
		{"the id in braces", "{" + artifactID + "}"},
		{"the id without its dashes", strings.ReplaceAll(artifactID, "-", "")},
		{"the id as a urn", "urn:uuid:" + artifactID},
	} {
		refuseSpelling(t, server.URL, spelling.room, artifactID, "a socket naming "+spelling.what)
		if rooms := service.ResidentRooms(); !slices.Equal(rooms, []string{artifactID}) {
			t.Fatalf("after a socket naming %s the process holds the rooms %v, want the one room %s and no other",
				spelling.what, rooms, artifactID)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAWarmSocketOpenRendersNothingAndAColdOpenRendersOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	var renders atomic.Int64
	service.admissionRendered = func(room string) {
		if room == artifactID {
			renders.Add(1)
		}
	}

	before := renders.Load()
	admitSocket(t, server.URL, artifactID, "a cold open")
	if cold := renders.Load() - before; cold != 1 {
		t.Errorf("a cold socket open rendered the whole document %d times, want once", cold)
	}

	before = renders.Load()
	admitSocket(t, server.URL, artifactID, "a warm open")
	if warm := renders.Load() - before; warm != 0 {
		t.Errorf("a warm socket open rendered the whole document %d times, want none: the room's update observer already rendered it", warm)
	}

	writeSchemaInvalidElement(t, service, artifactID)
	connection, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("open the room an update took outside the schema: response=%v err=%v, want an upgrade the server closes", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	_ = connection.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, message, err := connection.ReadMessage()
	var closed *gws.CloseError
	if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
		t.Fatalf("first frame of a socket to a room outside the schema = %q (%v), want close %d before any sync", message, err, documentSchemaCloseCode)
	}

	if _, err := joinedReplaceText(service, artifactID, "Repaired.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("repair the document by a replacement from markdown: %v", err)
	}
	admitSocket(t, server.URL, artifactID, "a socket to the repaired room")
}
