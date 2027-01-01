//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const reviewerSessionID = "6f1c5b1e-8a3c-4b7e-9a51-0d2f3c4b5a69"

func requireNothingBeforeTheNextRefusal(t *testing.T, client *testserver.SocketClient, after string) {
	t.Helper()
	client.Send(t, testserver.LiveSubscribe("the next", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: "no view of this name"}}, ""))
	client.Refusal(t, "the next", "INVALID_FRAME")
	client.SentNothingUnread(t, after)
}

func requireRefusalStartsNothing(t *testing.T, rig *testserver.LiveSocketRig, admitted *core.LiveSocketForTest, view core.LiveView, code, what string) {
	t.Helper()
	testwait.Bubble(t, func(t testing.TB) {
		socket := access.NewLiveSocketForTest(context.Background(), nil, admitted.Credential, nil)
		defer socket.Cancel()
		socket.Caller = admitted.Caller
		stream := core.NewLiveSubscriptionStreamForTest(core.LiveSubscriptionStreamFieldsForTest{Socket: socket})
		running, refusal := api.ServerLiveKindsForTest(rig.Served)[access.LiveAgentViewForTest].Start(socket.Ctx, stream, "agent", view, nil)
		if running != nil || refusal == nil || refusal.Code != code {
			t.Errorf("the agent view of %s started %v and was refused %+v, want %s and nothing started", what, running, refusal, code)
		}
		testwait.Idle(t, time.Hour, "a view that runs re-arms its session on the server's clock every few seconds, so whatever a refused view left running has acted within the hour")
		if sent := len(socket.Queue) + len(socket.Stream); sent != 0 {
			t.Errorf("the refused agent view of %s sent %d frames, want none", what, sent)
		}
	})
}

func TestAgentStreamRelayOnlyMeasuresValidLiveTiming(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.UnixMilli(1000))
	var wire access.AgentFrameWireForTest
	for _, row := range []struct {
		name, input, want string
		millis            int64
		measured          bool
	}{
		{
			name:     "tool result",
			input:    `{"v":1,"kind":"tool-result","publishedAt":980}`,
			want:     `{"v":1,"kind":"tool-result","publishedAt":980,"relayedAt":1000}`,
			millis:   20,
			measured: true,
		},
		{
			name:     "same millisecond",
			input:    `{"v":1,"kind":"message","publishedAt":1000}`,
			want:     `{"v":1,"kind":"message","publishedAt":1000,"relayedAt":1000}`,
			measured: true,
		},
		{
			name:  "missing publish stamp",
			input: `{"v":1,"kind":"message","relayedAt":900}`,
			want:  `{"v":1,"kind":"message"}`,
		},
		{
			name:  "malformed publish stamp",
			input: `{"v":1,"kind":"message","publishedAt":{"relayedAt":950},"relayedAt":900}`,
			want:  `{"v":1,"kind":"message","publishedAt":{"relayedAt":950}}`,
		},
		{
			name:  "duplicate publish stamp cannot be measured",
			input: `{"v":1,"kind":"message","publishedAt":900,"published\u0041t":950}`,
			want:  `{"v":1,"kind":"message","publishedAt":900,"published\u0041t":950}`,
		},
		{
			name:   "publisher clock ahead",
			input:  `{"v":1,"kind":"message","publishedAt":1001}`,
			want:   `{"v":1,"kind":"message","publishedAt":1001,"relayedAt":1000}`,
			millis: -1,
		},
		{
			name:     "only the relay can set its stamp",
			input:    `{"relayed\u0041t":1,"relayedAt":2,"v":1,"kind":"messag\u0065","relayedAt":3,"publishedAt":950}`,
			want:     `{"v":1,"kind":"messag\u0065","publishedAt":950,"relayedAt":1000}`,
			millis:   50,
			measured: true,
		},
		{
			name:  "control frame",
			input: `{"v":1,"kind":"context","publishedAt":950}`,
			want:  `{"v":1,"kind":"context","publishedAt":950}`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, timing := access.AgentFrameWirePrepareForTest(&wire, []byte(row.input))
			var millis int64
			var measured bool
			if core.AgentFrameTimingClosingForTest(&timing) != 0 {
				got, millis, measured = core.AgentFrameTimingRelayForTest(timing, got, fake.Now())
			}
			if string(got) != row.want || millis != row.millis || measured != row.measured {
				t.Fatalf("got %s, %d ms, measured=%t; want %s, %d ms, measured=%t",
					got, millis, measured, row.want, row.millis, row.measured)
			}
		})
	}
}

func TestAgentStreamReportsADeploymentWithNoRelay(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	client.Refusal(t, "agent", "STREAM_UNAVAILABLE")
}

const agentViewLossBound = 2 * time.Second

func endedAsBy(t *testing.T, arrived <-chan apitest.SocketArrival, sub string, deadline time.Time) (string, bool) {
	t.Helper()
	arrival, came := testwait.Within(arrived, time.Until(deadline))
	if !came {
		return "", false
	}
	if arrival.Ended {
		t.Fatalf("the socket ended (%v) waiting for the end of %s", arrival.Err, sub)
	}
	return testserver.EndedReasonOf(t, testserver.DecodeSocketFrame(t, arrival.Data), sub), true
}

//nolint:paralleltest // it holds each view's end to agentViewLossBound's 2 s after the cut of the NATS connection, a wall-clock bound the load of the tests beside it could make it miss.
func TestEveryOpenAgentViewEndsAsBehindWhenDispatchsNATSConnectionDrops(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	conn := dialShutdownAgentStream(t, proxy.URL())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: agentstream.NewNATS(conn), Clock: clocktest.New(time.Now())}, nil)
	clients := []*testserver.SocketClient{rig.DialBuild(t, "dev", apitest.AsUser("alice")), rig.DialBuild(t, "dev", apitest.AsUser("alice"))}
	arrivals := make([]<-chan apitest.SocketArrival, len(clients))
	for index, client := range clients {
		client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
		client.AgentFrame(t, "agent", access.AgentEventResponderForTest)
		arrivals[index] = client.Arrival()
	}

	reports := conn.StatusChanged(natsgo.RECONNECTING, natsgo.DISCONNECTED)
	testcleanup.Add(t, func() { conn.RemoveStatusListener(reports) })
	deadline := time.Now().Add(agentViewLossBound)
	proxy.Cut()
	for index, arrived := range arrivals {
		reason, ended := endedAsBy(t, arrived, "agent", deadline)
		if !ended {
			status := testwait.Receive(t, "Dispatch's NATS client to report the disconnect", reports)
			t.Fatalf("the view on socket %d was still open %s after the cut of Dispatch's NATS connection, which its client reported (%s), want it ended behind by then",
				index+1, agentViewLossBound, status)
		}
		if reason != access.LiveEndedBehindForTest {
			t.Fatalf("the view on socket %d ended %q once Dispatch's NATS connection dropped, want behind", index+1, reason)
		}
	}
	testwait.Receive(t, "Dispatch's NATS client to report the disconnect", reports)
}

