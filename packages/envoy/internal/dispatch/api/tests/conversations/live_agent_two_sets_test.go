//go:build testhooks

package conversations_test

import (
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

const twoSetsTurn = "turn"

type twoSetsRig struct {
	sets    [2]*agentstreamtest.Set
	source  agentstream.Source
	fake    *clocktest.Fake
	handler http.Handler
	served  *api.ServerForTest
}

func newTwoSetsRig(t *testing.T, down ...int) *twoSetsRig {
	t.Helper()
	rig := &twoSetsRig{sets: agentstreamtest.StartSets(t, apitest.InterruptTestSession), fake: clocktest.New(time.Now())}
	for _, set := range down {
		rig.sets[set].Stop(t)
	}
	var conns [2]*natsgo.Conn
	for i, set := range rig.sets {
		conns[i] = set.Dispatch(t, set.URL())
	}
	for i, conn := range conns {
		if len(down) == 0 || down[0] != i {
			agentstreamtest.AwaitConnected(t, conn)
		}
	}
	rig.source = agentstream.NewPair(rig.fake, agentstream.NewNATS(conns[0]), agentstream.NewNATS(conns[1]))
	rig.handler, _, _, rig.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: rig.source, Clock: rig.fake})
	return rig
}

func (r *twoSetsRig) openPage(t *testing.T) *testserver.GatedStream {
	t.Helper()
	page := testserver.NewGatedStream()
	close(page.Gate)
	stopOnCleanup(t, "agent", api.ServerStartAgentSubscriptionForTest(r.served, t.Context(), page, "agent", apitest.InterruptTestSession))
	return page
}

func (r *twoSetsRig) lose(t *testing.T, set int) {
	t.Helper()
	stop, err := r.source.Subscribe("unheard", func(agentstream.Frame) {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := r.source.Replay(testwait.Context(t), "unheard"); err == nil {
		t.Fatal("a session that nobody serves answered a replay")
	}
	lost := r.source.Disconnected("unheard")
	r.sets[set].Stop(t)
	testwait.Receive(t, "a view that has heard nothing to end at the loss", lost)
}

func (r *twoSetsRig) history(t *testing.T) (code int, body string) {
	t.Helper()
	response := historyRequest(t, r.handler, "/api/v2/agents/"+apitest.InterruptTestSession+"/stream/history?before=probe")
	return response.Code, response.Body.String()
}

func TestThePageOfAnAgentOnEitherSetWorksWhateverBecomesOfTheOther(t *testing.T) {
	t.Parallel()
	names := [2]string{"the first set", "the second set"}
	for agent, name := range names {
		other := 1 - agent
		for _, fate := range []string{"up", "down from the start", "lost while the page is open"} {
			t.Run("the agent on "+name+", the other set "+fate, func(t *testing.T) {
				t.Parallel()
				var down []int
				if fate == "down from the start" {
					down = []int{other}
				}
				rig := newTwoSetsRig(t, down...)
				rig.sets[agent].StandIn(t, apitest.InterruptTestSession, twoSetsTurn)

				page := rig.openPage(t)
				if data := agentFrameOf(t, page, access.AgentEventResponderForTest); data != `{"v":1,"responding":true}` {
					t.Fatalf("the page's first frame has data %s, want the agent there", data)
				}
				agentFrameOf(t, page, access.AgentEventReplayForTest)
				agentFrameOf(t, page, access.AgentEventFrameForTest)
				if fate == "lost while the page is open" {
					rig.lose(t, other)
				}
				rearm := rig.fake.Now().Add(access.AgentStreamWatchIntervalForTest)
				rig.fake.AwaitArmedAt(t, "the page's next re-arm of the agent", rearm)
				rig.fake.Set(rearm)
				agentFrameOf(t, page, access.AgentEventFrameForTest)

				again := rig.openPage(t)
				agentFrameOf(t, again, access.AgentEventResponderForTest)
				agentFrameOf(t, again, access.AgentEventReplayForTest)
				if code, body := rig.history(t); code != http.StatusOK || !agentstream.ValidHistoryPage(agentstream.Frame(body), apitest.InterruptTestSession) {
					t.Errorf("history = %d %s, want the agent's page", code, body)
				}
				expectInterrupt(t, testserver.PostInterrupt(t, rig.handler, twoSetsTurn), twoSetsTurn, agentstream.Stopped, []string{}, "")
			})
		}
	}
}

func TestAPageLearnsThatNobodyServesItsSessionOnlyFromBothSets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		down            []int
		responding      string
		history, refuse apicode.Code
	}{
		{"both sets up", nil, "false", apicode.AgentHistoryNoAnswer, apicode.AgentNoAnswer},
		{"the first set down", []int{0}, "true", apicode.StreamUnavailable, apicode.StreamUnavailable},
		{"the second set down", []int{1}, "true", apicode.StreamUnavailable, apicode.StreamUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newTwoSetsRig(t, row.down...)
			page := rig.openPage(t)
			if row.down != nil {
				again := rig.fake.Now().Add(access.AgentStreamReplayTimeoutForTest)
				rig.fake.AwaitArmedAt(t, "the page's next request to the agent", again)
				rig.fake.Set(again)
			}
			if data := agentFrameOf(t, page, access.AgentEventResponderForTest); data != `{"v":1,"responding":`+row.responding+`}` {
				t.Errorf("the page's first frame has data %s, want responding %s", data, row.responding)
			}
			if code, body := rig.history(t); code != row.history.Status() {
				t.Errorf("history = %d %s, want %s", code, body, row.history.Name())
			}
			stop := testserver.PostInterrupt(t, rig.handler, twoSetsTurn)
			expectStopRefusal(t, stop, row.refuse, "")
			if row.down == nil {
				expectStopCause(t, stop, "no responder")
			}
		})
	}
}
