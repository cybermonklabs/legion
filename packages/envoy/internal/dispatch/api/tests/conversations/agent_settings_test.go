//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

const agentPath = "/api/v2" + apitest.AgentTestPath

func pick(t *testing.T, handler http.Handler, setting, value string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, handler, http.MethodPatch, agentPath, map[string]string{setting: value}, "alice")
}

func expectSettingRefusal(t *testing.T, response *httptest.ResponseRecorder, status int, code, words string) {
	t.Helper()
	got := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != status || got.Code != code || !strings.Contains(got.Error, words) {
		t.Errorf("the change answered %d %s, want %d %s naming %q", response.Code, response.Body, status, code, words)
	}
}

func TestAChangeOfASettingGoesToTheAgentInTheCallersName(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token

	model := pick(t, handler, "model", "opus")
	if got := apitest.DecodeBody[conversations.AgentSettingResponseForTest](t, model); model.Code != http.StatusOK || got != (conversations.AgentSettingResponseForTest{Setting: "model", Value: "opus", Outcome: "set"}) {
		t.Errorf("the change of the model answered %d %s", model.Code, model.Body)
	}
	if recipients := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, model).Recipients; recipients == nil || recipients.Known {
		t.Errorf("the change named the recipients %+v, want an unknown audience", recipients)
	}
	thinking := apitest.AgentRequest(t, handler, http.MethodPatch, agentPath+"?session="+apitest.ActingSession,
		map[string]string{"thinking": "high"}, token)
	if thinking.Code != http.StatusOK {
		t.Errorf("the change of the thinking level answered %d %s", thinking.Code, thinking.Body)
	}
	want := []agentstream.Change{
		{Setting: "model", Value: "opus", Writer: "person:alice"},
		{Setting: "thinking", Value: "high", Writer: "agent:" + apitest.ActingSession},
	}
	if got := stream.Sets(apitest.InterruptTestSession); !slices.Equal(got, want) {
		t.Errorf("the agent was asked for %+v, want %+v", got, want)
	}
}

func TestAChangeThatTheAgentRefusesSaysWhy(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, fmt.Errorf("over the relay: %w", &agentstream.Refused{Reason: "Unknown model"}))
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	response := pick(t, handler, "model", "gpt-9")
	want := conversations.AgentSettingResponseForTest{Setting: "model", Value: "gpt-9", Outcome: "refused", Reason: "Unknown model"}
	if got := apitest.DecodeBody[conversations.AgentSettingResponseForTest](t, response); response.Code != http.StatusOK || got != want {
		t.Errorf("the change answered %d %s, want %+v", response.Code, response.Body, want)
	}
}

type settingSource struct {
	agentstream.Source
	set func(context.Context) error
}

func (s settingSource) Set(ctx context.Context, _, _, _, _ string) error { return s.set(ctx) }

func TestAChangeThatNoAgentAnswers(t *testing.T) {
	t.Parallel()
	asked := make(chan struct{})
	source := settingSource{Source: agentstream.NewMemory(), set: func(ctx context.Context) error {
		close(asked)
		<-ctx.Done()
		return ctx.Err()
	}}
	fake := clocktest.New(time.Now())
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
	response, done := make(chan *httptest.ResponseRecorder, 1), fake.Now().Add(5*time.Second)
	go func() { response <- pick(t, handler, "model", "opus") }()
	testwait.Receive(t, "the change reaching the agent", asked)
	fake.AwaitArmedAt(t, "the end of the wait for the agent", done)
	fake.Set(done)
	silent := testwait.Receive(t, "the answer after a silent agent", response)
	expectSettingRefusal(t, silent, http.StatusConflict, "AGENT_NO_ANSWER", "did not answer")
	if cause := apitest.DecodeBody[map[string]any](t, silent)["cause"]; cause != "timeout" {
		t.Errorf("cause = %v, want timeout", cause)
	}

	for _, row := range []struct {
		err         error
		status      int
		code, cause string
	}{
		{agentstream.ErrNoResponder, http.StatusConflict, "AGENT_NO_ANSWER", "no_responder"},
		{agentstream.ErrNoAnswer, http.StatusConflict, "AGENT_NO_ANSWER", "timeout"},
		{errors.New("test transport is down"), http.StatusServiceUnavailable, "STREAM_UNAVAILABLE", ""},
	} {
		source := settingSource{Source: agentstream.NewMemory(), set: func(context.Context) error { return fmt.Errorf("over the relay: %w", row.err) }}
		handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
		response := pick(t, handler, "model", "opus")
		expectSettingRefusal(t, response, row.status, row.code, "")
		if cause, _ := apitest.DecodeBody[map[string]any](t, response)["cause"].(string); cause != row.cause {
			t.Errorf("%v: cause = %q, want %q", row.err, cause, row.cause)
		}
	}
	handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{})
	expectSettingRefusal(t, pick(t, handler, "model", "opus"), http.StatusServiceUnavailable, "STREAM_UNAVAILABLE", "no agent stream relay")
}

