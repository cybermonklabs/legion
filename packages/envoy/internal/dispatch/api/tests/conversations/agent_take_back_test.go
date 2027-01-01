//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/testwait"
)

func takeBack(t *testing.T, handler http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, agentPath, body, "alice")
}

func TestAPersonTakesAMessageOfAnAgentBack(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		answer error
		want   conversations.AgentChangeResponseForTest
	}{
		"and the agent did it":     {nil, conversations.AgentChangeResponseForTest{TakeBackTurn: "before:1", Outcome: "taken_back"}},
		"and the agent did it not": {fmt.Errorf("over the relay: %w", &agentstream.Refused{Reason: "Too late."}), conversations.AgentChangeResponseForTest{TakeBackTurn: "before:1", Outcome: "refused", Reason: "Too late."}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stream := agentstream.NewMemory()
			stream.SetAnswer(apitest.InterruptTestSession, row.answer)
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
			response := takeBack(t, handler, map[string]any{"take_back_turn": "before:1", "seq": 1_798_605_000_000_004})
			if got := apitest.DecodeBody[conversations.AgentChangeResponseForTest](t, response); response.Code != http.StatusOK || got != row.want {
				t.Errorf("the request answered %d %s, want %+v", response.Code, response.Body, row.want)
			}
			want := []agentstream.Change{{Setting: "before:1", Value: "1798605000000004", Writer: "person:alice"}}
			if got := stream.Sets(apitest.InterruptTestSession); !slices.Equal(got, want) {
				t.Errorf("the agent was asked for %+v, want %+v", got, want)
			}
		})
	}
}

// A take back that is sent again under its Idempotency-Key gets the first answer, and the agent is asked once.
func TestATakeBackSentAgainAsksTheAgentOnce(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	key, body := uuid.NewString(), map[string]any{"take_back_turn": "before:1", "seq": 4}
	first := apitest.KeyedRequest(t, handler, http.MethodPatch, agentPath, body, "alice", key)
	again := apitest.KeyedRequest(t, handler, http.MethodPatch, agentPath, body, "alice", key)
	if first.Code != http.StatusOK || again.Code != first.Code || !strings.Contains(again.Body.String(), `"outcome":"taken_back"`) {
		t.Errorf("the take back answered %d %s, and again %d %s; want the same taken_back", first.Code, first.Body, again.Code, again.Body)
	}
	if got := stream.Sets(apitest.InterruptTestSession); len(got) != 1 {
		t.Errorf("the agent was asked for %+v, want one take back", got)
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
	response := takeBack(t, handler, map[string]any{"take_back_turn": "before:1", "seq": 1})
	if got := apitest.DecodeBody[conversations.AgentChangeResponseForTest](t, response); response.Code != http.StatusOK || got.Outcome != "taken_back" {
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
	response := takeBack(t, handler, map[string]any{"take_back_turn": "before:1", "seq": 1})
	got := apitest.DecodeBody[conversations.AgentChangeResponseForTest](t, response)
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
	go func() { response <- takeBack(t, handler, map[string]any{"take_back_turn": "before:1", "seq": 1}) }()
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
	for _, row := range []struct {
		body  any
		words string
	}{
		{map[string]any{"take_back_turn": "turn-1"}, "seq must be"},
		{map[string]any{"take_back_turn": "before:1", "seq": 0}, "seq must be"},
		{map[string]any{"take_back_turn": "before:1", "seq": -1}, "seq must be"},
		{map[string]any{"take_back_turn": "before:1", "seq": "1"}, "seq must be"},
		{map[string]any{"take_back_turn": "before:1", "seq": 1.5}, "seq must be"},
		{json.RawMessage(`{"take_back_turn":"before:1","seq":1,"seq":null}`), "seq must be"},
		{map[string]any{"take_back_turn": "", "seq": 1}, "take_back_turn must be"},
		{map[string]any{"take_back_turn": nil, "seq": 1}, "take_back_turn must be"},
		{map[string]any{"take_back_turn": 1, "seq": 1}, "take_back_turn must be"},
		{map[string]any{"take_back_turn": strings.Repeat("x", 257), "seq": 1}, "take_back_turn must be"},
		{map[string]any{"take_back_turn": "before:1", "seq": 1, "cursor": "before:1"}, `names "cursor"`},
		{map[string]any{"take_back_turn": "before:1", "seq": 1, "stop_turn": "turn-1"}, `names "stop_turn"`},
	} {
		expectSettingRefusal(t, takeBack(t, handler, row.body), http.StatusBadRequest, "REWIND_INPUT", row.words)
	}
	for _, body := range []any{map[string]any{"seq": 1}, map[string]any{"cursor": "before:1", "seq": 1}} {
		expectSettingRefusal(t, takeBack(t, handler, body), http.StatusBadRequest, "SETTING_INPUT", "names")
	}
	if got := stream.Sets(apitest.InterruptTestSession); len(got) != 0 {
		t.Errorf("the agent was asked for %+v", got)
	}
}

// One request makes one change: a body that asks for a change of a setting and for a take back makes neither.
func TestTwoChangesOfAnAgentInOneRequestMakeNone(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	for _, body := range []map[string]any{
		{"model": "opus", "take_back_turn": "before:1", "seq": 1},
		{"thinking": "high", "take_back_turn": "before:1", "seq": 1},
		{"model": "opus", "take_back_turn": "before:1"},
		{"model": "", "take_back_turn": nil},
	} {
		expectSettingRefusal(t, takeBack(t, handler, body), http.StatusBadRequest, "INVALID_BODY", "Send each change in a request of its own")
	}
	if got := stream.Sets(apitest.InterruptTestSession); len(got) != 0 {
		t.Errorf("the agent was asked for %+v", got)
	}
}

// The take back is a change of the agent: the POST of the rewinds, which it replaced before any release, is not
// served.
func TestTheRewindsOfAnAgentAreNoRoute(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	old := apitest.KeyedRequest(t, handler, http.MethodPost, agentPath+"/rewinds", map[string]any{"cursor": "before:1", "seq": 1}, "alice", uuid.NewString())
	if old.Code != http.StatusNotFound && old.Code != http.StatusMethodNotAllowed {
		t.Errorf("the POST of the rewinds answers %d %s, want 404 or 405", old.Code, old.Body)
	}
	if got := stream.Sets(apitest.InterruptTestSession); len(got) != 0 {
		t.Errorf("the agent was asked for %+v", got)
	}
}
