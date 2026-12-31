package goingagent

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

func TestAPanicInTheCallbackOfTheWordsEndsTheRunAsAPanic(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Text: "Three issues are open."}})
	answerer, err := going.NewAnswerer(going.AnswererConfig{Model: agentloop.Model{
		Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: stand.URL,
			Token: func(context.Context) (string, error) { return "test-key", nil }},
		ID: "claude-test", Effort: "off",
	}})
	if err != nil {
		t.Fatal(err)
	}
	wire := &fakeWire{}
	wire.answer = func(context.Context, agentwire.CallRequest) (agentwire.CallAnswer, error) {
		return agentwire.CallAnswer{Status: 200}, nil
	}
	work := NewWork(&Agent{Wire: wire, Proser: answerer}, agentwire.ClaimedRun{ID: "run-text", LeaseToken: "lease-text"})
	_, err = work.Question().Write(t.Context(), "Answer the question.", "How many issues are open?",
		func(string) error { panic("the callback's own bug") })
	if requests := len(stand.Requests()); requests != 1 {
		t.Fatalf("the model got %d requests, want the one whose words the callback was given", requests)
	}
	if state, reason := ending(err); state != agentwire.StateFailed || reason != "AGENT_KILLED" {
		t.Fatalf("the write answered %v, which ends the run %s %s; want failed AGENT_KILLED, the end of a panic", err, state, reason)
	}
}
