//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func secondHookProcess(t *testing.T, database *store.Store) *httptest.Server {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: second, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	deps, err := NewDeps(DepsInput{
		Store:            second,
		Identity:         headerIdentity(second),
		AgentTokens:      sharedAgentTokens(t, "agent-token"),
		ServerURL:        "https://dispatch.example",
		Docs:             documents,
		Events:           broker,
		TestHooksEnabled: true,
		AgentStream:      agentstream.NewMemory(),
	})
	if err != nil {
		t.Fatalf("second process's dependencies: %v", err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	if _, err := served.testHooks.awaitOwnLock(testwait.Context(t)); err != nil {
		t.Fatalf("the second process's test-hook listener did not take its lock: %v", err)
	}
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	return server
}

// A published frame travels to every process inside the hook's notification, and one
// notification carries less than Postgres's 8000-byte payload. A frame several times that - a
// replay of a long transcript, which the browser suite sets - reaches a viewer on the other
// process byte for byte, multi-byte characters included, whatever notification boundary they fall
// on.
func TestAFrameLargerThanOneNotificationReachesAViewerOnTheOtherProcessWhole(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true, agentStream: agentstream.NewMemory()})
	other := secondHookProcess(t, database)

	viewer := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(other.URL, "http")+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev", asUser("alice")).read()
	viewer.subscribeAgent(t, "agent", plannerSessionID)
	if data := viewer.agentFrame(t, "agent", "responder"); data == "" {
		t.Fatal("the viewer's first frame is not the responder verdict")
	}

	frame := map[string]any{"v": 1, "kind": "message", "text": strings.Repeat("ünïcødé ✓ the relay carries this turn. ", 700)}
	want, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the frame: %v", err)
	}
	if len(want) < 3*8000 {
		t.Fatalf("the frame is %d bytes, want several notifications' worth", len(want))
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+plannerSessionID+"/stream/_test/publish", frame, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("publish a %d-byte frame: status=%d body=%s", len(want), response.Code, response.Body.String())
	}
	if data := viewer.agentFrame(t, "agent", "frame"); data != string(want) {
		t.Fatalf("the other process's viewer read %d bytes, want the %d-byte frame whole", len(data), len(want))
	}
}
