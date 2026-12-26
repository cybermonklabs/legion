//go:build natslive

package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAcquisitionWitnessPreservesRecoveredBytesBeforeActivation(t *testing.T) {
	for _, row := range []struct {
		name     string
		frontier time.Time
	}{
		{"frontier-bearing recovered checkpoint", time.Date(2026, 12, 12, 4, 0, 0, 123456789, time.UTC)},
		{"frontier-free recovered checkpoint", time.Time{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w := startWorld(t)
			a, _, _ := w.acquire(t, 0, config(0, holderA))
			checkpoint := w.checkpointAt(t, w.source(t, 0))
			checkpoint.EndsFrontierAt = row.frontier
			witnessBoundaryRecoveredCheckpoint(t, w, a, checkpoint)
		})
	}
}

func witnessBoundaryRecoveredCheckpoint(t *testing.T, w *world, a *store.Owner, checkpoint listenerwire.FanoutCheckpoint) {
	t.Helper()
	const p = 0
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	checkpointSubject := stateSubject(listenerwire.CheckpointKey(p))
	ownerSubject := stateSubject(store.OwnerKey(p))
	key := contextKey(t, p)
	value := stateValue(t, checkpoint.SourceSeq)
	if err := a.Advance(ctx, checkpoint, map[string][]byte{key: value}); err != nil {
		t.Fatalf("advance the seeded checkpoint: %v", err)
	}
	if err := a.Checkpoint(ctx); err != nil {
		t.Fatalf("commit the seeded checkpoint: %v", err)
	}
	original := w.rawRecord(t, "checkpoint", "progress commit", stateStream, map[string]any{"last_by_subj": checkpointSubject})
	_, priorWitness, err := a.WitnessCheckpoint(ctx)
	if err != nil {
		t.Fatalf("witness the prior owner's checkpoint: %v", err)
	}
	before := w.rawRecord(t, "checkpoint", "before acquisition", stateStream, map[string]any{"last_by_subj": checkpointSubject})
	identity := w.streamID(t, stateStream)
	stored := strconv.FormatUint(original.seq, 10)
	header := witnessBoundaryHeaders(t, before.header)
	if original.seq == 0 || before.seq != priorWitness || before.seq <= original.seq || !bytes.Equal(before.data, original.data) ||
		header["envoy-checkpoint-stored-seq"] != stored || identity == "" || header["envoy-checkpoint-stream-id"] != identity {
		t.Fatalf("prior production witness: original stored sequence=%d, current revision=%d, returned witness=%d, identity=%q, header=%q, body=%q; original body=%q",
			original.seq, before.seq, priorWitness, identity, before.header, before.data, original.data)
	}
	recoveredCheckpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](before.data)
	if err != nil || !recoveredCheckpoint.EndsFrontierAt.Equal(checkpoint.EndsFrontierAt) || recoveredCheckpoint.SourceSeq != checkpoint.SourceSeq {
		t.Fatalf("checkpoint recovered before acquisition=%+v, %v; want source %d and frontier %s", recoveredCheckpoint, err, checkpoint.SourceSeq, checkpoint.EndsFrontierAt)
	}
	t.Logf("pre-acquisition checkpoint: stream=%s identity=%s subject=%s original_stored_sequence=%d current_revision=%d raw_header=%q raw_body=%q",
		stateStream, identity, before.subject, original.seq, before.seq, before.header, before.data)

	trace := &fanouttest.SocketTrace{}
	conn, proxy := w.rig.ConnectFanout(t, 1, trace.Dialer())
	defer func() {
		for _, exchange := range trace.Exchanges() {
			witnessBoundaryLogExchange(t, exchange)
		}
	}()
	b, err := store.NewContender(ctx, conn, config(p, holderB))
	if err != nil {
		t.Fatalf("open the acquiring contender: %v", err)
	}
	defer b.Close()
	held := proxy.Withhold(checkpointSubject, "Nats-Batch-Commit: 1\r\n")
	defer held.Release()
	takeKey(t, b)
	installBoth(t, b)
	testwait.Receive(t, "the witness commit request held before the server", held.Held())
	watch := &joinWatch{Context: ctx, joined: make(chan struct{})}
	type activationResult struct {
		owner    *store.Owner
		err      error
		returned int
	}
	done := make(chan activationResult, 1)
	activationStarted := trace.Mark()
	go func() {
		owner, err := b.Activate(watch)
		done <- activationResult{owner: owner, err: err, returned: trace.Mark()}
	}()
	testwait.Until(t, "Activate to join the unfinished witness branch", func() (string, bool) {
		select {
		case result := <-done:
			t.Fatalf("Activate returned before the held witness commit: owner=%v error=%v return_mark=%d", result.owner, result.err, result.returned)
		default:
		}
		select {
		case <-watch.joined:
			return "waiting on its join context", true
		default:
			return "not waiting on its join context", false
		}
	})
	for _, exchange := range trace.Exchanges() {
		if exchange.Subject == ownerSubject {
			record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](exchange.Data)
			if err != nil || record.Phase != listenerwire.FanoutPhaseAcquiring {
				t.Fatalf("owner write while the witness commit is held: body=%q, %v", exchange.Data, err)
			}
		}
	}
	held.Release()
	result := testwait.Receive(t, "Activate after the witness commit is released", done)
	if result.err != nil || result.owner == nil {
		t.Fatalf("Activate after the witness commit: owner=%v error=%v", result.owner, result.err)
	}
	owner := result.owner
	takeover, witness, err := owner.TakeoverCheckpoint()
	if err != nil || takeover == nil || !reflect.DeepEqual(*takeover, recoveredCheckpoint) {
		t.Fatalf("activated owner's recovered checkpoint=%+v, witness=%d, %v; want %+v", takeover, witness, err, recoveredCheckpoint)
	}
	state, err := owner.RecoveredState()
	if err != nil || !bytes.Equal(state[key], value) {
		t.Fatalf("activated owner's recovered state[%s]=%q, %v; want %q", key, state[key], err, value)
	}

	var openingReads, ownerWrites, witnessRequests []fanouttest.Exchange
	for _, exchange := range trace.Exchanges() {
		switch exchange.Subject {
		case fanouttest.MessageGet(stateStream):
			var request struct {
				LastBySubject string `json:"last_by_subj"`
			}
			if json.Unmarshal(exchange.Data, &request) == nil && request.LastBySubject == checkpointSubject {
				openingReads = append(openingReads, exchange)
			}
		case ownerSubject:
			ownerWrites = append(ownerWrites, exchange)
		case checkpointSubject:
			witnessRequests = append(witnessRequests, exchange)
		}
	}
	if len(openingReads) != 1 || len(ownerWrites) != 2 || len(witnessRequests) != 2 {
		t.Fatalf("acquisition trace: checkpoint leader reads=%d, owner writes=%d, witness requests=%d; want 1, 2, 2", len(openingReads), len(ownerWrites), len(witnessRequests))
	}
	opening, acquiring, active := openingReads[0], ownerWrites[0], ownerWrites[1]
	openingReply := witnessBoundaryReply(t, opening)
	var read struct {
		Message *struct {
			Subject string `json:"subject"`
			Seq     uint64 `json:"seq"`
			Header  []byte `json:"hdrs"`
			Data    []byte `json:"data"`
		} `json:"message"`
		Error json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(openingReply.Data, &read); err != nil || len(read.Error) != 0 || read.Message == nil {
		t.Fatalf("acquisition's checkpoint leader reply=%q: %v", openingReply.Data, err)
	}
	if read.Message.Subject != checkpointSubject || read.Message.Seq != before.seq || !bytes.Equal(read.Message.Header, before.header) || !bytes.Equal(read.Message.Data, before.data) {
		t.Fatalf("acquisition's leader read=%+v; want subject=%s current_revision=%d raw_header=%q raw_body=%q", read.Message, checkpointSubject, before.seq, before.header, before.data)
	}
	acquisitionCheckpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](read.Message.Data)
	if err != nil || !acquisitionCheckpoint.EndsFrontierAt.Equal(checkpoint.EndsFrontierAt) || acquisitionCheckpoint.SourceSeq != checkpoint.SourceSeq {
		t.Fatalf("acquisition's decoded checkpoint=%+v, %v; want source %d and frontier %s", acquisitionCheckpoint, err, checkpoint.SourceSeq, checkpoint.EndsFrontierAt)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(read.Message.Data, &fields); err != nil {
		t.Fatalf("acquisition's checkpoint fields=%q: %v", read.Message.Data, err)
	}
	_, frontierPresent := fields["ends_frontier_at"]
	if frontierPresent != !checkpoint.EndsFrontierAt.IsZero() {
		t.Fatalf("acquisition's checkpoint frontier present=%v in raw_body=%q; want present=%v and frontier %s", frontierPresent, read.Message.Data, !checkpoint.EndsFrontierAt.IsZero(), checkpoint.EndsFrontierAt)
	}
	acquiringReply := witnessBoundaryReply(t, acquiring)
	acquiringAck := witnessBoundaryDecodeAck(t, acquiringReply.Data)
	activeReply := witnessBoundaryReply(t, active)
	activeAck := witnessBoundaryDecodeAck(t, activeReply.Data)
	if acquiringAck.Stream != stateStream || acquiringAck.Sequence == 0 || activeAck.Stream != stateStream || activeAck.Sequence != owner.Revision() || activeAck.Sequence <= acquiringAck.Sequence {
		t.Fatalf("owner acknowledgements: acquiring=%+v active=%+v owner_revision=%d", acquiringAck, activeAck, owner.Revision())
	}
	for i, exchange := range ownerWrites {
		record, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](exchange.Data)
		phase := listenerwire.FanoutPhaseAcquiring
		if i == 1 {
			phase = listenerwire.FanoutPhaseActive
		}
		if err != nil || record.Term != b.Term() || record.Holder != holderB || record.Phase != phase {
			t.Fatalf("owner write %d=%q, %v; want holder=%s term=%d phase=%s", i+1, exchange.Data, err, holderB, b.Term(), phase)
		}
	}

	first, second := witnessRequests[0], witnessRequests[1]
	firstHeader, secondHeader := witnessBoundaryHeaders(t, first.Header), witnessBoundaryHeaders(t, second.Header)
	batch := firstHeader["nats-batch-id"]
	if batch == "" || secondHeader["nats-batch-id"] != batch {
		t.Fatalf("witness batch ids: first=%q second=%q; want one nonempty common id", batch, secondHeader["nats-batch-id"])
	}
	for i, exchange := range witnessRequests {
		header := firstHeader
		if i == 1 {
			header = secondHeader
		}
		if exchange.Subject != checkpointSubject || !bytes.Equal(exchange.Data, read.Message.Data) ||
			header["nats-expected-stream"] != stateStream || header["envoy-checkpoint-stream-id"] != identity ||
			header["envoy-checkpoint-stored-seq"] != stored || header["nats-batch-sequence"] != strconv.Itoa(i+1) {
			t.Fatalf("witness member %d: subject=%s header=%q body=%q; want the complete recovered body=%q, original stored sequence=%d and stream identity=%s",
				i+1, exchange.Subject, exchange.Header, exchange.Data, read.Message.Data, original.seq, identity)
		}
	}
	if firstHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(read.Message.Seq, 10) ||
		firstHeader["nats-expected-last-subject-sequence-subject"] != "" || firstHeader["nats-batch-commit"] != "" {
		t.Fatalf("first witness request must condition its own subject on current revision %d, not original stored sequence %d, and must not commit: %q", read.Message.Seq, original.seq, first.Header)
	}
	if secondHeader["nats-expected-last-subject-sequence"] != strconv.FormatUint(acquiringAck.Sequence, 10) ||
		secondHeader["nats-expected-last-subject-sequence-subject"] != ownerSubject || secondHeader["nats-batch-commit"] != "1" {
		t.Fatalf("second witness request must condition owner subject %s on actual acquiring revision %d and commit: %q", ownerSubject, acquiringAck.Sequence, second.Header)
	}
	firstReply, finalReply := witnessBoundaryReply(t, first), witnessBoundaryReply(t, second)
	if len(firstReply.Header) != 0 || len(firstReply.Data) != 0 {
		t.Fatalf("first witness response is not empty: raw_header=%q raw_body=%q", firstReply.Header, firstReply.Data)
	}
	ack := witnessBoundaryDecodeAck(t, finalReply.Data)
	if ack.Stream != stateStream || ack.Batch != batch || ack.Count != 2 || ack.Sequence != witness || witness <= before.seq {
		t.Fatalf("final witness acknowledgement=%+v raw=%q; want stream=%s batch=%s count=2 actual_witness_sequence=%d past current revision=%d", ack, finalReply.Data, stateStream, batch, witness, before.seq)
	}
	if openingReply.Read >= acquiring.Wrote || acquiring.Wrote >= acquiringReply.Read || acquiringReply.Read >= first.Wrote ||
		first.Wrote >= firstReply.Read || firstReply.Read >= second.Wrote || second.Wrote >= finalReply.Read ||
		finalReply.Read >= active.Wrote || active.Wrote >= activeReply.Read || active.Wrote < activationStarted || activeReply.Read >= result.returned {
		t.Fatalf("client-position order: checkpoint_read_reply=%d acquiring_write=%d acquiring_reply=%d witness_1_write=%d witness_1_reply=%d witness_2_write=%d witness_2_reply=%d activation_start_mark=%d active_write=%d active_reply=%d successful_activation_return_mark=%d",
			openingReply.Read, acquiring.Wrote, acquiringReply.Read, first.Wrote, firstReply.Read, second.Wrote, finalReply.Read, activationStarted, active.Wrote, activeReply.Read, result.returned)
	}
	after := w.rawRecord(t, "checkpoint", "after activation", stateStream, map[string]any{"last_by_subj": checkpointSubject})
	afterHeader := witnessBoundaryHeaders(t, after.header)
	if after.seq != witness || !bytes.Equal(after.data, before.data) || afterHeader["envoy-checkpoint-stored-seq"] != stored || afterHeader["envoy-checkpoint-stream-id"] != identity {
		t.Fatalf("stored final witness: revision=%d raw_header=%q raw_body=%q; want witness=%d original_stored_sequence=%d identity=%s raw_body=%q", after.seq, after.header, after.data, witness, original.seq, identity, before.data)
	}
	fanouttest.RequireStateFromTheWitnessedCheckpoint(t, trace.Exchanges(), p)
	t.Logf("witness boundary: original_stored_sequence=%d recovered_current_revision=%d acquiring_owner_revision=%d batch=%s count=%d final_witness_sequence=%d active_owner_revision=%d activation_start_mark=%d successful_activation_return_mark=%d frontier=%s raw_final_ack=%q",
		original.seq, before.seq, acquiringAck.Sequence, batch, ack.Count, witness, owner.Revision(), activationStarted, result.returned, takeover.EndsFrontierAt.Format(time.RFC3339Nano), finalReply.Data)
}

