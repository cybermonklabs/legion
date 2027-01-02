package legionsession

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
)

func TestGatewayDownFailsFast(t *testing.T) {
	addr := startPeer(t, func(c net.Conn) { _, _ = io.Copy(io.Discard, c) })
	c := fixtureClient(t, addr)
	start := time.Now()
	if _, err := c.Start(t.Context(), StartRequest{Run: uuid.New(), Definition: "fixture"}); err == nil || time.Since(start) >= 3*time.Second {
		t.Fatalf("gateway without an initialize response: elapsed %v, error %v", time.Since(start), err)
	}
}

func TestPromptRetriesLostReplyWithSameDelivery(t *testing.T) {
	id := uuid.New()
	observed := make(chan string, 2)
	addr := startPeer(t, func(c net.Conn) {
		dec, enc := json.NewDecoder(c), json.NewEncoder(c)
		for {
			var req struct {
				ID     json.RawMessage
				Method string
				Params json.RawMessage
			}
			if dec.Decode(&req) != nil {
				return
			}
			var result any = struct{}{}
			if req.Method == acp.AgentMethodSessionPrompt {
				var p acp.PromptRequest
				var delivery string
				_ = json.Unmarshal(req.Params, &p)
				_ = p.Meta.Get(legionacp.KeyDeliveryID, &delivery)
				observed <- delivery
				if len(observed) == 1 {
					return
				}
				result = acp.PromptResponse{StopReason: acp.StopReasonEndTurn}
			}
			if enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result}) != nil {
				return
			}
		}
	})
	c := fixtureClient(t, addr)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if reason, err := c.Prompt(ctx, id, Input{DeliveryID: "define:fixture", Text: "hello", Wake: true}); err != nil || reason != "end_turn" {
		t.Fatalf("prompt did not recover its lost reply: %q, %v", reason, err)
	}
	if len(observed) != 2 || <-observed != "define:fixture" || <-observed != "define:fixture" {
		t.Fatal("retry changed the delivery id")
	}
}

func TestFollowReceivesToolInputSnapshotsWithoutAdvancingSequence(t *testing.T) {
	sid := uuid.New()
	addr := startPeer(t, func(c net.Conn) {
		dec, enc := json.NewDecoder(c), json.NewEncoder(c)
		for {
			var req struct {
				ID     json.RawMessage
				Method string
				Params json.RawMessage
			}
			if dec.Decode(&req) != nil {
				return
			}
			if req.Method == acp.AgentMethodSessionLoad {
				var params acp.LoadSessionRequest
				var after int64
				_ = json.Unmarshal(req.Params, &params)
				_ = params.Meta.Get(legionacp.KeyAfterSeq, &after)
				if after != 7 {
					t.Errorf("Follow sent afterSeq=%d, want 7", after)
				}
				for _, input := range []string{`{"body":"part"}`, `{"body":"partial draft"}`} {
					_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
						"sessionId": sid, "_meta": map[string]any{legionacp.KeyDelta: legionacp.Delta{After: 7, Turn: 1, Step: 1}},
						"update": map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "t1s1_toolu_1", "title": "mcp__dispatch__submit_rewrite", "rawInput": json.RawMessage(input)},
					}})
				}
				_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "method": legionacp.MethodTurnEnded, "params": legionacp.TurnEnded{SessionID: sid.String(), Seq: 10, Turn: 1, Code: "done"}})
			}
			if enc.Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": struct{}{}}) != nil {
				return
			}
		}
	})
	c := fixtureClient(t, addr)
	stop := errors.New("collected turn")
	var updates []Update
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err := c.Follow(ctx, sid, 7, func(u Update) error {
		updates = append(updates, u)
		if u.Kind == "turn_ended" {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) || len(updates) != 3 {
		t.Fatalf("follow did not deliver two snapshots and a turn end: %+v, %v", updates, err)
	}
	for i, want := range []string{`{"body":"part"}`, `{"body":"partial draft"}`} {
		u := updates[i]
		if u.Kind != "tool_input" || u.Seq != 0 || u.ToolCallID != "t1s1_toolu_1" || u.ToolName != "mcp__dispatch__submit_rewrite" || string(u.RawInput) != want {
			t.Fatalf("draft %d = %+v, want raw snapshot %s at no committed sequence", i, u, want)
		}
	}
	if u := updates[2]; u.Seq != 10 || u.TurnEnded == nil || u.TurnEnded.Code != "done" {
		t.Fatalf("turn end lost its sequence or code: %+v", u)
	}
}

func startPeer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { _ = ln.Close(); <-done })
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			serve(c)
			_ = c.Close()
		}
	}()
	return ln.Addr().String()
}

func fixtureClient(t *testing.T, addr string) *ACPClient {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dispatch-caller")
	if err := os.WriteFile(p, []byte("fixture-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Settings{URL: "tcp://" + addr, TokenFile: p})
	if err != nil {
		t.Fatal(err)
	}
	return c
}
