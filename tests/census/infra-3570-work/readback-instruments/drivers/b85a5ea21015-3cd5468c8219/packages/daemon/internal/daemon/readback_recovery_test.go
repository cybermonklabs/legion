package daemon

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackAcknowledgesAbsentApprovalAtVisibleRevision(t *testing.T) {
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	stored := r.issueUpdated(key, "in_progress", 2)
	r.store(stored)
	r.board.feed(key, 2)
	offer := r.approval(key, artifact, 1, 2, busPerson)
	sequence := r.publish(offer)
	settled := readbackDeliverySettled(t, r, sequence)
	ack := readbackConsumerInfo(t, r)
	reads := r.board.idReadsOf(offer.ID)
	warnings := r.notStoredLines(dispatchSubject(key, offer.Type), offer.ID)
	t.Logf("event=%d visible_revision=2 id_reads=%+v absent_warnings=%+v stream=%d ack_floor=%d pending=%d",
		offer.ID, reads, warnings, sequence, ack.AckFloor.Stream, ack.NumAckPending)
	if len(reads) == 0 || reads[0].Issue != key {
		t.Fatalf("the visible-revision fixture never reached the exact event-ID read for %s/%d", key, offer.ID)
	}
	if !settled {
		t.Errorf("read-back of absent event %d at visible revision 2 left stream sequence %d unacknowledged", offer.ID, sequence)
	}
	if len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["project"] != "" || warnings[0]["seq"] != float64(2) || warnings[0]["dispatch_answer"] != "[]" {
		t.Errorf("warning for absent event %d = %+v, want one carrying subject, ID, revision, empty project and empty read result", offer.ID, warnings)
	}
	if r.processed(offer.ID) || record.GateOpen(r.gate(key)) {
		t.Errorf("absent event %d recorded a receipt or opened the gate", offer.ID)
	}
}

func TestReadbackDuplicateDoesNotReadOrApplyTwice(t *testing.T) {
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	stored := r.approval(key, artifact, 1, 2, busPerson)
	r.store(stored)
	r.board.feed(key, 2)
	subject := dispatchSubject(key, stored.Type)
	envelope := dispatchEnvelope(subject, stored.ID, stored.raw())
	first := r.publishEnvelope(subject, envelope)
	if !readbackDeliverySettled(t, r, first) || !r.processed(stored.ID) || !record.GateOpen(r.gate(key)) {
		t.Fatalf("the genuine approval %d never settled before the duplicate offer", stored.ID)
	}
	before := readbackConsumerInfo(t, r)
	beforeReads := r.board.idReadsOf(stored.ID)
	beforeGate := gateShown(r.gate(key))
	if len(beforeReads) == 0 || beforeReads[0].Issue != key {
		t.Fatalf("approval %d has no exact event-ID read against %s", stored.ID, key)
	}
	second := r.publishEnvelope(subject, envelope)
	if second <= first || !readbackDeliverySettled(t, r, second) {
		t.Fatalf("the duplicate id %d was not a separate settled broker delivery: first=%d second=%d", stored.ID, first, second)
	}
	after := readbackConsumerInfo(t, r)
	afterReads := r.board.idReadsOf(stored.ID)
	afterGate := gateShown(r.gate(key))
	t.Logf("event=%d streams=%d,%d ack_floors=%d,%d reads=%+v -> %+v gate=%s -> %s", stored.ID, first, second,
		before.AckFloor.Stream, after.AckFloor.Stream, beforeReads, afterReads, beforeGate, afterGate)
	if len(afterReads) != len(beforeReads) || beforeGate != afterGate {
		t.Errorf("duplicate approval %d changed either the exact lookup count or the gate", stored.ID)
	}
	readbackRequireOneReceipt(t, r, stored.ID)
}

func TestReadbackRetriesAnEventLookupFailure(t *testing.T) {
	readbackApprovalRecovery(t, "id", false)
}

func TestReadbackRetriesAHistoryReadFailure(t *testing.T) {
	readbackApprovalRecovery(t, "history", false)
}

