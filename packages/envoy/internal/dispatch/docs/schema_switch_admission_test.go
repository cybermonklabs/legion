package docs

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func requireClosedForTheSchema(t *testing.T, connection *gws.Conn, what string) {
	t.Helper()
	_ = connection.SetReadDeadline(time.Now().Add(roomWait(t)))
	for {
		_, message, err := connection.ReadMessage()
		if err == nil {
			continue
		}
		var closed *gws.CloseError
		if !errors.As(err, &closed) || closed.Code != documentSchemaCloseCode {
			t.Fatalf("%s ended with %v (last frame %q), want the close %d the browser reads as a schema switch", what, err, message, documentSchemaCloseCode)
		}
		return
	}
}

func TestASchemaSwitchBetweenASocketsAdmissionAndItsHoldClosesTheSocket(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, server := newTestServiceInstance(t, database)
	artifactID := createDocuments(t, database, 1)[0]
	var switched atomic.Bool
	service.afterSocketAdmitted = func(string) {
		if switched.CompareAndSwap(false, true) {
			if closed := service.CloseDocumentSockets(); closed != 0 {
				t.Errorf("the switch in the gap closed %d sockets, want none: the socket under test is not held yet", closed)
			}
		}
	}

	overtaken, response, err := documentDialer(t).Dial(socketURL(server.URL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the socket a switch overtakes: %s, %v; want an upgrade the server closes", status, err)
	}
	testcleanup.Add(t, func() { _ = overtaken.Close() })
	requireClosedForTheSchema(t, overtaken, "the socket whose admission a switch overtook")
	if !switched.Load() {
		t.Fatalf("the switch never ran in the gap: the hook was not reached")
	}

	admitSocket(t, server.URL, artifactID, "a socket opened after the switch")
}

func installedSchema(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	var value pmdoc.BlockSchema
	if err := json.Unmarshal(pmdoc.SchemaJSON(), &value); err != nil {
		t.Fatalf("decode the installed schema: %v", err)
	}
	return value
}