type heldReplay struct {
	mu    sync.Mutex
	ended error
}

func (r *heldReplay) End(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ended = err
}

func (r *heldReplay) endedWith() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ended
}

// If this test fails because it is brittle, delete it.
func TestAgentStreamRelaysTheSessionsOwnReplayThenItsLiveFrames(t *testing.T) {
	t.Parallel()
	source := &heldReplaySource{
		Memory:  agentstream.NewMemory(),
		held:    apitest.PlannerSessionID,
		asked:   make(chan *heldReplay, 1),
		release: make(chan struct{}),
	}
	release := sync.OnceFunc(func() { close(source.release) })
	defer release()
	const legacy = `{"v":1,"kind":"message","seq":7}`
	const replay = `{"v":1,"session_id":"` + apitest.PlannerSessionID + `","frames":[{"v":1,"kind":"message","seq":6,"publishedAt":1,"relayedAt":2}]}`
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(replay))
	fake := clocktest.New(time.Now())
	registry := metrics.New()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		AgentStream: source, Clock: fake, Metrics: registry,
		LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	writer := newIdleWriterHold(t)
	(*api.ServerLiveWriterBeforePickForTest(rig.Served)) = writer.beforePick
	writer.holdNext()
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	writer.WaitHeld(t)
	socket := rig.Sockets(t, 1)[0]
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	testwait.Receive(t, "the session's replay request", source.asked)

	source.Publish(apitest.PlannerSessionID, agentstream.Frame(legacy))
	publishedAt := fake.Now()
	const body = `{"v":1,"kind":"message","seq":8,"message":{"at":50,"id":"reply","parts":[],"role":"assistant","streaming":true},"extra":{"number":9007199254740993}`
	frame := fmt.Sprintf(`%s,"publishedAt":%d,"relayedAt":1}`, body, publishedAt.UnixMilli())
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(frame))
	const tool = `{"v":1,"kind":"tool-result","seq":9,"publishedAt":%d}`
	future := publishedAt.Add(time.Second).UnixMilli()
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(fmt.Sprintf(tool, future)))
	const barrier = `{"v":1,"kind":"message","seq":10}`
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(barrier))
	release()
	apitest.WaitUntil(t, "the responder, replay and four live frames queued behind the writer", func() bool {
		return len((*core.LiveSocketStreamForTest(socket))) == 6
	})
	fake.Set(publishedAt.Add(25 * time.Millisecond))
	writer.Release()

	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the first frame's data is %s, want the responder verdict", data)
	}
	if data := client.AgentFrame(t, "agent", "replay"); data != replay {
		t.Fatalf("the second frame's data is %s, want the session's replay", data)
	}
	if got := source.Watches(apitest.PlannerSessionID); got < 1 {
		t.Fatalf("the relay armed the session %d times, want at least 1", got)
	}

	if data := client.AgentFrame(t, "agent", "frame"); data != legacy {
		t.Fatalf("the legacy live frame's data is %s, want the published frame", data)
	}

	want := fmt.Sprintf(`%s,"publishedAt":%d,"relayedAt":%d}`, body, publishedAt.UnixMilli(), fake.Now().UnixMilli())
	if data := client.AgentFrame(t, "agent", "frame"); data != want {
		t.Fatalf("the timed live frame's data is %s, want %s", data, want)
	}
	want = fmt.Sprintf(`{"v":1,"kind":"tool-result","seq":9,"publishedAt":%d,"relayedAt":%d}`, future, fake.Now().UnixMilli())
	if data := client.AgentFrame(t, "agent", "frame"); data != want {
		t.Fatalf("the future-stamped frame's data is %s, want the actual relay stamp %s", data, want)
	}
	if data := client.AgentFrame(t, "agent", "frame"); data != barrier {
		t.Fatalf("the last unstamped frame's data is %s, want %s", data, barrier)
	}
	samples := apitest.Scrape(t, registry)
	if !strings.Contains(samples, "\nenvoy_dispatch_agent_frame_relay_seconds_count 1\n") ||
		!strings.Contains(samples, "\nenvoy_dispatch_agent_frame_relay_seconds_sum 0.025\n") {
		t.Fatalf("the registry must count only the timed live write and its 25ms queue wait:\n%s", samples)
	}
}

func TestAgentStreamReportsASessionNobodyAnswersFor(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetResponder(apitest.PlannerSessionID, false)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)

	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":false}` {
		t.Fatalf("the first frame's data is %s, want the no-responder verdict", data)
	}
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	if data := client.AgentFrame(t, "agent", "frame"); data != `{"v":1,"kind":"message","seq":1}` {
		t.Fatalf("the live frame's data is %s, want the published frame", data)
	}
}

type crowdedSource struct {
	*agentstream.Memory
	crowded atomic.Bool
}

func (s *crowdedSource) err() error {
	if s.crowded.Load() {
		return fmt.Errorf("over the relay: %w", agentstream.ErrTooManyViews)
	}
	return nil
}

func (s *crowdedSource) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	if err := s.err(); err != nil {
		return nil, err
	}
	return s.Memory.Replay(ctx, sessionID)
}

func (s *crowdedSource) History(context.Context, string, string) (agentstream.Frame, error) {
	return nil, s.err()
}

func (s *crowdedSource) Interrupt(_, _ context.Context, _, _, _ string) (agentstream.Frame, error) {
	return nil, s.err()
}

