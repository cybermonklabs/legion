package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadbackUsesTheStoredIssueSequenceAndStatusOnTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	root := r.rootAt(key, phase.Admitted)
	root.LastDispatchSeq = 4
	r.seedRoot(root)
	r.boot()
	stored := r.issueUpdated(key, "in_progress", 5)
	r.store(stored)
	for _, seq := range []int64{2, 3, 4, 6, 7, 8, 9} {
		r.store(r.issueUpdated(key, "in_progress", seq).with(map[string]any{"changed": []string{"title"}}))
	}
	r.board.feed(key, 9)
	notice := stored.with(map[string]any{"status": "backlog", "last_seq": 9})
	notice.Seq = 9
	stream := r.publish(notice)
	if !readbackDeliverySettled(t, r, stream) {
		t.Errorf("stored issue event dispatch-%d at sequence 5 did not settle the notice claiming sequence 9 and Backlog", stored.ID)
	}
	if reads := r.board.idReadsOf(stored.ID); len(reads) == 0 || reads[0].Issue != key {
		t.Errorf("Dispatch lookups for event %d = %v, want a lookup qualified by %s", stored.ID, reads, key)
	}
	issue := r.recorded(key)
	if issue.LastDispatchSeq != 5 || issue.DispatchStatus != "in_progress" || issue.Phase != phase.Admitted || issue.StopSeq != 0 {
		t.Errorf("stored event %d left %s with sequence %d, status %s, phase %s, stop sequence %d; want 5, In Progress, admitted and no stop",
			stored.ID, key, issue.LastDispatchSeq, issue.DispatchStatus, issue.Phase, issue.StopSeq)
	}
	readbackRequireOneReceipt(t, r, stored.ID)
}

func TestReadbackUsesTheStoredEventTypeOnTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	update := r.issueUpdated(key, "in_progress", 2).with(map[string]any{
		"changed":           []string{"priority", "resolved_priority"},
		"priority":          1,
		"resolved_priority": 1,
	})
	approval := r.approval(key, artifact, 1, 3, busPerson)
	r.store(update)
	r.store(approval)
	r.board.feed(key, 2)
	misaddressed := approval
	misaddressed.ID, misaddressed.Seq = update.ID, update.Seq
	if !readbackDeliverySettled(t, r, r.publish(misaddressed)) {
		t.Errorf("the notice carrying approval %d with stored update ID %d did not settle", approval.ID, update.ID)
	}
	if got := r.recorded(key).Priority.String(); got != "P1" {
		t.Errorf("stored update %d left priority %q, want P1", update.ID, got)
	}
	readbackRequireOneReceipt(t, r, update.ID)
	if record.GateOpen(r.gate(key)) || r.processed(approval.ID) {
		t.Errorf("the gate or receipt for approval %d appeared before its own notice", approval.ID)
	}
	r.board.feed(key, 3)
	approvalStream := r.publish(approval)
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
		return r.processed(approval.ID) && record.GateOpen(r.gate(key))
	}) {
		t.Errorf("approval %d did not open its gate when its own notice arrived at stream sequence %d", approval.ID, approvalStream)
	}
	readbackRequireOneReceipt(t, r, approval.ID)
}

func readbackDeliverySettled(t *testing.T, r *busRig, sequence uint64) bool {
	t.Helper()
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	return testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
		consumer, err := stream.Consumer(t.Context(), name)
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= sequence
	})
}

func readbackRequireOneReceipt(t *testing.T, r *busRig, id int64) {
	t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, intake.DispatchEventID(id)).Scan(&count); err != nil {
		t.Fatalf("count the receipt of dispatch-%d: %v", id, err)
	}
	if count != 1 {
		t.Errorf("stored event dispatch-%d has %d receipts, want one", id, count)
	}
}
