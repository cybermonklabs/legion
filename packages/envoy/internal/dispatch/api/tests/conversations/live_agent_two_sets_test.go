//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const twoSetsTurn = "turn"

type twoSetsRig struct {
	sets    [2]*agentstreamtest.Set
	source  askedSource
	fake    *clocktest.Fake
	handler http.Handler
	served  *api.ServerForTest
}

type askedSource struct {
	agentstream.Source
	ended chan error
}

func (s askedSource) Replay(ctx context.Context, sessionID string) (agentstream.Frame, error) {
	frame, err := s.Source.Replay(ctx, sessionID)
	s.ended <- err
	return frame, err
}

func newTwoSetsRig(t *testing.T, down ...int) *twoSetsRig {
	t.Helper()
	rig := &twoSetsRig{sets: agentstreamtest.StartSets(t, apitest.InterruptTestSession), fake: clocktest.New(time.Now())}
	for _, set := range down {
		rig.sets[set].Stop(t)
	}
	rig.serve(t, [2]string{rig.sets[0].URL(), rig.sets[1].URL()}, down...)
	return rig
}

func (r *twoSetsRig) serve(t *testing.T, urls [2]string, down ...int) (conns [2]*natsgo.Conn) {
	t.Helper()
	for i, set := range r.sets {
		conns[i] = set.Dispatch(t, urls[i])
	}
	for i, conn := range conns {
		if len(down) == 0 || down[0] != i {
			agentstreamtest.AwaitConnected(t, conn)
		}
	}
	r.source = askedSource{
		Source: agentstream.NewPair(r.fake, agentstream.NewNATS(conns[0]), agentstream.NewNATS(conns[1])),
		ended:  make(chan error, 64),
	}
	r.handler, _, _, r.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: r.source, Clock: r.fake})
	return conns
}

func (r *twoSetsRig) openPage(t *testing.T) *testserver.GatedStream {
	t.Helper()
	page := testserver.NewGatedStream()
	close(page.Gate)
	stopOnCleanup(t, "agent", api.ServerStartAgentSubscriptionForTest(r.served, t.Context(), page, "agent", apitest.InterruptTestSession))
	return page
}

func (r *twoSetsRig) pass(t *testing.T, wait time.Duration) {
	t.Helper()
	at := r.fake.Now().Add(wait)
	r.fake.AwaitArmedAt(t, "the page's next word to the agent", at)
	r.fake.Set(at)
}

func (r *twoSetsRig) lose(t *testing.T, set int) {
	t.Helper()
	r.change(t, r.sets[set].Stop)
}

func (r *twoSetsRig) change(t *testing.T, change func(testing.TB)) {
	t.Helper()
	stop, err := r.source.Subscribe("unheard", func(agentstream.Frame) {})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if _, err := r.source.Source.Replay(testwait.Context(t), "unheard"); err == nil {
		t.Fatal("a session that nobody serves answered a replay")
	}
	ends := r.source.Disconnected("unheard")
	change(t)
	testwait.Receive(t, "a view that has heard nothing to end at the change", ends)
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
				rig.pass(t, access.AgentStreamWatchIntervalForTest)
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

func TestThePageOfAnAgentThatMovesGoesOnFromTheSetItMovedTo(t *testing.T) {
	t.Parallel()
	const first, second = 0, 1
	for name, losesTheLeftSet := range map[string]bool{"both sets stay up": false, "the set that the agent has left is lost": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newTwoSetsRig(t)
			leave := rig.sets[first].StandIn(t, apitest.InterruptTestSession, twoSetsTurn)
			page := rig.openPage(t)
			agentFrameOf(t, page, access.AgentEventResponderForTest)
			agentFrameOf(t, page, access.AgentEventReplayForTest)
			agentFrameOf(t, page, access.AgentEventFrameForTest)
			testwait.Receive(t, "the page's first question to end", rig.source.ended)

			for _, move := range [][2]int{{first, second}, {second, first}} {
				from, to := move[0], move[1]
				leave()
				if losesTheLeftSet {
					rig.sets[from].Stop(t)
					awaitAgentViewEnd(t, page)
					page = rig.openPage(t)
					rig.awaitUnanswered(t)
					rig.pass(t, access.AgentStreamReplayTimeoutForTest)
					if data := agentFrameOf(t, page, access.AgentEventResponderForTest); data != `{"v":1,"responding":true}` {
						t.Errorf("with the agent between two sets and one of them lost, the page hears %s, want that it waits", data)
					}
					rig.awaitUnanswered(t)
				}
				leave = rig.sets[to].StandIn(t, apitest.InterruptTestSession, twoSetsTurn)
				if losesTheLeftSet {
					rig.pass(t, access.AgentStreamReplayTimeoutForTest)
					agentFrameOf(t, page, access.AgentEventReplayForTest)
					testwait.Receive(t, "the page's question to be answered", rig.source.ended)
				} else {
					rig.pass(t, access.AgentStreamWatchIntervalForTest)
				}
				agentFrameOf(t, page, access.AgentEventFrameForTest)
				if losesTheLeftSet {
					rig.change(t, rig.sets[from].Start)
				}
			}
			expectInterrupt(t, testserver.PostInterrupt(t, rig.handler, twoSetsTurn), twoSetsTurn, agentstream.Stopped, []string{}, "")
		})
	}
}