func (s *crowdedSource) Set(_ context.Context, _, _, _, _ string) error { return s.err() }

func TestAViewPastTheLimitOfOpenViewsSaysSoAndOpensWhenThereIsRoom(t *testing.T) {
	t.Parallel()
	source := &crowdedSource{Memory: agentstream.NewMemory()}
	source.crowded.Store(true)
	source.SetResponder(apitest.PlannerSessionID, false)
	fake := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: fake}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	next := func(want string) {
		t.Helper()
		if data := client.AgentFrame(t, "agent", "responder"); data != want {
			t.Fatalf("the page was told %s, want %s", data, want)
		}
	}
	again := func() {
		t.Helper()
		at := fake.Now().Add(access.AgentStreamWatchIntervalForTest)
		fake.AwaitArmedAt(t, "the view's next try", at)
		fake.Set(at)
	}
	next(`{"v":1,"responding":false,"reason":"too_many_views"}`)
	again()
	source.crowded.Store(false)
	again()
	next(`{"v":1,"responding":false}`)
	source.crowded.Store(true)
	again()
	next(`{"v":1,"responding":false,"reason":"too_many_views"}`)
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"late-replay"}`))
	source.crowded.Store(false)
	again()
	next(`{"v":1,"responding":true}`)
	if data := client.AgentFrame(t, "agent", "replay"); data != `{"v":1,"kind":"late-replay"}` {
		t.Fatalf("the frame after the responder has data %s, want the session's replay", data)
	}
}

type connectingSource struct {
	*agentstream.Memory
	answers chan error
}

func (s connectingSource) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	if err := <-s.answers; err != nil {
		return nil, err
	}
	return s.Memory.Replay(ctx, sessionID)
}

func TestAViewThatStillConnectsSaysNothingUntilItKnows(t *testing.T) {
	t.Parallel()
	source := connectingSource{Memory: agentstream.NewMemory(), answers: make(chan error, 1)}
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"the-replay"}`))
	fake := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: fake}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	next := func(event, want string) {
		t.Helper()
		if data := client.AgentFrame(t, "agent", event); data != want {
			t.Fatalf("the page was told %s, want %s", data, want)
		}
	}
	again := func(answer error) {
		t.Helper()
		at := fake.Now().Add(access.AgentStreamWatchIntervalForTest)
		fake.AwaitArmedAt(t, "the view's next try", at)
		source.answers <- answer
		fake.Set(at)
	}
	source.answers <- agentstream.ErrConnecting
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	again(agentstream.ErrConnecting)
	again(agentstream.ErrNoResponder)
	next("responder", `{"v":1,"responding":false}`)
	again(agentstream.ErrTooManyViews)
	next("responder", `{"v":1,"responding":false,"reason":"too_many_views"}`)
	again(agentstream.ErrConnecting)
	again(agentstream.ErrConnecting)
	fake.AwaitArmedAt(t, "the try after it", fake.Now().Add(access.AgentStreamWatchIntervalForTest))
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	again(nil)
	next("responder", `{"v":1,"responding":true}`)
	next("replay", `{"v":1,"kind":"the-replay"}`)
	next("frame", `{"v":1,"kind":"message","seq":1}`)
}

type silentDials struct {
	*agentstream.Memory
	failed chan struct{}
}

func (silentDials) Connecting(string) bool { return true }

func (s silentDials) Replay(ctx context.Context, _ string) (agentstream.Frame, error) {
	select {
	case <-s.failed:
		return nil, agentstream.ErrNoResponder
	case <-ctx.Done():
		return nil, agentstream.ErrConnecting
	}
}

func TestAViewWhoseDialsHearNothingIsNotCalledLive(t *testing.T) {
	t.Parallel()
	source := silentDials{Memory: agentstream.NewMemory(), failed: make(chan struct{})}
	fake := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: fake}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	for range 2 {
		at := fake.Now().Add(access.AgentStreamReplayTimeoutForTest)
		fake.AwaitArmedAt(t, "the view's next request", at)
		fake.Set(at)
	}
	fake.AwaitArmedAt(t, "the third request", fake.Now().Add(2*access.AgentStreamReplayTimeoutForTest))
	close(source.failed)
	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":false}` {
		t.Fatalf("the first word to the page is %s, want that the session does not answer", data)
	}
}

func TestARequestPastTheLimitOfOpenViewsSaysThatNothingWasSent(t *testing.T) {
	t.Parallel()
	source := &crowdedSource{Memory: agentstream.NewMemory()}
	source.crowded.Store(true)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	agent := "/api/v2/agents/" + apitest.InterruptTestSession
	for name, response := range map[string]*httptest.ResponseRecorder{
		"a stop":       apitest.DispatchRequest(t, handler, http.MethodPost, agent+"/interrupts", map[string]string{"turn_id": "t1"}, "alice"),
		"a setting":    pick(t, handler, "model", "opus"),
		"earlier rows": apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2"+apitest.AgentHistoryPath+"?before=cursor", nil, "alice"),
	} {
		got := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusServiceUnavailable || got.Code != "STREAM_UNAVAILABLE" || !strings.Contains(got.Error, "too many live views are open") {
			t.Errorf("%s answered %d %s", name, response.Code, response.Body)
		}
	}
}

