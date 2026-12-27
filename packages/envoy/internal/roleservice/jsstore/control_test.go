package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	controlDrainRole       = "INFRA.reviewer"
	controlDrainHead       = "ctl.7.INFRA.reviewer"
	controlDrainActivation = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

type controlDrainFixture struct {
	bucket  *Bucket
	conn    *nats.Conn
	head    []byte
	live    []string
	marker  string
	prepare uint64
}

func newControlDrainFixture(t *testing.T) controlDrainFixture {
	t.Helper()
	bucket, conn := testBucket(t)
	f := controlDrainFixture{bucket: bucket, conn: conn, marker: controlDrainHead + "." + strings.Repeat("c", 32)}
	var ops []rolelease.KeyOp
	for _, id := range []string{"c", "b", "a", "d"} {
		id = strings.Repeat(id, 32)
		key := controlDrainHead + "." + id
		value, err := rolelease.EncodeControlOperation(key, rolelease.ControlOperation{ID: id, Kind: rolelease.ControlOperationRenewal, Executor: "executor-" + id})
		if err != nil {
			t.Fatal(err)
		}
		ops = append(ops, rolelease.PutOp(key, value))
		if key != f.marker {
			f.live = append(f.live, key)
		}
		if len(ops) == 2 {
			ops = append(ops, rolelease.PutOp("ctl.8.INFRA.reviewer", []byte("another generation")))
		}
	}
	ops = append(ops, rolelease.PutOp(controlDrainHead+".nested.subject", []byte("not a direct child")))
	apply(t, bucket, ops...)
	apply(t, bucket, rolelease.DeleteOp(f.marker, 1))
	var err error
	f.head, err = rolelease.EncodeControlHead(controlDrainHead, rolelease.ControlHead{Closed: controlDrainActivation, Open: 3})
	if err != nil {
		t.Fatal(err)
	}
	f.prepare = apply(t, bucket, rolelease.PutOp(controlDrainHead, f.head)).Revisions[0]
	return f
}

