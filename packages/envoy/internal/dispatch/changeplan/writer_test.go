package changeplan

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
)

func TestAWriterFaultSaysWhyTheCallBroughtNoWords(t *testing.T) {
	t.Parallel()
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	_ = closed.Close()
	writer := Writer{Model: agentloop.Model{ID: "writer", Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages,
		BaseURL: "http://" + address, Token: func(context.Context) (string, error) { return "local", nil }}}}
	_, _, err = writer.Write(t.Context(), "Write a title.", "search is slow")
	var fault ModelFault
	if !errors.As(err, &fault) || fault.Fault != agentloop.FaultProviderError || fault.Detail != "status 0: gave no answer" {
		t.Fatalf("want a provider fault that says the model gave no answer, got %v", err)
	}
}

func TestAWriterFaultHoldsNoWordsOfTheModelsAnswer(t *testing.T) {
	t.Parallel()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":{"message":"the request quoted the private spec"}}`, http.StatusBadRequest)
	}))
	t.Cleanup(provider.Close)
	writer := Writer{Model: agentloop.Model{ID: "writer", Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages,
		BaseURL: provider.URL, Token: func(context.Context) (string, error) { return "local", nil }}}}
	_, _, err := writer.Write(t.Context(), "Write a title.", "the private spec")
	var fault ModelFault
	if !errors.As(err, &fault) || fault.Detail != "status 400: refused the request" {
		t.Fatalf("want a fault that gives the status and its class alone, got %v", err)
	}
}