func TestAgentStreamRearmsTheSessionAndDeliversItsReplayOnItsFirstAnswer(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetResponder(apitest.PlannerSessionID, false)
	fake := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: fake}, nil)
	rearm := func() {
		t.Helper()
		watched := source.Watches(apitest.PlannerSessionID)
		at := fake.Now().Add(access.AgentStreamWatchIntervalForTest)
		fake.AwaitArmedAt(t, "the view's next re-arm of the session", at)
		fake.Set(at)
		apitest.WaitUntil(t, "the re-arm's watch of the session", func() bool { return source.Watches(apitest.PlannerSessionID) > watched })
	}
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":false}` {
		t.Fatalf("the first frame's data is %s, want the no-responder verdict", data)
	}
	rearm()
	rearm()

	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"late-replay"}`))
	rearm()
	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the frame after the session answered has data %s, want it responding", data)
	}
	if data := client.AgentFrame(t, "agent", "replay"); data != `{"v":1,"kind":"late-replay"}` {
		t.Fatalf("the frame after the responder has data %s, want the session's replay", data)
	}
	rearm()
	rearm()
	fake.AwaitArmedAt(t, "the re-arm after both watches", fake.Now().Add(access.AgentStreamWatchIntervalForTest))
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	if data := client.AgentFrame(t, "agent", "frame"); data != `{"v":1,"kind":"message","seq":1}` {
		t.Fatalf("the frame after two re-arms has data %s, want the frame the session published: a re-arm after the session answered sent the page more", data)
	}
}

func TestAgentStreamWritesNothingToPostgres(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"replay-body"}`))
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)

	before := apitest.DatabaseFingerprint(t, rig.Database)

	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	client.AgentFrame(t, "agent", "responder")
	client.AgentFrame(t, "agent", "replay")
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"tool-result","secret":"hunter2"}`))
	client.AgentFrame(t, "agent", "frame")
	_ = client.Conn.Close()
	rig.Sockets(t, 0)

	after := apitest.DatabaseFingerprint(t, rig.Database)
	for name, digest := range after {
		if digest != before[name] {
			t.Fatalf("relaying a session's conversation wrote to %s", name)
		}
	}
}

func TestAgentStreamRefusesAViewerWithNoCredential(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)

	if status := rig.Refused(t, nil); status != http.StatusUnauthorized {
		t.Fatalf("an anonymous viewer's upgrade answered %d, want 401", status)
	}
	if got := source.Watches(apitest.PlannerSessionID); got != 0 {
		t.Fatalf("a refused viewer armed the session %d times, want 0", got)
	}
	if got := source.Viewers(apitest.PlannerSessionID); got != 0 {
		t.Fatalf("a refused viewer holds %d subscriptions to the session's frames, want 0", got)
	}
}

func TestAnAgentViewIsServedToThePersonScopeAndRefusedWithoutIt(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"replay-body"}`))
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)

	holder := rig.Dial(t, apitest.WithBearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)))
	holder.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	if data := holder.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the person-scoped token's first frame is %s, want the responder verdict", data)
	}
	if data := holder.AgentFrame(t, "agent", "replay"); data != `{"v":1,"kind":"replay-body"}` {
		t.Fatalf("the person-scoped token's second frame is %s, want the session's replay", data)
	}

	for name, token := range map[string]string{
		"a personal token holding no scope": testserver.PersonalTokenHolding(t, rig.Database),
		"the deployment's shared token":     "agent-token",
	} {
		client := rig.Dial(t, apitest.WithBearer(token))
		client.SubscribeAgent(t, "agent", reviewerSessionID)
		refusal := client.Refusal(t, "agent", apicode.OAuthScopeRequired.V1Name())
		if !strings.Contains(refusal.Message, model.ScopePerson) {
			t.Fatalf("%s was refused %q, which does not name the %s scope", name, refusal.Message, model.ScopePerson)
		}
		requireNothingBeforeTheNextRefusal(t, client, "after the agent view of "+name+" was refused")
		admitted := rig.Sockets(t, 2)
		socket := admitted[slices.IndexFunc(admitted, func(socket *core.LiveSocketForTest) bool { return !socket.Credential.Holds(model.ScopePerson) })]
		requireRefusalStartsNothing(t, rig, socket, testserver.AgentView(reviewerSessionID), apicode.OAuthScopeRequired.V1Name(), name)
		if got := source.Watches(reviewerSessionID); got != 0 {
			t.Fatalf("%s armed the session %d times, want 0", name, got)
		}
		if got := source.Viewers(reviewerSessionID); got != 0 {
			t.Fatalf("%s holds %d subscriptions to the session's frames, want 0", name, got)
		}
		if err := client.Conn.Close(); err != nil {
			t.Fatalf("close the socket of %s: %v", name, err)
		}
		rig.Sockets(t, 1)
	}
}

func TestAgentStreamRefusesASessionIdThatIsNotAUUID(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))

	ids := []string{"*", ">", "planner-session", apitest.PlannerSessionID + ".>", " "}
	for index, id := range ids {
		sub := fmt.Sprintf("agent-%d", index)
		client.SubscribeAgent(t, sub, id)
		client.Refusal(t, sub, "SESSION_ID_INPUT")
	}
	client.Send(t, testserver.LiveSubscribe("no-session", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveAgentViewForTest}}, ""))
	client.Refusal(t, "no-session", "SESSION_ID_INPUT")
	requireNothingBeforeTheNextRefusal(t, client, "after every refused session id")
	admitted := rig.Sockets(t, 1)[0]
	requireRefusalStartsNothing(t, rig, admitted, core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveAgentViewForTest}}, "SESSION_ID_INPUT", "no session")
	for _, id := range ids {
		requireRefusalStartsNothing(t, rig, admitted, testserver.AgentView(id), "SESSION_ID_INPUT", strconv.Quote(id))
		if got := source.Watches(id); got != 0 {
			t.Fatalf("a refused session id %q reached the bus %d times, want 0", id, got)
		}
		if got := source.Viewers(id); got != 0 {
			t.Fatalf("a refused session id %q holds %d subscriptions, want 0", id, got)
		}
	}
}

func TestAnAgentViewNamesItsKindAndItsSessionAlone(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	preset, query, at, session := 7, "repo=acme/widgets", "2026-10-14T09:00:00Z", apitest.PlannerSessionID
	for _, frame := range []access.LiveSubscribe{
		testserver.LiveSubscribe("a", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveAgentViewForTest, Window: &core.DeliveryLiveWindow{Preset: &preset}}, SessionID: &session}, ""),
		testserver.LiveSubscribe("b", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveAgentViewForTest, Query: &query}, SessionID: &session}, ""),
		testserver.LiveSubscribe("c", core.LiveView{DeliveryLiveView: core.DeliveryLiveView{Kind: access.LiveAgentViewForTest, At: &at}, SessionID: &session}, ""),
	} {
		client.Send(t, frame)
		client.Refusal(t, frame.Sub, "INVALID_FRAME")
	}
	if got := source.Watches(apitest.PlannerSessionID); got != 0 {
		t.Fatalf("a refused agent view armed the session %d times, want 0", got)
	}
}