func TestControlDrainUsesOneCompleteOrderedExchange(t *testing.T) {
	t.Parallel()
	f := newControlDrainFixture(t)
	requests, err := f.conn.SubscribeSync("$JS.API.>")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = requests.Unsubscribe() }()
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	answer, err := f.bucket.Drain(testnats.Context(t), 7, controlDrainRole)
	if err != nil {
		t.Fatal(err)
	}
	request, err := requests.NextMsgWithContext(testnats.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if request.Subject != "$JS.API.DIRECT.GET.KV_"+rolelease.LeaseBucket || request.Reply == "" {
		t.Fatalf("drain request = %s, reply %q", request.Subject, request.Reply)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(request.Data, &body); err != nil {
		t.Fatal(err)
	}
	var filters []string
	if err := json.Unmarshal(body["multi_last"], &filters); err != nil {
		t.Fatal(err)
	}
	wantFilters := []string{"$KV." + rolelease.LeaseBucket + ".ctl.7.INFRA.reviewer", "$KV." + rolelease.LeaseBucket + ".ctl.7.INFRA.reviewer.*"}
	if len(body) != 1 || !slices.Equal(filters, wantFilters) {
		t.Fatalf("drain request = %s, want only multi_last %v and no up_to_seq", request.Data, wantFilters)
	}
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if pending, _, err := requests.Pending(); err != nil || pending != 0 {
		t.Fatalf("drain issued additional JetStream requests: pending %d, %v", pending, err)
	}
	wantKeys := append(slices.Clone(f.live), f.marker, controlDrainHead)
	wantRevisions := []uint64{2, 4, 5, 7, 8}
	wantPrevious := []uint64{0, 2, 4, 5, 7}
	if len(answer.Messages) != len(wantKeys) {
		t.Fatalf("drain messages = %+v, want %d messages including the marker", answer.Messages, len(wantKeys))
	}
	for i, message := range answer.Messages {
		entry := message.Entry
		if entry.Key != wantKeys[i] || entry.Revision != wantRevisions[i] || message.Previous != wantPrevious[i] || entry.Deleted != (entry.Key == f.marker) {
			t.Fatalf("message %d = %+v, want key %s revision %d previous %d", i, message, wantKeys[i], wantRevisions[i], wantPrevious[i])
		}
		stored, err := f.bucket.GetFromLeader(t.Context(), entry.Key)
		if err != nil || !slices.Equal(entry.Value, stored.Value) {
			t.Fatalf("message %d changed stored bytes: %q, stored %q, %v", i, entry.Value, stored.Value, err)
		}
	}
	if answer.End == nil || *answer.End != (rolelease.DrainEnd{Pending: 0, Last: 8}) {
		t.Fatalf("terminal evidence = %+v, want actual EOB pending 0 last 8", answer.End)
	}
	open, err := rolelease.DecideDrain(7, controlDrainRole, controlDrainActivation, f.prepare, answer, nil, rolelease.DrainState{})
	if err != nil || open.Complete || len(open.Remaining) != 0 {
		t.Fatalf("live executors authorized drain: %+v, %v", open, err)
	}
	ended := map[string]bool{}
	for _, key := range f.live {
		ended[key] = true
	}
	complete, err := rolelease.DecideDrain(7, controlDrainRole, controlDrainActivation, f.prepare, answer, ended, open)
	if err != nil || !complete.Complete || len(complete.Remaining) != 3 {
		t.Fatalf("complete exchange with ended executors = %+v, %v", complete, err)
	}
	for i, remaining := range complete.Remaining {
		if remaining.Key != f.live[i] || remaining.Revision != wantRevisions[i] || !remaining.Ended {
			t.Fatalf("remaining operation %d = %+v", i, remaining)
		}
	}
}

func TestControlDrainRequiresPreparedHead(t *testing.T) {
	for _, name := range []string{"older head", "missing head", "deleted head", "wrong activation"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newControlDrainFixture(t)
			activation, prepare := controlDrainActivation, f.prepare
			if name == "missing head" {
				js, err := jetstream.New(f.conn)
				if err != nil {
					t.Fatal(err)
				}
				stream, err := js.Stream(t.Context(), f.bucket.stream)
				if err != nil {
					t.Fatal(err)
				}
				if err := stream.DeleteMsg(t.Context(), f.prepare); err != nil {
					t.Fatal(err)
				}
			}
			if name == "deleted head" {
				apply(t, f.bucket, rolelease.DeleteOp(controlDrainHead, f.prepare))
			}
			answer, err := f.bucket.Drain(testnats.Context(t), 7, controlDrainRole)
			if err != nil {
				t.Fatal(err)
			}
			if name == "older head" {
				prepare = apply(t, f.bucket, rolelease.UpdateOp(controlDrainHead, f.head, f.prepare)).Revisions[0]
			}
			if name == "wrong activation" {
				activation = strings.Repeat("b", 32)
			}
			state, err := rolelease.DecideDrain(7, controlDrainRole, activation, prepare, answer, controlDrainEnded(f), rolelease.DrainState{})
			if !errors.Is(err, rolelease.ErrDrainAnswer) || state.Complete {
				t.Fatalf("%s authorized drain: %+v, %v", name, state, err)
			}
		})
	}
}

