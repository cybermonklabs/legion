//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rewindsPath = "/api/v2" + apitest.RewindsTestPath

func takeBack(t *testing.T, handler http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPost, rewindsPath, body, "alice")
}

func TestAPersonTakesAMessageOfAnAgentBack(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		answer error
		want   conversations.AgentRewindResponseForTest
	}{
		"and the agent did it":     {nil, conversations.AgentRewindResponseForTest{Outcome: "taken_back"}},
		"and the agent did it not": {fmt.Errorf("over the relay: %w", &agentstream.Refused{Reason: "Too late."}), conversations.AgentRewindResponseForTest{Outcome: "refused", Reason: "Too late."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream := agentstream.NewMemory()
			stream.SetAnswer(apitest.InterruptTestSession, row.answer)
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
			response := takeBack(t, handler, map[string]any{"cursor": "before:1", "seq": 1_798_605_000_000_004})
			if got := apitest.DecodeBody[conversations.AgentRewindResponseForTest](t, response); response.Code != http.StatusOK || got != row.want {
				t.Errorf("the request answered %d %s, want %+v", response.Code, response.Body, row.want)
			}
			want := []agentstream.Change{{Setting: "before:1", Value: "1798605000000004", Writer: "person:alice"}}
			if got := stream.Sets(apitest.InterruptTestSession); !slices.Equal(got, want) {
				t.Errorf("the agent was asked for %+v, want %+v", got, want)
			}
		})
	}
}

type rewindSource struct {
	agentstream.Source
	takeBack func(context.Context) ([]string, error)
}

func (s rewindSource) TakeBack(ctx context.Context, _, _ string, _ int64, _ string) ([]string, error) {
	return s.takeBack(ctx)
}

func TestDispatchKeepsWhichMessagesWereTakenBack(t *testing.T) {
	t.Parallel()
	var gone []string
	source := rewindSource{Source: agentstream.NewMemory(), takeBack: func(context.Context) ([]string, error) { return gone, nil }}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: withdrawalListenerURL(t)})
	first := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	second := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	stays := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	gone = []string{first.ID, second.ID, "an event of Envoy"}
	response := takeBack(t, handler, map[string]any{"cursor": "before:1", "seq": 1})
	if got := apitest.DecodeBody[conversations.AgentRewindResponseForTest](t, response); response.Code != http.StatusOK || got.Outcome != "taken_back" {
		t.Fatalf("the request answered %d %s", response.Code, response.Body)
	}
	for id, want := range map[string]bool{first.ID: true, second.ID: true, stays.ID: false} {
		if got := readWithdrawnMessage(t, handler, id).Deliveries[0].WithdrawnAt; (got != nil) != want {
			t.Errorf("message %s is withdrawn at %v, want withdrawn %t", id, got, want)
		}
	}
	if events := withdrawalEvents(t, database); len(events) != 2 || events[0].Actor.ID != "alice" || events[0].Payload.TurnID != "" {
		t.Errorf("the events are %+v, want two of alice without a turn", events)
	}
}

func TestAMarkThatDispatchCannotStoreIsSaid(t *testing.T) {
	t.Parallel()
	var gone []string
	source := rewindSource{Source: agentstream.NewMemory(), takeBack: func(context.Context) ([]string, error) { return gone, nil }}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: withdrawalListenerURL(t)})
	gone = []string{testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID}
	apitest.SeedExec(t, database, "refuse every mark", `alter table message_deliveries add check (withdrawn_at is null)`)
	response := takeBack(t, handler, map[string]any{"cursor": "before:1", "seq": 1})
	got := apitest.DecodeBody[conversations.AgentRewindResponseForTest](t, response)
	if response.Code != http.StatusOK || got.Outcome != "taken_back" || !strings.Contains(got.Reason, "could not mark") {
		t.Errorf("the request answered %d %s, want that the message was taken back and has no mark", response.Code, response.Body)
	}
}

func TestAMessageThatNoAgentTakesBackInTime(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{})
	source := rewindSource{Source: agentstream.NewMemory(), takeBack: func(ctx context.Context) ([]string, error) {
		close(asked)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	fake := clocktest.New(time.Now())
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
	response, done := make(chan *httptest.ResponseRecorder, 1), fake.Now().Add(25*time.Second)
	go func() { response <- takeBack(t, handler, map[string]any{"cursor": "before:1", "seq": 1}) }()
	testwait.Receive(t, "the request reaching the agent", asked)
	fake.AwaitArmedAt(t, "the end of the wait for the agent", done)
	fake.Set(done)
	expectSettingRefusal(t, testwait.Receive(t, "the answer after a silent agent", response), http.StatusConflict, "AGENT_NO_ANSWER", "may still be taken back")
}

func TestARequestWithoutAPlaceTakesNothingBack(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	for _, body := range []any{
		map[string]any{}, map[string]any{"cursor": "before:1"}, map[string]any{"seq": 1}, map[string]any{"cursor": "", "seq": 1},
		map[string]any{"cursor": "before:1", "seq": -1}, map[string]any{"cursor": strings.Repeat("x", 257), "seq": 1},
	} {
		expectSettingRefusal(t, takeBack(t, handler, body), http.StatusBadRequest, "REWIND_INPUT", "cursor")
	}
	if got := stream.Sets(apitest.InterruptTestSession); len(got) != 0 {
		t.Errorf("the agent was asked for %+v", got)
	}
}
