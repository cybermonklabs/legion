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
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/testwait"
)

const rewindsPath = "/api/v2/agents/" + apitest.InterruptTestSession + "/rewinds"

func takeBack(t *testing.T, handler http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPost, rewindsPath, body, "alice")
}

func backFrom(cursor, seq any) map[string]any {
	return map[string]any{"cursor": cursor, "seq": seq}
}

func expectTakeBackRefusal(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code, words string) {
	t.Helper()
	got := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != code.Status() || got.Code != code.Name() || !strings.Contains(got.Error, words) {
		t.Errorf("the take back answered %d %s, want %d %s naming %q", response.Code, response.Body, code.Status(), code.Name(), words)
	}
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
			stream.SetTakeBack(apitest.InterruptTestSession, nil, row.answer)
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
			response := takeBack(t, handler, backFrom("before:1", 1_798_605_000_000_004))
			if got := apitest.DecodeBody[conversations.AgentRewindResponseForTest](t, response); response.Code != http.StatusOK || got != row.want {
				t.Errorf("the request answered %d %s, want %+v", response.Code, response.Body, row.want)
			}
			want := []agentstream.TakeBackCall{{Cursor: "before:1", Seq: 1_798_605_000_000_004, Writer: "person:alice"}}
			if got := stream.TakeBacks(apitest.InterruptTestSession); !slices.Equal(got, want) {
				t.Errorf("the agent was asked for %+v, want %+v", got, want)
			}
		})
	}
}

func TestATakeBackThatNoSessionServesAsksNothingMore(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	response := takeBack(t, handler, backFrom("before:1", 1))
	expectTakeBackRefusal(t, response, apicode.AgentNoAnswer, "no session is listening")
	if cause := apitest.DecodeBody[map[string]any](t, response)["cause"]; cause != "no_responder" {
		t.Errorf("the cause is %v, want no_responder: %s", cause, response.Body)
	}
}

func TestATakeBackSentAgainAsksTheAgentOnce(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetTakeBack(apitest.InterruptTestSession, nil, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	key, body := uuid.NewString(), backFrom("before:1", 4)
	first := apitest.KeyedRequest(t, handler, http.MethodPost, rewindsPath, body, "alice", key)
	again := apitest.KeyedRequest(t, handler, http.MethodPost, rewindsPath, body, "alice", key)
	if first.Code != http.StatusOK || again.Code != first.Code || !apitest.Replayed(again) || again.Body.String() != first.Body.String() {
		t.Errorf("the take back answered %d %s, and again %d %s; want the first answer kept", first.Code, first.Body, again.Code, again.Body)
	}
	if got := stream.TakeBacks(apitest.InterruptTestSession); len(got) != 1 {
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

func TestDispatchMarksTheMessagesThatWereTakenBack(t *testing.T) {
	t.Parallel()
	var gone []string
	source := rewindSource{Source: agentstream.NewMemory(), takeBack: func(context.Context) ([]string, error) { return gone, nil }}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	first := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	second := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	stays := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	gone = []string{first.ID, second.ID, "an event of Envoy"}
	response := takeBack(t, handler, backFrom("before:1", 1))
	if got := apitest.DecodeBody[conversations.AgentRewindResponseForTest](t, response); response.Code != http.StatusOK || got != (conversations.AgentRewindResponseForTest{Outcome: "taken_back"}) {
		t.Fatalf("the request answered %d %s, want taken_back without a reason", response.Code, response.Body)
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

func TestAMarkThatDispatchCannotStoreComesWithARetryUnderTheSameKey(t *testing.T) {
	t.Parallel()
	var gone []string
	var asked atomic.Int32
	source := rewindSource{Source: agentstream.NewMemory(), takeBack: func(context.Context) ([]string, error) {
		asked.Add(1)
		return gone, nil
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	gone = []string{message.ID}
	apitest.SeedExec(t, database, "refuse every mark", `alter table comment_deliveries add constraint test_withdrawal_refused check (withdrawn_at is null) not valid`)
	if response := apitest.KeyedRequest(t, handler, http.MethodPost, rewindsPath, backFrom("before:1", 1), "alice", "take-back-1"); response.Code != http.StatusInternalServerError {
		t.Fatalf("a take back whose marks were not stored answered %d %s, want 500", response.Code, response.Body)
	}
	if got := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt; got != nil {
		t.Fatalf("the message is withdrawn at %v while its mark was refused", got)
	}
	apitest.SeedExec(t, database, "take marks again", `alter table comment_deliveries drop constraint test_withdrawal_refused`)
	response := apitest.KeyedRequest(t, handler, http.MethodPost, rewindsPath, backFrom("before:1", 1), "alice", "take-back-1")
	if got := apitest.DecodeBody[conversations.AgentRewindResponseForTest](t, response); response.Code != http.StatusOK || got != (conversations.AgentRewindResponseForTest{Outcome: "taken_back"}) {
		t.Fatalf("the retry answered %d %s, want taken_back", response.Code, response.Body)
	}
	if got := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt; got == nil {
		t.Error("the retry did not mark the message that left the conversation")
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("the agent was asked %d times, want once: the retry marks what the first answer named", n)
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
	go func() { response <- takeBack(t, handler, backFrom("before:1", 1)) }()
	testwait.Receive(t, "the request reaching the agent", asked)
	fake.AwaitArmedAt(t, "the end of the wait for the agent", done)
	fake.Set(done)
	answer := testwait.Receive(t, "the answer after a silent agent", response)
	expectTakeBackRefusal(t, answer, apicode.AgentNoAnswer, "may still be taken back")
	if cause := apitest.DecodeBody[map[string]any](t, answer)["cause"]; cause != "timeout" {
		t.Errorf("the cause is %v, want timeout: %s", cause, answer.Body)
	}
}

func TestARequestWithoutAPlaceTakesNothingBack(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetTakeBack(apitest.InterruptTestSession, nil, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	for _, row := range []struct {
		body  any
		code  apicode.Code
		words string
	}{
		{map[string]any{}, apicode.InvalidInput, "cursor"},
		{map[string]any{"seq": 1}, apicode.InvalidInput, "cursor"},
		{backFrom("", 1), apicode.InvalidInput, "cursor"},
		{backFrom(nil, 1), apicode.InvalidInput, "cursor"},
		{backFrom(1, 1), apicode.InvalidJSON, "cursor"},
		{backFrom(strings.Repeat("x", 257), 1), apicode.CapExceeded, "cursor"},
		{map[string]any{"cursor": "before:1"}, apicode.InvalidInput, "seq"},
		{backFrom("before:1", 0), apicode.InvalidInput, "seq"},
		{backFrom("before:1", -1), apicode.InvalidInput, "seq"},
		{backFrom("before:1", "1"), apicode.InvalidJSON, "seq"},
		{backFrom("before:1", 1.5), apicode.InvalidJSON, "seq"},
		{map[string]any{"cursor": "before:1", "seq": 1, "turn_id": "turn-1"}, apicode.InvalidInput, "turn_id"},
		{map[string]any{"take_back_turn": backFrom("before:1", 1)}, apicode.InvalidInput, "take_back_turn"},
		{json.RawMessage(`["before:1",1]`), apicode.InvalidJSON, "list"},
	} {
		expectTakeBackRefusal(t, takeBack(t, handler, row.body), row.code, row.words)
	}
	if got := stream.TakeBacks(apitest.InterruptTestSession); len(got) != 0 {
		t.Errorf("the agent was asked for %+v", got)
	}
}