func TestControlDrainRejectsIncompleteWireEvidence(t *testing.T) {
	for _, row := range []struct {
		name      string
		mutate    func([]*nats.Msg) []*nats.Msg
		transport bool
	}{
		{"no EOB", func(w []*nats.Msg) []*nats.Msg { return w[:len(w)-1] }, true},
		{"pending count", func(w []*nats.Msg) []*nats.Msg { w[len(w)-1].Header.Set("Nats-Num-Pending", "1"); return w }, false},
		{"wrong final last", func(w []*nats.Msg) []*nats.Msg { w[len(w)-1].Header.Set("Nats-Last-Sequence", "999"); return w }, false},
		{"missing message", func(w []*nats.Msg) []*nats.Msg { return slices.Delete(w, 1, 2) }, false},
		{"first predecessor", func(w []*nats.Msg) []*nats.Msg { w[0].Header.Set("Nats-Last-Sequence", "1"); return w }, false},
		{"out of order", func(w []*nats.Msg) []*nats.Msg { w[0], w[1] = w[1], w[0]; return w }, false},
		{"wrong stream", func(w []*nats.Msg) []*nats.Msg { w[0].Header.Set("Nats-Stream", "KV_other"); return w }, true},
		{"unrequested subject", func(w []*nats.Msg) []*nats.Msg {
			w[0].Header.Set("Nats-Subject", "$KV."+rolelease.LeaseBucket+".ctl.7.other")
			return w
		}, true},
		{"malformed revision", func(w []*nats.Msg) []*nats.Msg { w[0].Header.Set("Nats-Sequence", "not-a-number"); return w }, true},
		{"duplicate predecessor", func(w []*nats.Msg) []*nats.Msg { w[0].Header.Add("Nats-Last-Sequence", "0"); return w }, true},
		{"malformed terminal count", func(w []*nats.Msg) []*nats.Msg { w[len(w)-1].Header.Del("Nats-Num-Pending"); return w }, true},
		{"unknown marker", func(w []*nats.Msg) []*nats.Msg { w[0].Header.Set("KV-Operation", "UNKNOWN"); return w }, true},
		{"error after data", func(w []*nats.Msg) []*nats.Msg {
			w[len(w)-1] = &nats.Msg{Header: nats.Header{"Status": {"500"}, "Description": {"read failed"}}}
			return w
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newControlDrainFixture(t)
			wire := row.mutate(controlDrainWire(t, f))
			calls := controlDrainReplies(t, f, wire)
			ctx := testnats.Context(t)
			if row.name == "no EOB" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 250*time.Millisecond)
				defer cancel()
			}
			answer, err := f.bucket.Drain(ctx, 7, controlDrainRole)
			if row.transport && (err == nil || answer.End != nil) {
				t.Fatalf("malformed exchange supplied terminal evidence: %+v, %v", answer, err)
			}
			if !row.transport && err != nil {
				t.Fatalf("well-formed wire evidence was not passed to the core: %v", err)
			}
			if err == nil {
				if len(answer.Messages) != len(wire)-1 {
					t.Fatalf("wire evidence was dropped or expanded: %+v", answer)
				}
				for i, message := range answer.Messages {
					previous, parseErr := strconv.ParseUint(wire[i].Header.Get("Nats-Last-Sequence"), 10, 64)
					if parseErr != nil || message.Previous != previous {
						t.Fatalf("message %d predecessor changed: %+v, wire %s", i, message, wire[i].Header.Get("Nats-Last-Sequence"))
					}
				}
				pending, _ := strconv.ParseUint(wire[len(wire)-1].Header.Get("Nats-Num-Pending"), 10, 64)
				last, _ := strconv.ParseUint(wire[len(wire)-1].Header.Get("Nats-Last-Sequence"), 10, 64)
				if answer.End == nil || *answer.End != (rolelease.DrainEnd{Pending: pending, Last: last}) {
					t.Fatalf("terminal evidence changed: %+v, wire pending %d last %d", answer.End, pending, last)
				}
			}
			state, decisionErr := rolelease.DecideDrain(7, controlDrainRole, controlDrainActivation, f.prepare, answer, controlDrainEnded(f), rolelease.DrainState{})
			if decisionErr == nil || state.Complete {
				t.Fatalf("partial exchange authorized drain despite transport error %v: %+v, %v", err, state, decisionErr)
			}
			if calls.Load() != 1 {
				t.Fatalf("drain retried a failed exchange %d times", calls.Load())
			}
		})
	}
}

func TestControlDrainRejectsJoinedExchanges(t *testing.T) {
	t.Parallel()
	f := newControlDrainFixture(t)
	first := controlDrainWire(t, f)
	apply(t, f.bucket, rolelease.PutOp(f.live[0], first[0].Data))
	second := controlDrainWire(t, f)
	wire := append(first[:len(first)-1], second...)
	calls := controlDrainReplies(t, f, wire)
	answer, err := f.bucket.Drain(testnats.Context(t), 7, controlDrainRole)
	if err != nil {
		t.Fatalf("joined wire evidence was not passed to the core: %v", err)
	}
	if len(answer.Messages) != 10 || answer.Messages[5].Previous != 0 {
		t.Fatalf("joined exchanges were rewritten into one chain: %+v", answer)
	}
	state, decisionErr := rolelease.DecideDrain(7, controlDrainRole, controlDrainActivation, f.prepare, answer, controlDrainEnded(f), rolelease.DrainState{})
	if decisionErr == nil || state.Complete || calls.Load() != 1 {
		t.Fatalf("joined exchanges authorized drain: %+v, decision %v, transport %v, calls %d", state, decisionErr, err, calls.Load())
	}
}

