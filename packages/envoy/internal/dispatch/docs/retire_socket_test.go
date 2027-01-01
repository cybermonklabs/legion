//go:build testhooks

package docs

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestASocketToARetiredDocumentIsRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	server := newTestServer(t, service)
	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID
	header := http.Header{"X-Dispatch-User": []string{"alice"}}
	socket, response, err := gws.DefaultDialer.Dial(url, header)
	if err != nil {
		t.Fatalf("connect a socket to document %s before its retirement: response=%#v err=%v", artifactID, response, err)
	}
	_ = socket.Close()

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}

	socket, response, err = gws.DefaultDialer.Dial(url, header)
	if err == nil {
		_ = socket.Close()
		t.Fatalf("a socket to the retired document %s connected, want it refused", artifactID)
	}
	if response == nil {
		t.Fatalf("a socket to the retired document failed with no answer: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusConflict || !strings.Contains(string(body), "DOCUMENT_RETIRED") {
		t.Fatalf("a socket to the retired document answers %d %q, want 409 DOCUMENT_RETIRED", response.StatusCode, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRecheckAfterAListenClosesTheRoomOfARetiredDocument(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	ctx := context.Background()
	seedServiceText(t, service, artifactID, "Context\n")
	editLiveTree(t, service, artifactID, replaceRun("Context", "Context, typed in the browser"))
	waitForLandedAppends(t, service, artifactID)
	if !roomResident(service, artifactID) {
		t.Fatalf("the service holds the rooms %v, want one of %s for the retirement to close", service.ResidentRooms(), artifactID)
	}

	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	if !roomResident(service, artifactID) {
		t.Fatal("the retired document's room closed with no recheck, so this test would prove nothing")
	}

	rereadRooms(t, service)
	if roomResident(service, artifactID) {
		t.Fatalf("after the recheck the service still holds the rooms %v, want the retired document %s's room closed", service.ResidentRooms(), artifactID)
	}
}

func TestASocketWhoseDocumentIsRetiredAsItTakesItsRoomIsRefused(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	server := newTestServer(t, service)
	var retired atomic.Bool
	service.afterSocketIssueRead = func(room string) {
		if room != artifactID || retired.Swap(true) {
			return
		}
		ctx := context.Background()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Errorf("begin the retirement: %v", err)
			return
		}
		defer tx.Rollback(ctx)
		if _, err := RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
			t.Errorf("retire the document: %v", err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			t.Errorf("commit the retirement: %v", err)
			return
		}
		service.documentRemoved(ctx, artifactID)
	}

	url := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + artifactID
	socket, response, err := gws.DefaultDialer.Dial(url, http.Header{"X-Dispatch-User": []string{"alice"}})
	if !retired.Load() {
		t.Fatal("the socket's admission never reached the hook that retires its document, so nothing here is tested")
	}
	if err == nil {
		_ = socket.Close()
		t.Fatalf("a socket whose document %s was retired as it took its room connected, want it refused", artifactID)
	}
	if response == nil {
		t.Fatalf("a socket whose document was retired as it took its room failed with no answer: %v", err)
	}
	body, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusConflict || !strings.Contains(string(body), "DOCUMENT_RETIRED") {
		t.Fatalf("a socket whose document was retired as it took its room answers %d %q, want 409 DOCUMENT_RETIRED", response.StatusCode, body)
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Errorf("a room of the retired document %s is loaded once its socket was refused", artifactID)
	}
}
