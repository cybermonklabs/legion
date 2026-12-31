//go:build testhooks

package conversations_test

import (
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const agentSubscriptionExitWarning = "dispatch: stopped waiting for agent-stream subscriptions at exit"

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the process-wide default logger (captureLog, logtest.SetDefault).
func TestDispatchAgentSubscriptionsStopWaitingAtExitDeadline(t *testing.T) {
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn := dialShutdownAgentStream(t, hold.URL())
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: agentstream.NewNATS(conn)}, nil)
	clients := []*testserver.SocketClient{rig.DialBuild(t, "dev", apitest.AsUser("alice")), rig.DialBuild(t, "dev", apitest.AsUser("alice"))}
	for _, client := range clients {
		client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
		client.AgentFrame(t, "agent", access.AgentEventResponderForTest)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	logged := apitest.CaptureLog(t)
	rig.Stop()
	deadline := time.Now().Add(time.Second)
	var continued time.Time
	testnats.AnswersWithin(t, 10*time.Second, "shutdown to continue past the live sockets with the NATS write still held", func() error {
		core.NatsExitWaitArmForTest(api.ServerNatsExitForTest(rig.Served), deadline)
		api.ServerWaitBackgroundForTest(rig.Served)
		continued = time.Now()
		return nil
	})
	testnats.RequireLockHeld(t, conn)
	if late := continued.Sub(deadline); late < 0 || late > time.Second {
		t.Errorf("shutdown continued %s after the exit deadline, want between 0 and 1s", late)
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	for _, client := range clients {
		if code, _ := client.CloseCode(t); code != gws.CloseServiceRestart {
			t.Errorf("live socket closed with %d, want service restart (1012)", code)
		}
	}
	warning := logged.Lines(agentSubscriptionExitWarning)
	if strings.Count(warning, agentSubscriptionExitWarning) != 1 ||
		!strings.Contains(warning, "level=WARN") || !strings.Contains(warning, "subscriptions=2") {
		t.Fatalf("shutdown logged %q, want one warning counting two agent subscriptions", logged.String())
	}
	t.Logf("shutdown continued %s after the exit deadline with the NATS write still held: %s", continued.Sub(deadline).Round(time.Millisecond), strings.TrimSpace(warning))
}

func TestDispatchHealthyAgentSubscriptionsFinishBeforeShutdownContinues(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := dialShutdownAgentStream(t, url)
	release, finish := apitest.HeldUntilReleased(t)
	defer finish()
	source := heldAgentUnsubscribe{
		Source: agentstream.NewNATS(conn), release: release,
		entered: make(chan struct{}), ended: make(chan struct{}),
	}
	logged, logger := apitest.ServerLog()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Logger: logger}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	client.AgentFrame(t, "agent", access.AgentEventResponderForTest)

	rig.Stop()
	ids, continued := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		core.NatsExitWaitArmForTest(api.ServerNatsExitForTest(rig.Served), time.Now().Add(apitest.PastTheRun))
		api.ServerWaitBackgroundForTest(rig.Served)
		select {
		case <-source.ended:
			continued <- true
		default:
			continued <- false
		}
	}()
	if code, _ := client.CloseCode(t); code != gws.CloseServiceRestart {
		t.Fatalf("live socket closed with %d, want service restart (1012)", code)
	}
	testwait.Receive(t, "the real NATS unsubscribe to reach its completion gate", source.entered)
	id := testwait.Receive(t, "the shutdown wait's goroutine to start", ids)
	apitest.AwaitParked(t, "shutdown", id, apitest.WorkWaitState, "(*LiveSocketSet).Wait", func() string {
		select {
		case <-continued:
			return "shutdown continued without joining the live socket while its agent subscription was ending"
		default:
			return ""
		}
	})
	finish()
	if !testwait.Receive(t, "shutdown to continue after the agent subscription ends", continued) {
		t.Fatal("shutdown continued before the agent subscription returned")
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	if warning := logged.Lines(agentSubscriptionExitWarning); warning != "" {
		t.Fatalf("healthy shutdown logged an agent subscription timeout: %s", warning)
	}
}

type heldAgentUnsubscribe struct {
	agentstream.Source
	release <-chan struct{}
	entered chan struct{}
	ended   chan struct{}
}

func (s heldAgentUnsubscribe) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	stop, err := s.Source.Subscribe(sessionID, deliver)
	if err != nil {
		return nil, err
	}
	return func() {
		stop()
		close(s.entered)
		<-s.release
		close(s.ended)
	}, nil
}

func dialShutdownAgentStream(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	emptyEnv := func(string) (string, bool) { return "", false }
	conn, err := envoybustest.Dial("dispatch-agent-stream", []string{url}, emptyEnv, envoybustest.WithConnectInBackground(), envoybustest.WithSilentCutDetection())
	if err != nil {
		t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
	}
	testcleanup.Add(t, conn.Close)
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
	return conn
}