func TestControlDrainStaysOnCapturedAttempt(t *testing.T) {
	t.Parallel()
	f := newControlDrainFixture(t)
	attempt, end := context.WithCancel(t.Context())
	bucket, err := NewBucket(attempt, f.conn, rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	end()
	answer, err := bucket.Drain(testnats.Context(t), 7, controlDrainRole)
	if !errors.Is(err, context.Canceled) || answer.End != nil {
		t.Fatalf("ended attempt supplied a drain: %+v, %v", answer, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	answer, err = f.bucket.Drain(ctx, 7, controlDrainRole)
	if !errors.Is(err, context.Canceled) || answer.End != nil {
		t.Fatalf("canceled caller supplied a drain: %+v, %v", answer, err)
	}
	f.conn.Close()
	answer, err = f.bucket.Drain(testnats.Context(t), 7, controlDrainRole)
	if !errors.Is(err, nats.ErrConnectionClosed) || answer.End != nil {
		t.Fatalf("lost captured connection supplied a drain: %+v, %v", answer, err)
	}
}

func TestControlDrainRejectsInvalidTarget(t *testing.T) {
	t.Parallel()
	f := newControlDrainFixture(t)
	for _, row := range []struct {
		generation uint64
		role       string
	}{{0, controlDrainRole}, {rolelease.MaxCounter + 1, controlDrainRole}, {7, ""}, {7, "INFRA.*"}, {7, "INFRA.reviewer.extra"}} {
		answer, err := f.bucket.Drain(testnats.Context(t), row.generation, row.role)
		if err == nil || answer.End != nil {
			t.Fatalf("invalid drain target %+v supplied evidence: %+v, %v", row, answer, err)
		}
	}
	other, err := NewBucket(t.Context(), f.conn, rolelease.SuccessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := other.Drain(testnats.Context(t), 7, controlDrainRole)
	if err == nil || answer.End != nil {
		t.Fatalf("succession bucket supplied CONTROL drain evidence: %+v, %v", answer, err)
	}
}

func controlDrainEnded(f controlDrainFixture) map[string]bool {
	ended := make(map[string]bool, len(f.live))
	for _, key := range f.live {
		ended[key] = true
	}
	return ended
}

func controlDrainWire(t *testing.T, f controlDrainFixture) []*nats.Msg {
	t.Helper()
	inbox := f.conn.NewInbox()
	replies, err := f.conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replies.Unsubscribe() }()
	body, err := json.Marshal(map[string][]string{"multi_last": {f.bucket.subject(controlDrainHead), f.bucket.subject(controlDrainHead + ".*")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.conn.PublishRequest("$JS.API.DIRECT.GET."+f.bucket.stream, inbox, body); err != nil {
		t.Fatal(err)
	}
	var wire []*nats.Msg
	for {
		msg, err := replies.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		wire = append(wire, msg)
		if msg.Header.Get("Status") != "" {
			if msg.Header.Get("Status") != "204" || msg.Header.Get("Description") != "EOB" {
				t.Fatalf("real direct exchange ended without EOB: %+v", msg)
			}
			return wire
		}
	}
}

func controlDrainReplies(t *testing.T, f controlDrainFixture, wire []*nats.Msg) *atomic.Int32 {
	t.Helper()
	js, err := jetstream.New(f.conn)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), f.bucket.stream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.AllowDirect = false
	if _, err := js.UpdateStream(t.Context(), config); err != nil {
		t.Fatal(err)
	}
	calls := new(atomic.Int32)
	sub, err := f.conn.Subscribe("$JS.API.DIRECT.GET."+f.bucket.stream, func(request *nats.Msg) {
		calls.Add(1)
		for _, msg := range wire {
			if err := f.conn.PublishMsg(&nats.Msg{Subject: request.Reply, Header: msg.Header, Data: msg.Data}); err != nil {
				t.Error(fmt.Errorf("send controlled drain response: %w", err))
				return
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return calls
}