func TestAnAgentViewHoldsFramesWithinTheViewersBudget(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		frames int
		size   int
	}{
		{name: "200 small frames", frames: 200, size: 1 << 10},
		{name: "20 snapshots of a large message", frames: 20, size: 300 << 10},
		{name: "the whole budget", frames: access.AgentStreamBufferBytesForTest / (1 << 20), size: 1 << 20},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := agentstream.NewMemory()
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source})
			stream := testserver.NewGatedStream()
			running := api.ServerStartAgentSubscriptionForTest(served, t.Context(), stream, "agent", apitest.PlannerSessionID)
			testcleanup.Add(t, func() { testwait.Returns(t, "the agent view's goroutine to return once stopped", running.Stop) })
			apitest.WaitUntil(t, "the view arms the session", func() bool { return source.Watches(apitest.PlannerSessionID) >= 1 })

			for index := range test.frames {
				source.Publish(apitest.PlannerSessionID, paddedFrame(index, test.size))
			}
			close(stream.Gate)

			agentFrameOf(t, stream, "responder")
			for index := range test.frames {
				if data := agentFrameOf(t, stream, "frame"); data != string(paddedFrame(index, test.size)) {
					t.Fatalf("frame %d is %d bytes, %.20q, want frame seq %d", index, len(data), data, index)
				}
			}
		})
	}
}

func TestAnAgentViewThatFallsPastItsBudgetEndsAsBehind(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source})
	stream := testserver.NewGatedStream()
	running := api.ServerStartAgentSubscriptionForTest(served, t.Context(), stream, "agent", apitest.PlannerSessionID)
	testcleanup.Add(t, func() { testwait.Returns(t, "the agent view's goroutine to return once stopped", running.Stop) })
	apitest.WaitUntil(t, "the view arms the session", func() bool { return source.Watches(apitest.PlannerSessionID) >= 1 })

	frames := access.AgentStreamBufferBytesForTest / (1 << 20)
	for index := range frames {
		source.Publish(apitest.PlannerSessionID, paddedFrame(index, 1<<20))
	}
	source.Publish(apitest.PlannerSessionID, paddedFrame(frames, 64))
	close(stream.Gate)
	if frame, ok := stream.Next(t, "the responder").(core.LiveAgentFrame); !ok || frame.Event != "responder" {
		t.Fatalf("first frame = %+v, want the responder", frame)
	}
	for last := -1; ; {
		switch frame := stream.Next(t, "the end of agent").(type) {
		case core.LiveAgentFrame:
			var seq int
			if _, err := fmt.Sscanf(string(frame.Data), `{"seq":%d,`, &seq); err != nil || frame.Event != "frame" || seq != last+1 {
				t.Fatalf("frame %+v after seq %d, want the next frame in order", frame, last)
			}
			last = seq
			continue
		case access.LiveEnded:
			if frame.Sub != "agent" || frame.Reason != "behind" {
				t.Fatalf("ended = %+v, want agent's, behind", frame)
			}
		default:
			t.Fatalf("frame = %+v, want agent's frames and then its end", frame)
		}
		break
	}
	apitest.WaitUntil(t, "the view that fell behind leaves the session's frames", func() bool { return source.Viewers(apitest.PlannerSessionID) == 0 })
}

func TestTheLastFramesOfAnAgentViewComeBeforeItsEnd(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	client.AgentFrame(t, "agent", "responder")
	const last = 60
	for index := range last {
		source.Publish(apitest.PlannerSessionID, paddedFrame(index, 64))
	}
	source.Drop(apitest.PlannerSessionID)
	for index := range last {
		if data := client.AgentFrame(t, "agent", "frame"); !strings.HasPrefix(data, fmt.Sprintf(`{"seq":%d,`, index)) {
			t.Fatalf("frame %d before the end = %s", index, data)
		}
	}
	if reason := client.EndedAs(t, "agent"); reason != access.LiveEndedDroppedForTest {
		t.Fatalf("after its last frame the view ended %q, want dropped", reason)
	}
}

func TestARelayDropEndsTheSubscriptionAsDropped(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"first-replay"}`))
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	client.AgentFrame(t, "agent", "responder")
	client.AgentFrame(t, "agent", "replay")

	source.Drop(apitest.PlannerSessionID)
	if reason := client.EndedAs(t, "agent"); reason != "dropped" {
		t.Fatalf("the dropped view ended %q, want dropped", reason)
	}
	apitest.WaitUntil(t, "the dropped view leaves the session's frames", func() bool { return source.Viewers(apitest.PlannerSessionID) == 0 })
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	client.SubscribeAgent(t, "probe", reviewerSessionID)
	client.AgentFrame(t, "probe", "responder")
	if !client.Open() {
		t.Fatalf("the socket ended with the view: %v", client.Err)
	}

	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"second-replay"}`))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	client.AgentFrame(t, "agent", "responder")
	if data := client.AgentFrame(t, "agent", "replay"); data != `{"v":1,"kind":"second-replay"}` {
		t.Fatalf("the subscribe after the drop replays %s, want the session's replay as it is now", data)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAFrameThatIsNotJSONIsSkipped(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	source := agentstream.NewMemory()
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`replay-secret not json`))
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	if data := client.AgentFrame(t, "agent", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the first frame's data is %s, want the session responding", data)
	}

	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`frame-secret not json`))
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"half-secret":`))
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":2}`))
	for _, want := range []string{`{"v":1,"kind":"message","seq":1}`, `{"v":1,"kind":"message","seq":2}`} {
		if data := client.AgentFrame(t, "agent", "frame"); data != want {
			t.Fatalf("the next frame's data is %s, want %s: a frame that is not JSON was not skipped", data, want)
		}
	}
	if !client.Open() {
		t.Fatalf("the socket ended: %v", client.Err)
	}

	client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: "agent"})
	const message = "dispatch: skipped agent frames that are not JSON"
	apitest.WaitUntil(t, "the ended view logs what it skipped", func() bool { return logs.Lines(message) != "" })
	lines := logs.Lines(message)
	if strings.Count(lines, message) != 1 || !strings.Contains(lines, "level=WARN") || !strings.Contains(lines, "skipped=3") {
		t.Fatalf("the view logged %q, want one WARN counting 3 skipped frames", lines)
	}
	if strings.Contains(logs.String(), "secret") {
		t.Fatalf("a skipped frame's bytes reached the log: %s", logs.String())
	}
}

