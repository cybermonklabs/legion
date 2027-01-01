//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type replaySession struct {
	conn    *natsgo.Conn
	control *natsgo.Subscription
	asked   chan struct{}

	mu         sync.Mutex
	history    []byte
	held       bool
	unanswered []*natsgo.Msg
}

func startReplaySession(t *testing.T, url string) *replaySession {
	t.Helper()
	session := &replaySession{conn: testnats.Connect(t, url), asked: make(chan struct{}, 16)}
	control, err := session.conn.Subscribe(contracts.AgentStreamControlSubject(apitest.PlannerSessionID), func(request *natsgo.Msg) {
		var body struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(request.Data, &body) != nil || body.Type != "replay" {
			return
		}
		session.mu.Lock()
		held, history := session.held, session.history
		if held {
			session.unanswered = append(session.unanswered, request)
		}
		session.mu.Unlock()
		if !held {
			_ = request.Respond(history)
		}
		session.asked <- struct{}{}
	})
	if err != nil {
		t.Fatalf("subscribe the session's stand-in to its control subject: %v", err)
	}
	if err := session.conn.Flush(); err != nil {
		t.Fatalf("flush the session's stand-in: %v", err)
	}
	session.control = control
	return session
}

func (s *replaySession) Answer(history string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history, s.held = []byte(history), false
}

func (s *replaySession) Hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

func (s *replaySession) answerHeld(t *testing.T, index int, history string) {
	t.Helper()
	s.mu.Lock()
	request := s.unanswered[index]
	s.mu.Unlock()
	if err := request.Respond([]byte(history)); err != nil {
		t.Fatalf("answer the held replay request %d: %v", index+1, err)
	}
	if err := s.conn.Flush(); err != nil {
		t.Fatalf("flush the answer to the held replay request %d: %v", index+1, err)
	}
}

func (s *replaySession) leave(t *testing.T) {
	t.Helper()
	if err := s.control.Unsubscribe(); err != nil {
		t.Fatalf("take the session's stand-in off its control subject: %v", err)
	}
	if err := s.conn.Flush(); err != nil {
		t.Fatalf("flush the session's stand-in: %v", err)
	}
}

func (s *replaySession) Publish(t *testing.T, frame agentstream.Frame) {
	t.Helper()
	if err := s.conn.Publish(contracts.AgentStreamFramesSubject(apitest.PlannerSessionID), frame); err != nil {
		t.Fatalf("publish the session's frame: %v", err)
	}
	if err := s.conn.Flush(); err != nil {
		t.Fatalf("flush the session's frame: %v", err)
	}
}

type countedSource struct {
	agentstream.Source

	mu     sync.Mutex
	counts []*atomic.Int64
}

func (s *countedSource) Subscribe(sessionID string, deliver func(agentstream.Frame)) (func(), error) {
	count := new(atomic.Int64)
	s.mu.Lock()
	s.counts = append(s.counts, count)
	s.mu.Unlock()
	return s.Source.Subscribe(sessionID, func(frame agentstream.Frame) {
		deliver(frame)
		count.Add(1)
	})
}

func (s *countedSource) newest() *atomic.Int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.counts[len(s.counts)-1]
}

type replayRig struct {
	fake    *clocktest.Fake
	served  *api.ServerForTest
	proxy   *testnats.Proxy
	conn    *natsgo.Conn
	source  *countedSource
	session *replaySession
}

func newReplayRig(t *testing.T) *replayRig {
	t.Helper()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	conn := dialReplayAgentStream(t, proxy.URL())
	source := &countedSource{Source: agentstream.NewNATS(conn)}
	fake := clocktest.New(time.Now())
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
	return &replayRig{fake: fake, served: served, proxy: proxy, conn: conn, source: source, session: startReplaySession(t, url)}
}

func dialReplayAgentStream(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	emptyEnv := func(string) (string, bool) { return "", false }
	conn, err := envoybustest.Dial("dispatch-agent-stream", []string{url}, emptyEnv, envoybustest.WithConnectInBackground(), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("dial Dispatch's agent-stream connection: %v", err)
	}
	testcleanup.Add(t, conn.Close)
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect", conn.IsConnected)
	return conn
}

func (r *replayRig) start(t *testing.T) *testserver.GatedStream {
	t.Helper()
	stream := testserver.NewGatedStream()
	stopOnCleanup(t, "agent", api.ServerStartAgentSubscriptionForTest(r.served, t.Context(), stream, "agent", apitest.PlannerSessionID))
	return stream
}

func (r *replayRig) Open(t *testing.T) *testserver.GatedStream {
	t.Helper()
	stream := r.start(t)
	testwait.Receive(t, "the session's stand-in to get the view's replay request", r.session.asked)
	return stream
}

