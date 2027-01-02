package legionsession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
)

// Update is a projection of one ACP update. A committed event may project more
// than one update with the same sequence. Live updates have Seq == 0 and must
// not advance a replay cursor. RawInput is the latest snapshot, not an append.
type Update struct {
	Seq                  int64
	Kind, Text           string
	ToolCallID, ToolName string
	RawInput             json.RawMessage
	TurnEnded            *legionacp.TurnEnded
	Delta                *legionacp.Delta
	Frame                acp.SessionUpdate
}

// Follow replays updates after afterSeq and then follows live updates for sid.
// A non-nil callback error ends Follow unchanged. On disconnection the caller
// can resume from the last fully applied sequence; only the caller knows what
// it committed. A turn's completion names its input sequences in TurnEnded.
func (c *ACPClient) Follow(ctx context.Context, sid uuid.UUID, afterSeq int64, fn func(Update) error) error {
	if sid == uuid.Nil || afterSeq < 0 || fn == nil {
		return errors.New("follow requires a session ID, a nonnegative cursor, and a callback")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	// The SDK dispatches notifications in wire order, but may finish reading
	// before all queued callbacks return. Do not let callbacks escape Follow.
	var mu sync.Mutex
	finished := false
	handle := func(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
		mu.Lock()
		defer mu.Unlock()
		if finished || ctx.Err() != nil {
			return nil, nil
		}
		err := applyUpdate(sid.String(), afterSeq, fn, method, params)
		if err != nil {
			cancel(err)
		}
		return ignoreNotification(ctx, method, params)
	}
	p, err := c.connect(ctx, handle)
	if err != nil {
		return err
	}
	defer p.close()
	defer func() { mu.Lock(); finished = true; mu.Unlock() }()

	load := acp.LoadSessionRequest{SessionId: acp.SessionId(sid.String()), Cwd: "/", Meta: acp.Meta{legionacp.KeyAfterSeq: jsonValue(afterSeq)}}
	resp, err := acp.SendRequest[acp.LoadSessionResponse](p.rpc, ctx, acp.AgentMethodSessionLoad, load)
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	if err != nil {
		return p.error(ctx, acp.AgentMethodSessionLoad, err)
	}
	var reason string
	if _, ok := resp.Meta[legionacp.KeyQuarantineReason]; ok {
		if err := resp.Meta.Get(legionacp.KeyQuarantineReason, &reason); err != nil {
			return errors.New("harness returned an invalid quarantine reason")
		}
		if reason != "" {
			return quarantined(reason)
		}
	}
	select {
	case <-p.rpc.Done():
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return ErrDisconnected
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func applyUpdate(sid string, afterSeq int64, fn func(Update) error, method string, raw json.RawMessage) error {
	switch method {
	case legionacp.MethodTurnEnded:
		var end legionacp.TurnEnded
		if err := json.Unmarshal(raw, &end); err != nil {
			return fmt.Errorf("decode harness turn end: %w", err)
		}
		if end.SessionID == sid && end.Seq > afterSeq {
			return fn(Update{Seq: end.Seq, Kind: "turn_ended", TurnEnded: &end})
		}
	case acp.ClientMethodSessionUpdate:
		var n acp.SessionNotification
		if err := json.Unmarshal(raw, &n); err != nil {
			return fmt.Errorf("decode harness session update: %w", err)
		}
		if string(n.SessionId) != sid {
			return nil
		}
		var eventSession string
		if _, ok := n.Meta[legionacp.KeyEventSession]; ok {
			if err := n.Meta.Get(legionacp.KeyEventSession, &eventSession); err != nil || eventSession != sid {
				return nil
			}
		}
		if _, ok := n.Meta[legionacp.KeyQuarantineReason]; ok {
			var reason string
			if err := n.Meta.Get(legionacp.KeyQuarantineReason, &reason); err != nil {
				return errors.New("harness sent an invalid quarantine reason")
			}
			if reason != "" {
				return quarantined(reason)
			}
		}
		u, err := projectUpdate(n, afterSeq)
		if err == nil && u.Kind != "" {
			return fn(u)
		}
		return err
	}
	return nil
}

func projectUpdate(n acp.SessionNotification, afterSeq int64) (Update, error) {
	u := Update{Frame: n.Update}
	if _, ok := n.Meta[legionacp.KeySeq]; ok {
		if err := n.Meta.Get(legionacp.KeySeq, &u.Seq); err != nil || u.Seq <= 0 {
			return Update{}, errors.New("harness sent an invalid committed sequence")
		}
		if u.Seq <= afterSeq {
			return Update{}, nil
		}
	} else if _, ok := n.Meta[legionacp.KeyDelta]; ok {
		var delta legionacp.Delta
		if err := n.Meta.Get(legionacp.KeyDelta, &delta); err != nil {
			return Update{}, fmt.Errorf("decode harness live cursor: %w", err)
		}
		u.Delta = &delta
	} else {
		return Update{}, nil
	}
	switch {
	case u.Delta != nil && u.Delta.WaitUntil != nil:
		u.Kind = "wait"
	case u.Delta != nil && u.Delta.Failed:
		u.Kind = "attempt_failed"
	case n.Update.AgentMessageChunk != nil:
		if block := n.Update.AgentMessageChunk.Content.Text; block != nil {
			u.Text = block.Text
			u.Kind = "reply"
			if u.Delta != nil {
				u.Kind = "text_delta"
			}
		}
	case n.Update.ToolCall != nil && u.Seq != 0:
		tool := n.Update.ToolCall
		u.Kind, u.ToolCallID, u.ToolName = "tool_call", string(tool.ToolCallId), tool.Title
		u.RawInput = tool.RawInput
	case n.Update.ToolCallUpdate != nil:
		tool := n.Update.ToolCallUpdate
		u.ToolCallID = string(tool.ToolCallId)
		if u.Delta != nil {
			input, _ := tool.RawInput.Value()
			if u.ToolCallID != "" && len(input) > 0 && input[0] == '{' {
				u.Kind, u.RawInput = "tool_input", input
				u.ToolName, _ = tool.Title.Value()
			}
		} else if status, _ := tool.Status.Value(); status == acp.ToolCallStatusCompleted || status == acp.ToolCallStatusFailed {
			u.Kind = "tool_result"
		}
	}
	if u.Kind == "wait" || u.Kind == "attempt_failed" {
		if msg := n.Update.AgentMessageChunk; msg != nil && msg.Content.Text != nil {
			u.Text = msg.Content.Text.Text
		}
	}
	return u, nil
}
