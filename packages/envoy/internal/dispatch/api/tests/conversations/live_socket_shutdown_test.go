//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSocketsOpeningAsDispatchShutsDownCloseWithServiceRestart(t *testing.T) {
	t.Parallel()
	held := clocktest.Held()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Clock: held, LiveSocketClock: held}, nil)

	const pages = 16
	serving := make([]*testserver.SocketClient, pages)
	for i := range serving {
		serving[i] = rig.DialBuild(t, "dev", apitest.AsUser("alice"))
	}
	rig.Sockets(t, pages)

	type pageRun struct {
		opened   int
		failures []error
		refused  bool
	}
	start, joined := make(chan struct{}), make(chan struct{})
	joinReturned := sync.OnceFunc(func() { close(joined) })
	defer joinReturned()
	pagesCtx, cancelPages := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	testcleanup.Add(t, func() {
		cancelPages()
		testwait.Returns(t, "every page's dialing goroutine to return once the pages were cancelled", workers.Wait)
	})
	dialed := make(chan struct{}, pages)
	runs := make(chan pageRun, pages)
	for range pages {
		workers.Go(func() {
			var run pageRun
			defer func() { runs <- run }()
			select {
			case <-start:
			case <-pagesCtx.Done():
				return
			}
			for last := false; !last && pagesCtx.Err() == nil; {
				select {
				case <-joined:
					last = true
				default:
				}
				conn, release, status, err := dialLiveSocketAsAlice(pagesCtx, testserver.LiveSocketOfBuild(rig, "dev"))
				run.opened++
				if run.opened == 1 {
					dialed <- struct{}{}
				}
				switch {
				case last && err == nil:
					release()
					run.failures = append(run.failures, errors.New("a socket dialed once shutdown's join returned was upgraded; want 503 SHUTTING_DOWN"))
				case last:
					run.refused = status == http.StatusServiceUnavailable
					if !run.refused {
						run.failures = append(run.failures, fmt.Errorf("a socket dialed once shutdown's join returned: %w; want 503 SHUTTING_DOWN", err))
					}
				case err != nil && status != http.StatusServiceUnavailable:
					run.failures = append(run.failures, err)
				case err == nil:
					if err := endsWithServiceRestart(conn); err != nil {
						run.failures = append(run.failures, err)
					}
					release()
				}
			}
		})
	}

	close(start)
	for range pages {
		testwait.Receive(t, "each page's first dial before the signal", dialed)
	}
	rig.Stop()
	returned := make(chan struct{})
	go func() {
		api.ServerBackgroundForTest(rig.Served).Stop()
		api.ServerWaitBackgroundForTest(rig.Served)
		close(returned)
	}()
	testwait.Receive(t, "shutdown's stop and join to return after the signal", returned)
	joinReturned()

	opened, refused := 0, 0
	for range pages {
		run := testwait.Receive(t, "each page's dials to end, every socket it opened ended by Dispatch", runs)
		opened += run.opened
		if run.refused {
			refused++
		}
		for _, err := range run.failures {
			t.Error(err)
		}
	}
	t.Logf("%d sockets served at the signal; %d dialed while Dispatch shut down, %d of them once its join returned", pages, opened, refused)
	if refused != pages {
		t.Fatalf("%d pages were refused 503 SHUTTING_DOWN once the join returned, want every one (%d)", refused, pages)
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != 0 {
		t.Fatalf("%d sockets in the server's set after its join returned", len(open))
	}
	for i, client := range serving {
		if code, _ := client.CloseCode(t); code != gws.CloseServiceRestart {
			t.Errorf("socket %d, open at the signal, closed with %d, want 1012", i, code)
		}
	}
}

func dialLiveSocketAsAlice(ctx context.Context, url string) (*gws.Conn, func(), int, error) {
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	stop := func() bool { return false }
	dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
		return conn, nil
	}
	conn, response, err := dialer.DialContext(ctx, url, apitest.AsUser("alice"))
	if err != nil {
		stop()
		status, code := "no response", 0
		if response != nil {
			status, code = response.Status, response.StatusCode
		}
		return nil, nil, code, fmt.Errorf("open %s: %v (%s)", url, err, status)
	}
	return conn, func() {
		stop()
		_ = conn.Close()
	}, http.StatusSwitchingProtocols, nil
}

