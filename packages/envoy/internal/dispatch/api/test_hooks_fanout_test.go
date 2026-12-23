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
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestPublishFrameFanoutAppliesOnlyToAPIPeers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		set       roles.Set
		withRelay bool
		want      int
	}{
		{"rooms", roles.Set(roles.Rooms), false, http.StatusOK},
		{"worker", roles.Set(roles.Worker), false, http.StatusOK},
		{"api with relay", roles.Set(roles.API), true, http.StatusOK},
		{"api without relay", roles.Set(roles.API), false, http.StatusServiceUnavailable},
		{"default", 0, false, http.StatusServiceUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			peer := server{deps: Deps{ProcessRoles: row.set}}
			if row.withRelay {
				peer.deps.AgentStream = agentstream.NewMemory()
			}
			const session, frame = "peer-session", `{"frames":[]}`
			status, body := peer.runTestHook(t.Context(), testHookCall{
				Hook: hookPublishFrame, As: "replay", Session: session, Frame: frame,
			})
			if status != row.want {
				t.Fatalf("peer acknowledged the frame with %d (%s), want %d", status, body, row.want)
			}
			if status == http.StatusServiceUnavailable && !strings.Contains(string(body), "STREAM_UNAVAILABLE") {
				t.Errorf("API peer without a stream returned %s, want STREAM_UNAVAILABLE", body)
			}
			if row.withRelay {
				got, err := peer.deps.AgentStream.Replay(t.Context(), session)
				if err != nil || string(got) != frame {
					t.Fatalf("API peer's replay = %s (%v), want %s", got, err, frame)
				}
			}
		})
	}
}

// secondHookProcess is a second server process on database: a pool of its own (and so a listening
// connection and a lock of its own), its own document service and its own in-process conversation
// relay, as a second envoy-dispatch process holds. It answers that process's server once that
// process hears test hooks. register starts the process's listener and returns before it has
// dialed, and a call waits only for the processes holding a test-hook lock when it is sent
// (testHookFanout.call): a call sent sooner answers 200 without this process, which never hears
// it, so a viewer here waits for a frame that never comes. The process takes its lock only once
// it listens (testHookFanout.dial), so from then on every call reaches it and waits for its
// acknowledgement. The wait is the one the caller makes for its own lock (awaitOwnLock), on the
// shared wait's context (testwait.Context), whose one bound is the test binary's deadline: how
// long a loaded machine takes to connect is not under test. Its cleanups wait for the process's
// background work and its document service's shutdown through the shared wait too.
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