func TestTwoAgentViewsShareOneSocket(t *testing.T) {
	t.Parallel()
	source := agentstream.NewMemory()
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"planner-replay"}`))
	source.SetResponder(reviewerSessionID, true)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "planner", apitest.PlannerSessionID)
	client.SubscribeAgent(t, "reviewer", reviewerSessionID)

	want := map[string][]string{
		"planner":  {`responder {"v":1,"responding":true}`, `replay {"v":1,"kind":"planner-replay"}`},
		"reviewer": {`responder {"v":1,"responding":true}`},
	}
	for len(want["planner"])+len(want["reviewer"]) > 0 {
		frame, ok := client.Next(t, "the views' opening frames").(core.LiveAgentFrame)
		if !ok || len(want[frame.Sub]) == 0 || want[frame.Sub][0] != frame.Event+" "+string(frame.Data) {
			t.Fatalf("frame = %+v, want the next of %v", frame, want)
		}
		want[frame.Sub] = want[frame.Sub][1:]
	}

	source.Publish(reviewerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	if data := client.AgentFrame(t, "reviewer", "frame"); data != `{"v":1,"kind":"message","seq":1}` {
		t.Fatalf("the reviewer's frame has data %s", data)
	}
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":2}`))
	if data := client.AgentFrame(t, "planner", "frame"); data != `{"v":1,"kind":"message","seq":2}` {
		t.Fatalf("the planner's frame has data %s", data)
	}

	client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: "planner"})
	apitest.WaitUntil(t, "the unsubscribed view leaves the planner's frames", func() bool { return source.Viewers(apitest.PlannerSessionID) == 0 })
	if got := source.Viewers(reviewerSessionID); got != 1 {
		t.Fatalf("the reviewer's frames have %d viewers after the planner's view stopped, want 1", got)
	}
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":3}`))
	source.Publish(reviewerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":4}`))
	if data := client.AgentFrame(t, "reviewer", "frame"); data != `{"v":1,"kind":"message","seq":4}` {
		t.Fatalf("the frame after the planner's view stopped has data %s, want the reviewer's", data)
	}
}

type heldReplaySource struct {
	*agentstream.Memory
	held    string
	asked   chan *heldReplay
	release chan struct{}
}

func (s *heldReplaySource) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	if sessionID == s.held {
		request := &heldReplay{}
		s.asked <- request
		select {
		case <-s.release:
		case <-ctx.Done():
			request.End(ctx.Err())
			return nil, ctx.Err()
		}
	}
	return s.Memory.Replay(ctx, sessionID)
}

func TestAgentStreamHoldsLiveFramesWhileATimedOutReplayIsRetriedOffItsLoop(t *testing.T) {
	t.Parallel()
	const replayFrame = `{"v":1,"kind":"late-replay"}`
	const liveFrame = `{"v":1,"kind":"message","seq":7}`
	memory := agentstream.NewMemory()
	memory.SetReplay(apitest.PlannerSessionID, agentstream.Frame(replayFrame))
	source := &heldReplaySource{Memory: memory, held: apitest.PlannerSessionID, asked: make(chan *heldReplay, 4), release: make(chan struct{})}
	fake := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: fake}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))

	retrying := func(sub string) (initial, retry *heldReplay) {
		t.Helper()
		client.SubscribeAgent(t, sub, apitest.PlannerSessionID)
		initial = testwait.Receive(t, "the first replay request of "+sub, source.asked)
		fake.Set(fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
		if data := client.AgentFrame(t, sub, "responder"); data != `{"v":1,"responding":true}` {
			t.Fatalf("the unanswered replay of %s sent responder data %s, want responding:true", sub, data)
		}
		retry = testwait.Receive(t, "the replay retry of "+sub, source.asked)
		if err := initial.endedWith(); err != nil {
			t.Fatalf("the first replay of %s ended with %v at its retry, want it open", sub, err)
		}
		memory.Publish(apitest.PlannerSessionID, agentstream.Frame(liveFrame))
		return initial, retry
	}

	initial, retry := retrying("cut")
	memory.Drop(apitest.PlannerSessionID)
	if reason := client.EndedAs(t, "cut"); reason != access.LiveEndedDroppedForTest {
		t.Fatalf("the view dropped while its retry waited ended %q, want dropped", reason)
	}
	for _, request := range []*heldReplay{initial, retry} {
		if err := request.endedWith(); !errors.Is(err, context.Canceled) {
			t.Fatalf("a request of the dropped view ended with %v, want it cancelled by the view's end", err)
		}
	}
	apitest.WaitUntil(t, "the dropped view leaves the session's frames", func() bool { return memory.Viewers(apitest.PlannerSessionID) == 0 })

	retrying("agent")
	fake.Set(fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
	testwait.Receive(t, "another replay retry", source.asked)
	close(source.release)
	if data := client.AgentFrame(t, "agent", "replay"); data != replayFrame {
		t.Fatalf("the held view's frame after its responder has data %s, want the session's replay %s before any frame it held", data, replayFrame)
	}
	if data := client.AgentFrame(t, "agent", "frame"); data != liveFrame {
		t.Fatalf("the frame after the replay has data %s, want the frame the view held while its retries waited", data)
	}
}

func TestAnAgentViewAsksAgainAtOnceWhenItsReplayGetsNoAnswerInTime(t *testing.T) {
	t.Parallel()
	const replayFrame = `{"v":1,"kind":"late-replay"}`
	const liveFrame = `{"v":1,"kind":"message","seq":7}`
	memory := agentstream.NewMemory()
	memory.SetReplay(apitest.PlannerSessionID, agentstream.Frame(replayFrame))
	source := &heldReplaySource{Memory: memory, held: apitest.PlannerSessionID, asked: make(chan *heldReplay, 4), release: make(chan struct{})}
	fake := clocktest.New(time.Now())
	registry := metrics.New()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake, Metrics: registry})
	stream := testserver.NewGatedStream()
	close(stream.Gate)
	stopOnCleanup(t, "agent", api.ServerStartAgentSubscriptionForTest(served, t.Context(), stream, "agent", apitest.PlannerSessionID))

	testwait.Receive(t, "the view's first replay request", source.asked)
	memory.Publish(apitest.PlannerSessionID, agentstream.Frame(liveFrame))
	fake.Set(fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
	agentFrameOf(t, stream, access.AgentEventResponderForTest)
	nextWatch := fake.Now().Add(access.AgentStreamWatchIntervalForTest)
	asked := testwait.Until(t, "the view to ask the session again, or to wait for its next watch", func() (asked, done bool) {
		select {
		case <-source.asked:
			return true, true
		default:
			return false, armedCountAt(fake, nextWatch) > 0
		}
	})
	if !asked {
		t.Fatalf("the view asks a session that gave no replay in time again only after %s, and holds the session's frames until then", access.AgentStreamWatchIntervalForTest)
	}
	close(source.release)
	if data := agentFrameOf(t, stream, access.AgentEventReplayForTest); data != replayFrame {
		t.Fatalf("the held view's replay has data %s, want %s", data, replayFrame)
	}
	if data := agentFrameOf(t, stream, access.AgentEventFrameForTest); data != liveFrame {
		t.Fatalf("the frame after the replay has data %s, want the one published while the view waited", data)
	}
	if samples := apitest.Scrape(t, registry); !strings.Contains(samples, "\nenvoy_dispatch_agent_replays_unanswered_total 1\n") {
		t.Fatalf("the registry must count the one replay request that got no answer in time:\n%s", samples)
	}
}

