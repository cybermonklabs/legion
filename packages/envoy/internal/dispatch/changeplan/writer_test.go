//go:build testhooks

package changeplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	_ "github.com/sjawhar/envoy/agentloop/protocols"
)

type sentBody struct {
	MaxTokens    int `json:"max_tokens"`
	OutputConfig struct {
		Effort string `json:"effort"`
	} `json:"output_config"`
}

func anthropicReply(stopReason, text string) []byte {
	var out bytes.Buffer
	event := func(name string, data map[string]any) {
		encoded, _ := json.Marshal(data)
		fmt.Fprintf(&out, "event: %s\ndata: %s\n\n", name, encoded)
	}
	usage := map[string]any{"input_tokens": 9, "output_tokens": 5, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_standin", "type": "message", "role": "assistant", "model": "claude-sonnet-4-6", "content": []any{},
		"stop_reason": nil, "stop_sequence": nil, "usage": usage,
	}})
	event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": text}})
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stopReason, "stop_sequence": nil}, "usage": usage})
	event("message_stop", map[string]any{"type": "message_stop"})
	return out.Bytes()
}

func standInWriter(t *testing.T, stopReason string) (*Writer, <-chan sentBody) {
	t.Helper()
	sent := make(chan sentBody, 4)
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		var body sentBody
		if err == nil {
			err = json.Unmarshal(raw, &body)
		}
		if err != nil {
			t.Errorf("read the call to the model: %v: %s", err, raw)
		}
		sent <- body
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(anthropicReply(stopReason, "Test the navigation beacon"))
	}))
	t.Cleanup(model.Close)
	return &Writer{Model: agentloop.Model{ID: "claude-sonnet-4-6", Effort: "off", Endpoint: agentloop.Endpoint{
		Kind: agentloop.AnthropicMessages, BaseURL: model.URL,
		Token: func(context.Context) (string, error) { return "test-key", nil },
	}}}, sent
}

// TestAWriteAsksTheModelForTheBoundItIsGiven calls the text model with the bound of each level
// of R10 and reads the request: its output tokens and its reasoning effort are the bound's, not
// the model group's.
func TestAWriteAsksTheModelForTheBoundItIsGiven(t *testing.T) {
	t.Parallel()
	for _, bound := range []Bound{{OutputTokens: 4000, Effort: "low"}, {OutputTokens: 8000, Effort: "medium"}, {OutputTokens: 16000, Effort: "high"}} {
		t.Run(bound.Effort, func(t *testing.T) {
			t.Parallel()
			writer, sent := standInWriter(t, "end_turn")
			written, err := writer.Write(t.Context(), bound, "Write a title.", "file a beacon test")
			if err != nil || written.Words != "Test the navigation beacon" {
				t.Fatalf("the write answered %+v, %v; want the model's words", written, err)
			}
			if body := <-sent; body.MaxTokens != bound.OutputTokens || body.OutputConfig.Effort != bound.Effort {
				t.Fatalf("the call asked for %d output tokens at %q effort; want %d at %q", body.MaxTokens, body.OutputConfig.Effort, bound.OutputTokens, bound.Effort)
			}
		})
	}
}

// TestAWriteCutAtItsOutputTokensIsALengthFault reads a reply that the model cut at the call's
// output tokens as a length fault, which stops a run at that bound.
func TestAWriteCutAtItsOutputTokensIsALengthFault(t *testing.T) {
	t.Parallel()
	writer, _ := standInWriter(t, "max_tokens")
	_, err := writer.Write(t.Context(), Bound{OutputTokens: 4000, Effort: "low"}, "Write a title.", "file a beacon test")
	var fault ModelFault
	if !errors.As(err, &fault) || fault.Fault != agentloop.FaultLength {
		t.Fatalf("a reply cut at its output tokens answered %v; want a %s fault", err, agentloop.FaultLength)
	}
}
