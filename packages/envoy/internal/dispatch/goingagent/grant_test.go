package goingagent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/modelpace"
)

func TestAPersonWhoLostAccessDuringTheQuotaWaitGetsNoModelCall(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"the test model answers no request"}}`))
	}))
	defer server.Close()
	model := agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: server.URL,
			Token: func(context.Context) (string, error) { return "test-key", nil }},
		ID: "claude-test", Effort: "off",
	}
	pace := modelpace.New(modelpace.Config{}).Join(modelpace.Share{
		Deployment: modelpace.Deployment{Kind: "anthropic", Host: "127.0.0.1", Name: "claude-test"}, TokensPerMinute: 1_000_000})
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: model, Pace: pace})
	if err != nil {
		t.Fatal(err)
	}
	writer := &changeplan.Writer{Model: model, Pace: pace}
	ended := &agentwire.Error{Code: apicode.AgentGrantEnded.FrameName(), Message: "the person's session ended", Reason: "SESSION_ENDED"}
	planWords := func(ctx context.Context, w *Work) (string, error) {
		return w.Write(ctx, "Write a title.", "the export page")
	}
	answerWords := func(ctx context.Context, w *Work) (string, error) {
		return w.Question().Write(ctx, "Answer the question.", "How many issues are open?", func(string) error { return nil })
	}
	for _, tc := range []struct {
		name    string
		proser  Proser
		write   func(context.Context, *Work) (string, error)
		lose    bool
		reached int32
	}{
		{"a plan's words", nil, planWords, true, 0},
		{"an answer's streamed words", answerer, answerWords, true, 0},
		{"an answer's words with no streaming model", nil, answerWords, true, 0},
		{"a plan's words for a person who keeps access", nil, planWords, false, 1},
		{"an answer's words for a person who keeps access", answerer, answerWords, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var grants, charged atomic.Int32
			wire := &fakeWire{}
			wire.answer = func(_ context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
				if request.Kind != agentwire.KindGrant {
					t.Errorf("a %s call, want only grant checks", request.Kind)
				}
				if grants.Add(1) > 1 && tc.lose {
					return agentwire.CallAnswer{}, ended
				}
				if request.Prose {
					charged.Add(1)
					return agentwire.CallAnswer{Status: 200, Bound: &agentwire.ProseBound{OutputTokens: 4000, Effort: "low"}}, nil
				}
				return agentwire.CallAnswer{Status: 200}, nil
			}
			agent := &Agent{Wire: wire, Writer: writer, Proser: tc.proser}
			before := requests.Load()
			_, err := tc.write(t.Context(), NewWork(agent, agentwire.ClaimedRun{ID: "run-grant", LeaseToken: "lease-grant"}))
			if reached := requests.Load() - before; reached != tc.reached {
				t.Errorf("the model got %d requests, want %d", reached, tc.reached)
			}
			if got := grants.Load(); got < 2 {
				t.Errorf("the server was asked %d times whether the person may be served, want before the wait and after it", got)
			}
			if got := charged.Load(); got != 1 {
				t.Errorf("%d grant checks charged a prose call, want only the first of the write", got)
			}
			var refusal *agentwire.Error
			lost := errors.As(err, &refusal) && refusal.Code == apicode.AgentGrantEnded.FrameName() && refusal.Reason == "SESSION_ENDED"
			if lost != tc.lose {
				t.Errorf("the write answered %v, want the grant's end: %t", err, tc.lose)
			}
		})
	}
}
