package changeplan

import (
	"context"
	"errors"
	"net"
	"strings"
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
	if !errors.As(err, &fault) || fault.Fault != agentloop.FaultProviderError || !strings.Contains(fault.Detail, "connection refused") {
		t.Fatalf("want a provider fault that says the connection was refused, got %v", err)
	}
}
