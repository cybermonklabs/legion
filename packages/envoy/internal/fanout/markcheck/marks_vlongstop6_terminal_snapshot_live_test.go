//go:build natslive

package markcheck

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestMarksVLongStop6TerminalRefusalSnapshot(t *testing.T) {
	r := fanouttest.StartRig(t, fanouttest.RigConfig{})
	ops := r.ConnectOperators(t, 0)
	fanouttest.Stores(t, ops, fanouttest.Options{})
	ctx := testnats.Context(t)
	trace := &fanouttest.SocketTrace{}
	conn, _ := r.ConnectFanout(t, 0, trace.Dialer())
	owner, err := store.Acquire(ctx, conn, store.Config{Partition: 0, Holder: "original"})
	if err != nil {
		t.Fatalf("acquire the original owner: %v", err)
	}
	a := sixthAcquisition{holder: "original", term: owner.Term(), revision: owner.Revision()}
	msg, err := ops.Leader(fanouttest.StateStream).LastBySubject(ctx, fanouttest.StateStream, fanouttest.StateSubject(listenerwire.CheckpointKey(0)))
	if err != nil {
		t.Fatalf("read the original checkpoint: %v", err)
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		t.Fatalf("decode the original checkpoint: %v", err)
	}
	if err := owner.Advance(ctx, checkpoint, nil); err != nil {
		t.Fatalf("prepare the original checkpoint: %v", err)
	}
	takeoverConn, _ := r.ConnectFanout(t, 1)
	takeover, err := store.NewContender(ctx, takeoverConn, store.Config{Partition: 0, Holder: "takeover"})
	if err != nil {
		t.Fatalf("make the takeover contender: %v", err)
	}
	t.Cleanup(takeover.Close)
	if err := takeover.TakeOwnerKey(ctx); err != nil {
		t.Fatalf("replace the original owner key: %v", err)
	}
	after := trace.Mark()
	initial := fanouttest.Since(trace.Exchanges(), after)
	if len(initial) != 0 || owner.Err() != nil {
		t.Fatalf("before the terminal observation: exchanges=%+v stop=%v", initial, owner.Err())
	}
	if result, ready, err := sixthCheckpointRefusal(a, initial, nil, false); err != nil || ready {
		t.Fatalf("the initial snapshot must remain pending: result=%s ready=%t error=%v", result, ready, err)
	}
	snapshot, stopped := sixthRefusalSnapshot(trace, func() error {
		commitErr := owner.Checkpoint(ctx)
		if !errors.Is(commitErr, store.ErrStateWriteRefused) || commitErr != owner.Err() {
			t.Fatalf("the real checkpoint returned %v, want the exact owner's refusal-derived stop %v", commitErr, owner.Err())
		}
		return owner.Err()
	})
	window := fanouttest.Since(snapshot, after)
	if result, ready, err := sixthCheckpointRefusal(a, window, stopped, false); err != nil || !ready {
		t.Fatalf("terminal snapshot rejected the real causal request/refusal: result=%s ready=%t error=%v", result, ready, err)
	}
	request := window[0]
	unanswered := request
	unanswered.Replies = nil
	if result, ready, err := sixthCheckpointRefusal(a, []fanouttest.Exchange{unanswered}, nil, false); err != nil || ready {
		t.Fatalf("an unanswered nonterminal checkpoint must remain pending: result=%s ready=%t error=%v", result, ready, err)
	}
	if result, ready, err := sixthCheckpointRefusal(a, []fanouttest.Exchange{unanswered}, nil, true); err == nil || ready {
		t.Fatalf("an unanswered checkpoint from a replaced partition must reject: result=%s ready=%t error=%v", result, ready, err)
	}
	multipleReplies := request
	multipleReplies.Replies = []fanouttest.Reply{request.Replies[0], request.Replies[0]}
	noncausalReply := request
	noncausalReply.Replies = append([]fanouttest.Reply(nil), request.Replies...)
	noncausalReply.Replies[0].Read = request.Wrote
	reusedReplySubject := request
	reusedReplySubject.Subject = fanouttest.StateSubject(store.OwnerKey(0))
	wrongBatch := request
	wrongBatch.Header = bytes.ReplaceAll(request.Header, []byte(sixthHeader(request.Header, "Nats-Batch-Id")), []byte("different-batch"))
	wrongRevision := a
	wrongRevision.revision++
	checkpoint.EndsFrontierAt = time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	frontierRequest := request
	frontierRequest.Data, err = listenerwire.EncodeFanout(checkpoint)
	if err != nil {
		t.Fatalf("encode the frontier-bearing negative request: %v", err)
	}
	for _, row := range []struct {
		name        string
		acquisition sixthAcquisition
		exchanges   []fanouttest.Exchange
		wantErr     error
	}{
		{name: "stale-initial-snapshot", acquisition: a, exchanges: initial, wantErr: errSixthStoppedWithoutCheckpoint},
		{name: "terminal-without-reply", acquisition: a, exchanges: []fanouttest.Exchange{unanswered}},
		{name: "multiple-replies", acquisition: a, exchanges: []fanouttest.Exchange{multipleReplies}},
		{name: "noncausal-reply", acquisition: a, exchanges: []fanouttest.Exchange{noncausalReply}},
		{name: "reused-reply-subject", acquisition: a, exchanges: []fanouttest.Exchange{request, reusedReplySubject}},
		{name: "mismatched-owner-revision", acquisition: wrongRevision, exchanges: window},
		{name: "mismatched-stop-batch", acquisition: a, exchanges: []fanouttest.Exchange{wrongBatch}, wantErr: errSixthWrongStop},
		{name: "ambiguous-terminal-request", acquisition: a, exchanges: []fanouttest.Exchange{request, request}},
		{name: "competing-terminal-request", acquisition: a, exchanges: []fanouttest.Exchange{wrongBatch, request}},
		{name: "frontier-bearing-request", acquisition: a, exchanges: []fanouttest.Exchange{frontierRequest}},
	} {
		t.Run(row.name, func(t *testing.T) {
			result, ready, err := sixthCheckpointRefusal(row.acquisition, row.exchanges, stopped, false)
			if err == nil || ready || (row.wantErr != nil && !errors.Is(err, row.wantErr)) {
				t.Fatalf("invalid terminal snapshot: result=%s ready=%t error=%v, want rejection (target=%v)", result, ready, err, row.wantErr)
			}
		})
	}
}
