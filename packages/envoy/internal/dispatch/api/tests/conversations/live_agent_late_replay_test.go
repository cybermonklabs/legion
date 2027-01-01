//go:build testhooks

package conversations_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type answerableSource struct {
	*agentstream.Memory
	asked chan *answerableReplay
}

type answerableReplay struct {
	heldReplay
	answer chan agentstream.Frame
}

func (s *answerableSource) Replay(ctx context.Context, _ string) (agentstream.Frame, error) {
	request := &answerableReplay{answer: make(chan agentstream.Frame, 1)}
	s.asked <- request
	select {
	case frame := <-request.answer:
		return frame, nil
	case <-ctx.Done():
		request.End(ctx.Err())
		return nil, ctx.Err()
	}
}

const (
	lateReplayFirst  = `{"v":1,"kind":"replay","n":1}`
	lateReplaySecond = `{"v":1,"kind":"replay","n":2}`
	lateReplayHeld   = `{"v":1,"kind":"message","seq":1}`
	lateReplayNext   = `{"v":1,"kind":"message","seq":2}`
)

type lateReplayView struct {
	fake          *clocktest.Fake
	source        *answerableSource
	registry      *metrics.Registry
	stream        *testserver.GatedStream
	running       core.LiveSubscriptionForTest
	first, second *answerableReplay
}

func openWithTwoRequests(t *testing.T) *lateReplayView {
	t.Helper()
	view := &lateReplayView{
		fake:     clocktest.New(time.Now()),
		source:   &answerableSource{Memory: agentstream.NewMemory(), asked: make(chan *answerableReplay, 4)},
		registry: metrics.New(),
		stream:   testserver.NewGatedStream(),
	}
	close(view.stream.Gate)
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: view.source, Clock: view.fake, Metrics: view.registry})
	view.running = api.ServerStartAgentSubscriptionForTest(served, t.Context(), view.stream, "agent", apitest.PlannerSessionID)
	stopOnCleanup(t, "agent", view.running)
	view.first = testwait.Receive(t, "the view's first replay request", view.source.asked)
	view.source.Publish(apitest.PlannerSessionID, agentstream.Frame(lateReplayHeld))
	view.fake.Set(view.fake.Now().Add(access.AgentStreamReplayTimeoutForTest))
	if data := agentFrameOf(t, view.stream, access.AgentEventResponderForTest); data != `{"v":1,"responding":true}` {
		t.Fatalf("the view that waits for its replay has responder data %s, want responding:true", data)
	}
	view.second = testwait.Receive(t, "the view's second replay request", view.source.asked)
	return view
}

func (v *lateReplayView) requireNextFrameIsTheLast(t *testing.T) {
	t.Helper()
	v.source.Publish(apitest.PlannerSessionID, agentstream.Frame(lateReplayNext))
	if data := agentFrameOf(t, v.stream, access.AgentEventFrameForTest); data != lateReplayNext {
		t.Fatalf("the frame after the held one has data %s, want the session's next live frame", data)
	}
	testwait.Returns(t, "the view to end", v.running.Stop)
	if more := len(v.stream.Frames); more != 0 {
		t.Fatalf("the view sent %d frames more than one replay and the session's live frames", more)
	}
}

func TestALateAnswerToTheFirstRequestOfAnAgentViewShowsWhatTheViewHeld(t *testing.T) {
	t.Parallel()
	view := openWithTwoRequests(t)
	view.fake.Set(view.fake.Now().Add(time.Second))
	if err := view.first.endedWith(); err != nil {
		t.Fatalf("the view gave up its first request before the session answered it (%v), so the answer that comes now is lost", err)
	}
	view.first.answer <- agentstream.Frame(lateReplayFirst)
	if data := agentFrameOf(t, view.stream, access.AgentEventReplayForTest); data != lateReplayFirst {
		t.Fatalf("the view's replay has data %s, want the late answer to its first request", data)
	}
	if data := agentFrameOf(t, view.stream, access.AgentEventFrameForTest); data != lateReplayHeld {
		t.Fatalf("the frame after the replay has data %s, want the one the view held", data)
	}
	apitest.WaitUntil(t, "the first answer to end the second request", func() bool { return view.second.endedWith() != nil })
	view.requireNextFrameIsTheLast(t)
	samples := apitest.Scrape(t, view.registry)
	for _, sample := range []string{
		"envoy_dispatch_agent_replays_unanswered_total 1",
		"envoy_dispatch_agent_replay_seconds_count 1",
		"envoy_dispatch_agent_replay_seconds_sum 3",
	} {
		if !strings.Contains(samples, "\n"+sample+"\n") {
			t.Errorf("the registry has no sample %q for a view that asked twice and was answered after 3s:\n%s", sample, samples)
		}
	}
}

func TestAnAgentViewSendsOneReplayOfASessionThatAnswersTwoRequests(t *testing.T) {
	t.Parallel()
	view := openWithTwoRequests(t)
	view.first.answer <- agentstream.Frame(lateReplayFirst)
	view.second.answer <- agentstream.Frame(lateReplaySecond)
	if data := agentFrameOf(t, view.stream, access.AgentEventReplayForTest); !slices.Contains([]string{lateReplayFirst, lateReplaySecond}, data) {
		t.Fatalf("the view's replay has data %s, want one of the session's two answers", data)
	}
	if data := agentFrameOf(t, view.stream, access.AgentEventFrameForTest); data != lateReplayHeld {
		t.Fatalf("the frame after the replay has data %s, want the one the view held", data)
	}
	view.requireNextFrameIsTheLast(t)
}