func witnessBoundaryHeaders(t *testing.T, block []byte) map[string]string {
	t.Helper()
	lines, err := (storedRecord{header: block}).lines()
	if err != nil {
		t.Fatal(err)
	}
	header := make(map[string]string, len(lines))
	for _, line := range lines {
		name := strings.ToLower(line.name)
		if _, exists := header[name]; exists {
			t.Fatalf("repeated header %s in %q", line.name, block)
		}
		header[name] = line.value
	}
	return header
}

func witnessBoundaryReply(t *testing.T, exchange fanouttest.Exchange) fanouttest.Reply {
	t.Helper()
	if len(exchange.Replies) != 1 {
		t.Fatalf("request on %s at client position %d has %d paired replies, want 1", exchange.Subject, exchange.Wrote, len(exchange.Replies))
	}
	return exchange.Replies[0]
}

type witnessBoundaryAck struct {
	Stream   string          `json:"stream"`
	Sequence uint64          `json:"seq"`
	Batch    string          `json:"batch"`
	Count    int             `json:"count"`
	Error    json.RawMessage `json:"error"`
}

func witnessBoundaryDecodeAck(t *testing.T, data []byte) witnessBoundaryAck {
	t.Helper()
	var ack witnessBoundaryAck
	if err := json.Unmarshal(data, &ack); err != nil || len(ack.Error) != 0 {
		t.Fatalf("decode acknowledgement %q: %v", data, err)
	}
	return ack
}

func witnessBoundaryLogExchange(t *testing.T, exchange fanouttest.Exchange) {
	t.Helper()
	t.Logf("request: subject=%s client_write_position=%d raw_header=%q raw_body=%q paired_replies=%d", exchange.Subject, exchange.Wrote, exchange.Header, exchange.Data, len(exchange.Replies))
	for i, reply := range exchange.Replies {
		t.Logf("paired reply: request_subject=%s request_write_position=%d reply=%d client_read_position=%d raw_header=%q raw_body=%q", exchange.Subject, exchange.Wrote, i+1, reply.Read, reply.Header, reply.Data)
	}
}