func (r *replayRig) publishHeld(t *testing.T, frame agentstream.Frame) {
	t.Helper()
	count := r.source.newest()
	before := count.Load()
	r.session.Publish(t, frame)
	testwait.Eventually(t, "the session's frame to reach the view", func() bool { return count.Load() > before })
}

func (r *replayRig) endByDrop(t *testing.T) {
	t.Helper()
	r.session.Answer(`{"v":1,"kind":"replay","n":1}`)
	first := r.Open(t)
	close(first.Gate)
	agentFrameOf(t, first, access.AgentEventResponderForTest)
	agentFrameOf(t, first, access.AgentEventReplayForTest)
	r.proxy.Cut()
	if reason := testserver.EndedReasonOf(t, first.Next(t, "the end of the view the drop ended"), "agent"); reason != access.LiveEndedBehindForTest {
		t.Fatalf("the view open when Dispatch's NATS connection dropped ended %q, want behind", reason)
	}
	r.proxy.Restore()
	testwait.Eventually(t, "Dispatch's agent-stream connection to connect again", r.conn.IsConnected)
}

func (r *replayRig) endByOverflow(t *testing.T) {
	t.Helper()
	life := r.source.Disconnected(apitest.PlannerSessionID)
	requireLife := func() {
		select {
		case <-life:
			t.Fatal("Dispatch's agent-stream connection (dispatch-agent-stream) lost a life while the row overflowed the view, so the session's frames could not all reach the view, and the view could end by that loss and not by its overflow")
		default:
		}
	}
	r.session.Answer(`{"v":1,"kind":"replay","n":1}`)
	first := r.Open(t)
	const size = 512 << 10
	frames := int64(access.AgentStreamBufferBytesForTest/size + 1)
	count := r.source.newest()
	for index := range frames {
		r.session.Publish(t, paddedFrame(int(index), size))
	}
	testwait.Eventually(t, "every frame of the session to reach the view whose page reads nothing",
		func() bool {
			requireLife()
			return count.Load() >= frames
		})
	close(first.Gate)
	for {
		frame := first.Next(t, "the end of the view that fell behind")
		if _, ok := frame.(core.LiveAgentFrame); ok {
			continue
		}
		requireLife()
		if reason := testserver.EndedReasonOf(t, frame, "agent"); reason != access.LiveEndedBehindForTest {
			t.Fatalf("the view that fell past its budget ended %q, want behind", reason)
		}
		return
	}
}

func TestAnAgentViewSendsNoFrameOfTheSessionBeforeItsReplay(t *testing.T) {
	t.Parallel()
	opens := []struct {
		name   string
		before func(rig *replayRig, t *testing.T)
	}{
		{name: "a first open", before: func(*replayRig, *testing.T) {}},
		{name: "an open again after a drop of Dispatch's NATS connection", before: (*replayRig).endByDrop},
		{name: "an open again after an overflow behind end", before: (*replayRig).endByOverflow},
	}
	cases := []struct {
		name string
		run  func(t *testing.T, rig *replayRig)
	}{
		{name: "no replay in time", run: noReplayInTime},
		{name: "a late answer", run: lateAnswer},
		{name: "an empty history", run: emptyHistory},
		{name: "the session leaves", run: sessionLeaves},
	}
	for _, open := range opens {
		for _, test := range cases {
			t.Run(open.name+", "+test.name, func(t *testing.T) {
				t.Parallel()
				rig := newReplayRig(t)
				open.before(rig, t)
				life := rig.source.Disconnected(apitest.PlannerSessionID)
				test.run(t, rig)
				select {
				case <-life:
					t.Fatal("Dispatch's agent-stream connection lost a life while the row ran, so the view it judged could have ended by that and not by its replay")
				default:
				}
			})
		}
	}
}

func openHeld(t *testing.T, rig *replayRig) (*testserver.GatedStream, time.Time) {
	t.Helper()
	rig.session.Hold()
	view := rig.Open(t)
	close(view.Gate)
	rig.fake.Set(rig.fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
	if data := agentFrameOf(t, view, access.AgentEventResponderForTest); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view's first frame has data %s, want the responder verdict of a session that answers", data)
	}
	testwait.Receive(t, "the session's stand-in to get the view's second replay request", rig.session.asked)
	return view, rig.fake.Now().Add(access.AgentStreamReplayTimeoutForTest)
}