func TestAChangeThatNamesNotExactlyOneSettingReachesNoAgent(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, nil)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	for _, row := range []struct {
		body  any
		words string
	}{
		{map[string]any{}, "names no setting"},
		{map[string]any{"model": "opus", "thinking": "high"}, "names both model and thinking"},
		{map[string]any{"model": ""}, "new value of model is empty"},
		{map[string]any{"thinking": nil}, "new value of thinking is empty"},
		{json.RawMessage(`{"thinking":"high","thinking":null}`), "new value of thinking is empty"},
		{json.RawMessage(`{"model":"opus","model":null}`), "new value of model is empty"},
		{map[string]any{"effort": "high"}, `names "effort"`},
		{map[string]any{"model": "opus", "stop_turn": true}, `names "stop_turn"`},
		{map[string]any{"stop_turn": "turn-1"}, `names "stop_turn"`},
		{map[string]any{"take_back_turn": "turn-1"}, `names "take_back_turn"`},
		{map[string]any{"setting": "model", "value": "opus"}, `names "setting"`},
	} {
		expectSettingRefusal(t, apitest.DispatchRequest(t, handler, http.MethodPatch, agentPath, row.body, "alice"), http.StatusBadRequest, "INVALID_BODY", row.words)
	}
	for _, member := range []string{"model", "thinking"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, agentPath, map[string]any{member: 1}, "alice")
		expectSettingRefusal(t, response, http.StatusBadRequest, "INVALID_JSON", member+" takes a string, not a number")
	}
	for _, id := range []string{"%3E", "a.b", "not-a-uuid"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/agents/"+id, map[string]string{"model": "opus"}, "alice")
		expectSettingRefusal(t, response, http.StatusBadRequest, "SESSION_ID_INPUT", "session uuid")
	}
	if old := apitest.DispatchRequest(t, handler, http.MethodPost, agentPath+"/settings", map[string]string{"setting": "model", "value": "opus"}, "alice"); old.Code < 400 || old.Code >= 500 {
		t.Errorf("the POST of the settings that the PATCH replaced answers %d %s, want a refusal", old.Code, old.Body)
	}
	if got := stream.Sets(apitest.InterruptTestSession); len(got) != 0 {
		t.Errorf("the agent was asked for %+v", got)
	}
}

func TestTheLogOfAChangeLeavesOutTheValue(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetAnswer(apitest.InterruptTestSession, &agentstream.Refused{Reason: "words-of-the-agent"})
	logs, logger := apitest.ServerLog()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream, Logger: logger})
	pick(t, handler, "model", "a-value")
	api.ServerDetachedForTest(served).Wait()
	line := logs.Lines("dispatch: agent setting")
	for _, want := range []string{
		"session_id=" + apitest.InterruptTestSession, "caller_kind=person", "person=alice", "setting=model", "outcome=refused",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("the log line %q has no %s", line, want)
		}
	}
	if strings.Contains(logs.String(), "a-value") || strings.Contains(logs.String(), "words-of-the-agent") {
		t.Errorf("the log has the value or the agent's words: %s", logs.String())
	}
}

// The change of a setting has the sight of the stop of its turn, whatever member a later release adds to it. It is
// the entry of the case setting of PATCH /api/v2/agents/{session_id}, whose name is no address.
func TestTheChangeOfAnAgentHasTheSightOfItsStop(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	sights := map[string]core.SightClassForTest{}
	for _, route := range core.RoutesAndEntries(api.ServerRoutesForTest(served)) {
		sights[route.Method+" "+route.Pattern] = route.Sight
	}
	stop, stopMounted := sights["POST /api/v2/agents/{session_id}/interrupts"]
	change, changeMounted := sights["PATCH /api/v2/agents/{session_id}/settings"]
	if !stopMounted || !changeMounted {
		t.Fatalf("the server mounts the stop: %t, the change of a setting: %t; want both", stopMounted, changeMounted)
	}
	if stop != core.SightOpenOnlyForTest || change != stop {
		t.Errorf("the change of an agent is classed %v and the stop %v, want both %v", change, stop, core.SightOpenOnlyForTest)
	}
}
