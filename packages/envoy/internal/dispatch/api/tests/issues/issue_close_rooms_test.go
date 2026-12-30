//go:build testhooks

package issues_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestClosingAnIssueClosesItsRoomsFromItsCommit(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store:    database,
			Identity: apitest.HeaderIdentity(database),
			Settle:   apitest.PastTheRun,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	apitest.RunDocumentRoomSync(t, database, documentService)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closing issue", "A spec")
	documentServer := httptest.NewServer(http.HandlerFunc(documentService.ServeHTTP))
	testcleanup.Add(t, documentServer.Close)
	headers := http.Header{"X-Dispatch-User": []string{"alice"}}
	wsURL := "ws" + strings.TrimPrefix(documentServer.URL, "http") + "/ws/doc/" + issue.PrimaryArtifactID
	connection, wsResponse, err := apitest.DialLive(t, gws.DefaultDialer, wsURL, headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", wsResponse, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })

	body, err := json.Marshal(map[string]string{"status": "done"})
	if err != nil {
		t.Fatalf("encode close request: %v", err)
	}
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issue.Key, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
	}

	apitest.WaitForDocumentConnectionClose(t, connection)
	if _, err := apitest.ReplaceDocumentText(
		database, documentService, issue.PrimaryArtifactID, "after", model.Actor{Kind: "user", ID: "alice"},
	); !errors.Is(err, docs.ErrIssueClosed) {
		t.Fatalf("write to the closed issue's document = %v, want ErrIssueClosed", err)
	}
}

func TestAKeystrokeWaitingOnASlowClosesDocumentLockIsStored(t *testing.T) {
	t.Parallel()
	const margin = 50 * time.Millisecond
	wrapper := &peerInsertDocs{}
	settles, otherClock := clocktest.New(time.Now()), clocktest.New(time.Now())
	rooms := docstest.NewSignalWire()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Clock: settles, Rooms: rooms})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		wrapper.API = documentService
		return wrapper
	})
	apitest.RunDocumentRoomSync(t, database, documentService)
	apitest.RegisterTwoBuilds(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A slow close", apitest.CloseDecision)
	apitest.SettleNow(t, documentService, database, issue.PrimaryArtifactID, settles)
	apitest.AwaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "close-decision", "Ship it?")

	second := storetest.SecondProcess(t, database)
	other := docs.New(docs.Deps{Store: second, Identity: apitest.HeaderIdentity(second), Settle: apitest.PastTheRun, CloseMargin: margin, Clock: otherClock, Rooms: rooms})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), other) })
	apitest.RunDocumentRoomSync(t, second, other)
	rooms.AwaitReceiver(t, other.ProcessID())
	peer := apitest.ConnectBrowserPeer(t, other, issue.PrimaryArtifactID)
	wrapper.insert = func() {
		apitest.WaitPastOnTheDatabasesClock(t, database, margin)
		peer.AppendToFirstParagraph(t, " typed during the close")
		waitForDocumentLockWaiter(t, database)
	}
	closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}

	testwait.Receive(t, "the close to end the browser's room on the other process", peer.Connection().Ended)
	testwait.Until(t, "the keystroke typed while the close's write held the document's lock to be stored (the store's text)", func() (string, bool) {
		stored := apitest.StoredDocumentText(t, database, issue.PrimaryArtifactID)
		return stored, strings.Contains(stored, "typed during the close")
	})
	peer.Reconnect(t)
	scope, err := peer.Connection().AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil {
		t.Fatalf("authenticate the reconnected browser: %v", err)
	}
	if scope != "readonly" {
		t.Fatalf("the browser reconnected to the closed issue's document with scope %q, want readonly", scope)
	}
}

func waitForDocumentLockWaiter(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "an append to wait on the document's lock (the sessions waiting)", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(context.Background(), database, "%pg_advisory%lock(hashtext($1))%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}