func noReplayInTime(t *testing.T, rig *replayRig) {
	t.Helper()
	const replay = `{"v":1,"kind":"replay","n":2}`
	const frame = `{"v":1,"kind":"message","seq":1}`
	view, nextAsk := openHeld(t, rig)
	rig.publishHeld(t, agentstream.Frame(frame))
	rig.session.Answer(replay)
	rig.fake.AwaitArmedAt(t, "the view's third replay request", nextAsk)
	rig.fake.Set(nextAsk)
	if data := agentFrameOf(t, view, access.AgentEventReplayForTest); data != replay {
		t.Fatalf("the view's replay has data %s, want %s", data, replay)
	}
	if data := agentFrameOf(t, view, access.AgentEventFrameForTest); data != frame {
		t.Fatalf("the frame after the replay has data %s, want the frame the session published while its replay was held", data)
	}
}

func lateAnswer(t *testing.T, rig *replayRig) {
	t.Helper()
	const replay = `{"v":1,"kind":"replay","n":3}`
	const held = `{"v":1,"kind":"message","seq":1}`
	const next = `{"v":1,"kind":"message","seq":2}`
	view, _ := openHeld(t, rig)
	rig.publishHeld(t, agentstream.Frame(held))
	rig.session.answerHeld(t, 0, replay)
	if data := agentFrameOf(t, view, access.AgentEventReplayForTest); data != replay {
		t.Fatalf("the view's replay has data %s, want the session's late answer %s to the first request", data, replay)
	}
	if data := agentFrameOf(t, view, access.AgentEventFrameForTest); data != held {
		t.Fatalf("the frame after the late answer has data %s, want the frame the view held", data)
	}
	rig.session.answerHeld(t, 1, `{"v":1,"kind":"replay","n":4}`)
	rig.session.Publish(t, agentstream.Frame(next))
	if data := agentFrameOf(t, view, access.AgentEventFrameForTest); data != next {
		t.Fatalf("the frame after the session's second answer has data %s, want its next live frame", data)
	}
}

func emptyHistory(t *testing.T, rig *replayRig) {
	t.Helper()
	const first = `{"v":1,"kind":"message","seq":1}`
	const second = `{"v":1,"kind":"message","seq":2}`
	rig.session.Answer("")
	view := rig.Open(t)
	close(view.Gate)
	if data := agentFrameOf(t, view, access.AgentEventResponderForTest); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view's first frame has data %s, want the responder verdict of a session that answers", data)
	}
	rig.session.Publish(t, agentstream.Frame(first))
	if data := agentFrameOf(t, view, access.AgentEventFrameForTest); data != first {
		t.Fatalf("the view's frame after the empty history has data %s, want the session's first frame", data)
	}
	rig.fake.Set(rig.fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
	rig.session.Publish(t, agentstream.Frame(second))
	if data := agentFrameOf(t, view, access.AgentEventFrameForTest); data != second {
		t.Fatalf("the view's frame after agentStreamReplayTimeout has data %s, want the session's second frame", data)
	}
}

func sessionLeaves(t *testing.T, rig *replayRig) {
	t.Helper()
	view, nextAsk := openHeld(t, rig)
	rig.publishHeld(t, agentstream.Frame(`{"v":1,"kind":"message","seq":1}`))
	rig.session.leave(t)
	rig.fake.AwaitArmedAt(t, "the view's third replay request", nextAsk)
	rig.fake.Set(nextAsk)
	ended := view.Next(t, "the end of the held view at the replay request that found nobody listening")
	if reason := testserver.EndedReasonOf(t, ended, "agent"); reason != access.LiveEndedBehindForTest {
		t.Fatalf("the held view whose session left ended %q, want behind", reason)
	}
	again := rig.start(t)
	close(again.Gate)
	if data := agentFrameOf(t, again, access.AgentEventResponderForTest); data != `{"v":1,"responding":false}` {
		t.Fatalf("the view opened again after the session left has data %s, want the responder answer of false", data)
	}
}

func paddedFrame(seq, size int) agentstream.Frame {
	head := fmt.Sprintf(`{"seq":%d,"pad":"`, seq)
	return agentstream.Frame(head + strings.Repeat("x", size-len(head)-len(`"}`)) + `"}`)
}

func agentFrameOf(t *testing.T, stream *testserver.GatedStream, event string) string {
	t.Helper()
	frame, ok := stream.Next(t, "the "+event+" of agent").(core.LiveAgentFrame)
	if !ok || frame.Sub != "agent" || frame.Event != event {
		t.Fatalf("frame = %+v, want the %s of agent", frame, event)
	}
	return string(frame.Data)
}

func armedCountAt(fake *clocktest.Fake, at time.Time) int {
	count := 0
	for _, armed := range fake.Armed() {
		if armed.Equal(at) {
			count++
		}
	}
	return count
}