func endsWithServiceRestart(conn *gws.Conn) error {
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			if gws.IsCloseError(err, gws.CloseServiceRestart) {
				return nil
			}
			return fmt.Errorf("a socket opened as Dispatch shut down ended with %v, want 1012", err)
		}
	}
}

const abandonedAgentWork = "stopped waiting for agent-stream"

func TestDispatchAgentSubscriptionsJoinTerminatedTransportAtExitDeadline(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	conn := dialShutdownAgentStream(t, hold.URL())
	transport := agentstream.NewNATS(conn)
	release, finish := apitest.HeldUntilReleased(t)
	defer finish()
	source := exitedAgentUnsubscribe{Source: transport, returned: make(chan time.Time, 2), release: release}
	logged, logger := apitest.ServerLog()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{AgentStream: source, Logger: logger}, nil)
	clients := []*testserver.SocketClient{rig.DialBuild(t, "dev", apitest.AsUser("alice")), rig.DialBuild(t, "dev", apitest.AsUser("alice"))}
	for _, client := range clients {
		client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
		client.AgentFrame(t, "agent", access.AgentEventResponderForTest)
	}
	hold.HoldStalledWrite(t, conn)
	if t.Failed() {
		return
	}

	rig.Stop()
	deadline := time.Now().Add(time.Second)
	continued := make(chan time.Time, 1)
	go func() {
		transport.ArmExit(deadline)
		core.NatsExitWaitArmForTest(api.ServerNatsExitForTest(rig.Served), deadline)
		api.ServerBackgroundForTest(rig.Served).Stop()
		api.ServerWaitBackgroundForTest(rig.Served)
		transport.Close()
		continued <- time.Now()
	}()
	for i := range clients {
		returned := testwait.Receive(t, fmt.Sprintf("agent subscription %d of %d to have its transport unsubscribe return once the agent stream's exit cut its stalled writer", i+1, len(clients)), source.returned)
		if late := returned.Sub(deadline); late < 0 || late > time.Second {
			t.Fatalf("an agent subscription's transport unsubscribe returned %s after the exit deadline, want between 0 and 1s: only the agent stream's exit releases its stalled writer", late)
		}
	}
	testwait.Quiet(t, "the background wait's return while the agent subscriptions whose transport returned still run", continued, 500*time.Millisecond,
		"the test holds each agent subscription after its transport unsubscribe returned at the exit deadline, and a full join of agent subscriptions waits for those subscriptions")
	if running := api.ServerBackgroundForTest(rig.Served).Running(); running["agent_subscriptions"] != 2 {
		t.Fatalf("shutdown counts %v past the transport exit, want both held agent subscriptions", running)
	}

	released := time.Now()
	finish()
	var joinedAt time.Time
	testnats.AnswersWithin(t, 10*time.Second, "shutdown to join the released subscriptions and their transport", func() error {
		joinedAt = <-continued
		return nil
	})
	if joinedAt.Before(released) {
		t.Fatalf("the background wait returned at %s, before the agent subscriptions it joins were released at %s", joinedAt, released)
	}
	if !conn.IsClosed() {
		t.Fatalf("the joined dedicated agent transport is %v, want CLOSED", conn.Status())
	}
	if open := core.LiveSocketSetAllForTest(api.ServerLiveSocketsForTest(rig.Served)); len(open) != 0 {
		t.Errorf("shutdown continued with %d live socket handlers still running", len(open))
	}
	for _, client := range clients {
		if code, _ := client.CloseCode(t); code != gws.CloseServiceRestart {
			t.Errorf("live socket closed with %d, want service restart (1012)", code)
		}
	}
	if line := logged.Lines(abandonedAgentWork); line != "" {
		t.Fatalf("joined shutdown reported abandoned agent subscriptions: %s", line)
	}
}

type exitedAgentUnsubscribe struct {
	agentstream.Source
	returned chan time.Time
	release  <-chan struct{}
}

func (s exitedAgentUnsubscribe) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	stop, err := s.Source.Subscribe(sessionID, deliver)
	if err != nil {
		return nil, err
	}
	return func() {
		stop()
		s.returned <- time.Now()
		<-s.release
	}, nil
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
		api.ServerBackgroundForTest(rig.Served).Stop()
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
	apitest.AwaitParked(t, "shutdown", id, apitest.WorkWaitState, "duty.(*Work).Wait", func() string {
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
	if line := logged.Lines(abandonedAgentWork); line != "" {
		t.Fatalf("healthy shutdown logged an agent subscription timeout: %s", line)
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