func (r *twoSetsRig) awaitUnanswered(t *testing.T) {
	t.Helper()
	if err := testwait.Receive(t, "the page's question to end", r.source.ended); err == nil || errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("a question with one set lost ends with %v, want an error that does not say that nobody serves the session", err)
	}
}

func awaitAgentViewEnd(t *testing.T, page *testserver.GatedStream) {
	t.Helper()
	for {
		switch frame := page.Next(t, "the end of the page's view").(type) {
		case access.LiveEnded:
			return
		case core.LiveAgentFrame:
			if frame.Event != access.AgentEventFrameForTest {
				t.Fatalf("frame = %+v, want the view to end", frame)
			}
		default:
			t.Fatalf("frame = %+v, want the view to end", frame)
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
				rig.pass(t, access.AgentStreamReplayTimeoutForTest)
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

// The clock stands still while the second set is silent, so Steps would not answer if it waited for that set.
func TestStepsLinksALiveAgentBehindManySessionsThatNobodyServes(t *testing.T) {
	t.Parallel()
	const first, second = 0, 1
	var sessions []string
	for range 9 {
		sessions = append(sessions, uuid.NewString())
	}
	sessions = append(sessions, apitest.InterruptTestSession)
	for _, silent := range []bool{true, false} {
		name := "the second set refuses Dispatch's orders"
		if silent {
			name = "the second set is silent"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := &twoSetsRig{sets: agentstreamtest.StartSets(t, apitest.InterruptTestSession), fake: clocktest.New(time.Now())}
			hold := testnats.StartHandshakeHold(t, rig.sets[second].URL())
			if !silent {
				rig.sets[second].RefuseDispatch(t)
			}
			conns := rig.serve(t, [2]string{rig.sets[first].URL(), hold.URL()})
			rig.sets[first].StandIn(t, apitest.InterruptTestSession, twoSetsTurn)
			if silent {
				t.Cleanup(hold.Release)
				rig.change(t, func(t testing.TB) { hold.HoldReconnectUntilEnded(t, conns[second]) })
			}

			linked := make(chan []string, 1)
			go func() {
				linked <- issues.SessionsWithLiveReplayForTest(&issues.Server{Server: rig.served.Server}, t.Context(), sessions)
			}()
			asked := 1
			for testwait.Receive(t, "the live agent to answer Steps", rig.source.ended) != nil {
				asked++
			}
			if !silent {
				rig.pass(t, 2*time.Second)
			}
			if got := testwait.Receive(t, "the sessions that Steps links", linked); !slices.Equal(got, []string{apitest.InterruptTestSession}) {
				t.Errorf("Steps links %q, want the live agent's session alone", got)
			}
			if asked += len(rig.source.ended); asked != len(sessions) {
				t.Errorf("Steps asked %d sessions, want %d", asked, len(sessions))
			}
		})
	}
}
