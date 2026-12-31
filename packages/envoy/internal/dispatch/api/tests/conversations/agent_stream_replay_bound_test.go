//go:build testhooks

package conversations_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type withheldReplay struct {
	agentstream.Source
	asked chan<- context.Context
}

func (w withheldReplay) Replay(ctx context.Context, _ string) (agentstream.Frame, error) {
	w.asked <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAReplayWhoseAnswerNeverComesEndsAtTheReplayTimeout(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		fake := clocktest.New(time.Now())
		bound := fake.Now().Add(access.AgentStreamReplayTimeoutForTest)
		asked := make(chan context.Context, 1)
		done := make(chan access.ReplayAnswerForTest, 1)
		viewer, leave := context.WithCancel(t.Context())
		defer leave()
		go func() {
			replay := api.ServerReplayAgentStreamForTest((api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Clock: fake}})), viewer, withheldReplay{asked: asked}, "ses_withheld_replay")
			done <- access.AgentStreamReplayStateForTest(&replay)
		}()
		replaying := testwait.Receive(t, "the replay to ask the session", asked)
		if deadline, set := replaying.Deadline(); set {
			t.Fatalf("the replay's wait for the session carries a deadline at %s, which can end it before its bound %s", deadline, access.AgentStreamReplayTimeoutForTest)
		}
		stillWaiting := func(when string) {
			t.Helper()
			if err := replaying.Err(); err != nil {
				t.Fatalf("%s, the replay's wait for the session ended with %v before its bound %s", when, err, access.AgentStreamReplayTimeoutForTest)
			}
			select {
			case state := <-done:
				t.Fatalf("%s, the replay answered state %d before its bound %s", when, state, access.AgentStreamReplayTimeoutForTest)
			default:
			}
			if armed := fake.Armed(); !slices.Equal(armed, []time.Time{bound}) {
				t.Fatalf("%s, the replay armed %v on the server's clock, want its bound %s at %s", when, armed, access.AgentStreamReplayTimeoutForTest, bound)
			}
		}
		stillWaiting("when the replay asked the session")
		testwait.Idle(t, access.AgentStreamReplayTimeoutForTest, "replayAgentStream arms its bound on the server's clock (s.clock().WithTimeout), which Idle does not move; "+
			"a timer of the time package that it armed itself, due within agentStreamReplayTimeout, has fired by the end of this span and ended the wait before its bound")
		stillWaiting(access.AgentStreamReplayTimeoutForTest.String() + " on the bubble's clock after the replay asked the session, with the server's clock standing still")
		fake.Set(bound)
		if err := replaying.Err(); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("at its bound the replay's wait for the session ended with %v, want its deadline", err)
		}
		if state := testwait.Receive(t, "the replay to answer once its bound ended its wait", done); state != access.ReplayUnansweredForTest {
			t.Fatalf("the replay answered state %d at its bound %s, want replayUnanswered (%d)", state, access.AgentStreamReplayTimeoutForTest, access.ReplayUnansweredForTest)
		}
	})
}