func TestAnAgentViewLeavesAtMostSixRequestsOpenAtASilentSession(t *testing.T) {
	t.Parallel()
	source := &heldReplaySource{Memory: agentstream.NewMemory(), held: apitest.PlannerSessionID, asked: make(chan *heldReplay, 4), release: make(chan struct{})}
	fake := clocktest.New(time.Now())
	registry := metrics.New()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake, Metrics: registry})
	stream := testserver.NewGatedStream()
	close(stream.Gate)
	start := fake.Now()
	stopOnCleanup(t, "agent", api.ServerStartAgentSubscriptionForTest(served, t.Context(), stream, "agent", apitest.PlannerSessionID))

	type openRequest struct {
		*heldReplay
		end time.Time
	}
	var open []openRequest
	endOldest := func() {
		t.Helper()
		oldest := open[0]
		fake.Set(oldest.end)
		apitest.WaitUntil(t, "the oldest request to end at its bound", func() bool { return oldest.endedWith() != nil })
		if err := oldest.endedWith(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the oldest request ended with %v, want its deadline", err)
		}
		open = open[1:]
	}
	most := 0
	for index, seconds := range []time.Duration{0, 2, 4, 8, 16, 26, 36, 46, 56} {
		due := start.Add(seconds * time.Second)
		for len(open) > 0 && open[0].end.Before(due) {
			endOldest()
		}
		what := fmt.Sprintf("replay request %d", index+1)
		if index > 0 {
			fake.AwaitArmedAt(t, what, due)
			fake.Set(due)
		}
		request := testwait.Receive(t, what, source.asked)
		if len(open) > 0 && open[0].end.Equal(due) {
			endOldest()
		}
		for _, older := range open {
			if err := older.endedWith(); err != nil {
				t.Fatalf("at %s, a request with its bound at %s had ended with %v", due, older.end, err)
			}
		}
		open = append(open, openRequest{request, due.Add(30 * time.Second)})
		most = max(most, len(open))
	}
	if most != 6 {
		t.Fatalf("the view had up to %d requests open at a session that stays silent, want 6", most)
	}
	if data := agentFrameOf(t, stream, access.AgentEventResponderForTest); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view of a silent session sent responder data %s, want responding:true", data)
	}
	if more := len(stream.Frames); more != 0 {
		t.Fatalf("the view of a silent session sent %d frames after its responder, want none", more)
	}
	if samples := apitest.Scrape(t, registry); !strings.Contains(samples, "\nenvoy_dispatch_agent_replays_unanswered_total 8\n") {
		t.Fatalf("the registry must count each of the eight requests that had no answer when the next one was due:\n%s", samples)
	}
}

type losableSource struct {
	*heldReplaySource
	lost chan struct{}
}

func (s losableSource) Disconnected() <-chan struct{} { return s.lost }

func TestEveryEndOfAnAgentViewEndsItsOpenRequests(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		end    func(source losableSource)
		reason string
	}{
		{name: "its unsubscribe"},
		{name: "a drop", end: func(source losableSource) { source.Drop(apitest.PlannerSessionID) }, reason: access.LiveEndedDroppedForTest},
		{name: "a lost relay", end: func(source losableSource) { close(source.lost) }, reason: access.LiveEndedBehindForTest},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source := losableSource{
				heldReplaySource: &heldReplaySource{Memory: agentstream.NewMemory(), held: apitest.PlannerSessionID, asked: make(chan *heldReplay, 4), release: make(chan struct{})},
				lost:             make(chan struct{}),
			}
			fake := clocktest.New(time.Now())
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
			stream := testserver.NewGatedStream()
			close(stream.Gate)
			running := api.ServerStartAgentSubscriptionForTest(served, t.Context(), stream, "agent", apitest.PlannerSessionID)
			stopOnCleanup(t, "agent", running)
			open := []*heldReplay{testwait.Receive(t, "the view's first replay request", source.asked)}
			for range 2 {
				fake.Set(fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
				open = append(open, testwait.Receive(t, "the view's next replay request", source.asked))
			}
			agentFrameOf(t, stream, access.AgentEventResponderForTest)
			if test.end == nil {
				testwait.Returns(t, "the unsubscribed view to end", running.Stop)
			} else {
				test.end(source)
				if reason := testserver.EndedReasonOf(t, stream.Next(t, "the end of the view"), "agent"); reason != test.reason {
					t.Fatalf("the view ended %q, want %q", reason, test.reason)
				}
			}
			for index, request := range open {
				if err := request.endedWith(); !errors.Is(err, context.Canceled) {
					t.Errorf("once the view had ended, its request %d had ended with %v, want it cancelled", index+1, err)
				}
			}
		})
	}
}