func TestReadbackWaitsForTheSnapshotRevision(t *testing.T) {
	readbackApprovalRecovery(t, "snapshot", false)
}

func TestReadbackWaitsWhenBothReadsLag(t *testing.T) {
	readbackApprovalRecovery(t, "snapshot", true)
}

func readbackApprovalRecovery(t *testing.T, block string, delayedEvent bool) {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	seq := int64(2)
	if block == "history" {
		seq = 3
		r.store(r.issueUpdated(key, "in_progress", 2))
	}
	stored := r.approval(key, artifact, 1, seq, busPerson)
	var armed, released atomic.Bool
	var withheld, emptyIDs, lateIDs, lateHistories atomic.Int64
	path := "/api/v1/issues/" + key + "/events"
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !armed.Load() {
			return false
		}
		if block == "snapshot" && cutoverSnapshot(req, key) && !released.Load() {
			withheld.Add(1)
			writeCutoverSnapshot(t, w, r.cfg.Project, key, seq-1)
			return true
		}
		if req.Method != http.MethodGet || req.URL.Path != path {
			return false
		}
		query := req.URL.Query()
		exactID := query.Get("ids") == fmt.Sprint(stored.ID)
		history := query.Has("after") && !query.Has("ids")
		if delayedEvent && exactID && !released.Load() {
			emptyIDs.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			return true
		}
		if released.Load() {
			if exactID {
				lateIDs.Add(1)
			}
			if history {
				lateHistories.Add(1)
			}
			return false
		}
		if block == "id" && exactID || block == "history" && history {
			withheld.Add(1)
			http.Error(w, "planted one-read outage", http.StatusServiceUnavailable)
			return true
		}
		return false
	})
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	if !delayedEvent {
		r.store(stored)
	}
	r.board.feed(key, seq)
	armed.Store(true)
	stream := r.publish(stored)
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return withheld.Load() >= 1 }) {
		t.Fatalf("blocking %s did not reach the targeted HTTP boundary for event %d", block, stored.ID)
	}
	before := readbackConsumerInfo(t, r)
	if before.Delivered.Stream < stream || before.AckFloor.Stream >= stream || r.processed(stored.ID) || record.GateOpen(r.gate(key)) {
		t.Errorf("blocked %s event %d did not stay pending without effect: delivery=%d ack=%d target=%d", block, stored.ID,
			before.Delivered.Stream, before.AckFloor.Stream, stream)
	}
	if delayedEvent {
		// Keep the snapshot and exact lookup stale until the broker retries the same delivery.
		if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool { return withheld.Load() >= 2 }) {
			t.Errorf("the same notice did not retry while both reads lagged")
		}
		if emptyIDs.Load() == 0 {
			t.Errorf("no empty event-ID response was observed while the snapshot lagged")
		}
		r.store(stored)
	}
	released.Store(true)
	if !readbackDeliverySettled(t, r, stream) {
		t.Errorf("the genuine event %d did not settle after releasing the %s read", stored.ID, block)
	}
	after := readbackConsumerInfo(t, r)
	t.Logf("block=%s event=%d stream=%d blocked_reads=%d empty_id_reads=%d exact_reads_after=%d history_reads_after=%d broker_deliveries=%d -> %d ack_floor=%d -> %d",
		block, stored.ID, stream, withheld.Load(), emptyIDs.Load(), lateIDs.Load(), lateHistories.Load(),
		before.Delivered.Consumer, after.Delivered.Consumer, before.AckFloor.Stream, after.AckFloor.Stream)
	if after.Delivered.Consumer <= before.Delivered.Consumer || lateIDs.Load() == 0 || block == "history" && lateHistories.Load() == 0 {
		t.Errorf("the broker or the required HTTP routes did not show the retry of event %d", stored.ID)
	}
	if !record.GateOpen(r.gate(key)) {
		t.Errorf("the stored person approval %d did not open its gate after the %s read recovered", stored.ID, block)
	}
	readbackRequireOneReceipt(t, r, stored.ID)
}

func readbackConsumerInfo(t *testing.T, r *busRig) *jetstream.ConsumerInfo {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	return consumer.CachedInfo()
}