func TestAnAgentViewAsksForItsReplayOffTheReadLoop(t *testing.T) {
	t.Parallel()
	memory := agentstream.NewMemory()
	memory.SetResponder(apitest.PlannerSessionID, true)
	memory.SetResponder(reviewerSessionID, true)
	source := &heldReplaySource{Memory: memory, held: apitest.PlannerSessionID, asked: make(chan *heldReplay, 4), release: make(chan struct{})}
	testcleanup.Add(t, func() { close(source.release) })
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: clocktest.Held()}, nil)

	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "planner", apitest.PlannerSessionID)
	replay := testwait.Receive(t, "the planner's view's request for its replay", source.asked)
	client.SubscribeAgent(t, "reviewer", reviewerSessionID)
	if data := client.AgentFrame(t, "reviewer", "responder"); data != `{"v":1,"responding":true}` {
		t.Fatalf("the reviewer's first frame has data %s", data)
	}
	if ended := replay.endedWith(); ended != nil {
		t.Fatalf("the reviewer's view opened once the planner's replay had ended (%v), want it opened while that replay waited", ended)
	}

	client.Send(t, access.LiveUnsubscribe{Type: "unsubscribe", Sub: "planner"})
	apitest.WaitUntil(t, "the unsubscribed view's end", func() bool { return memory.Viewers(apitest.PlannerSessionID) == 0 })
	if cancelled := replay.endedWith(); !errors.Is(cancelled, context.Canceled) {
		t.Fatalf("the planner's replay ended %v, want it cancelled by its unsubscribe", cancelled)
	}
	memory.Publish(reviewerSessionID, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	if data := client.AgentFrame(t, "reviewer", "frame"); data != `{"v":1,"kind":"message","seq":1}` {
		t.Fatalf("the frame after the waiting view was unsubscribed has data %s, want the reviewer's", data)
	}
}

type heldRetrySource struct {
	*agentstream.Memory
	first               atomic.Bool
	retrying, cancelled chan struct{}
	held                chan struct{}
}

func (s *heldRetrySource) Replay(ctx context.Context, _ string) (agentstream.Frame, error) {
	if s.first.CompareAndSwap(false, true) {
		return nil, agentstream.ErrNoResponder
	}
	close(s.retrying)
	<-ctx.Done()
	close(s.cancelled)
	<-s.held
	return nil, ctx.Err()
}

func TestAnAgentViewIsCountedUntilItsReplayRetryReturned(t *testing.T) {
	t.Parallel()
	source := &heldRetrySource{Memory: agentstream.NewMemory(), retrying: make(chan struct{}), cancelled: make(chan struct{}), held: make(chan struct{})}
	release := sync.OnceFunc(func() { close(source.held) })
	fake := clocktest.New(time.Now())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Clock: fake}, nil)
	testcleanup.Add(t, release)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	if data := client.AgentFrame(t, "agent", access.AgentEventResponderForTest); data != noResponder {
		t.Fatalf("the view opened with %s, want %s", data, noResponder)
	}
	retryAt := fake.Now().Add(access.AgentStreamWatchIntervalForTest)
	fake.AwaitArmedAt(t, "the view's first re-arm", retryAt)
	fake.Set(retryAt)
	testwait.Receive(t, "the view to ask for its replay again", source.retrying)

	client.Send(t, live.LiveUnsubscribe{Type: "unsubscribe", Sub: "agent"})
	testwait.Receive(t, "the ended view to cancel its retry", source.cancelled)
	uncounted := make(chan struct{})
	go func() {
		rig.Served.AgentSubscriptions.Wait()
		close(uncounted)
	}()
	testwait.Quiet(t, "the end of the view's count while its retry is held", uncounted, 500*time.Millisecond,
		"the view has cancelled its retry, and no state shows whether the view still waits for the retry that the test holds")
	release()
	testwait.Receive(t, "the end of the view's count once its retry returned", uncounted)
}

type failingSource struct {
	*agentstream.Memory
	subscribe, watch error
}

func (s *failingSource) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	if s.subscribe != nil {
		return nil, s.subscribe
	}
	return s.Memory.Subscribe(sessionID, deliver)
}

func (s *failingSource) Watch(sessionID string) error {
	if s.watch != nil {
		return s.watch
	}
	return s.Memory.Watch(sessionID)
}

func TestAnAgentViewWhoseRelayFailsEndsAsDropped(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]*failingSource{
		"its subscribe": {Memory: agentstream.NewMemory(), subscribe: errors.New("nats: connection closed")},
		"its watch":     {Memory: agentstream.NewMemory(), watch: errors.New("nats: connection reconnecting")},
	} {
		t.Run(name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
			stream := testserver.NewGatedStream()
			close(stream.Gate)
			retry := fake.Now().Add(access.AgentStreamRetryForTest)
			before := armedCountAt(fake, retry)
			running := api.ServerStartAgentSubscriptionForTest(served, t.Context(), stream, "agent", apitest.PlannerSessionID)
			testcleanup.Add(t, func() { testwait.Returns(t, "the agent view's goroutine to return once stopped", running.Stop) })
			fake.AwaitArmedCountAt(t, "the failed view's retry", retry, before+1)
			if got := source.Viewers(apitest.PlannerSessionID); got != 0 {
				t.Fatalf("the failed view holds %d subscriptions to the session's frames while it waits its retry, want 0", got)
			}
			if queued := len(stream.Frames); queued != 0 {
				t.Fatalf("the failed view sent %d frames before the server's clock reached its retry (%s)", queued, access.AgentStreamRetryForTest)
			}
			fake.Set(retry)
			ended, ok := stream.Next(t, "agent's end").(access.LiveEnded)
			if !ok || ended.Sub != "agent" || ended.Reason != "dropped" {
				t.Fatalf("the first frame of a view whose relay failed = %+v, want its end, dropped", ended)
			}
			apitest.WaitUntil(t, "the failed view leaves the session's frames", func() bool {
				return source.Viewers(apitest.PlannerSessionID) == 0
			})
		})
	}
}
