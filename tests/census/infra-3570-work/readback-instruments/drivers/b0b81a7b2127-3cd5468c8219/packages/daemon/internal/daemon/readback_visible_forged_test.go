package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestReadbackDropsAnAbsentAnswerAtVisibleRevision(t *testing.T) {
	r := newBusRig(t)
	key := r.key(1)
	r.waitingOnAsk(key, "ask-"+key)
	r.boot()
	readbackFillHistory(r, key, 2, 2)
	offer := r.askAnswered(key, "ask-"+key, 2, busPerson)
	readbackCheckAbsentNotice(t, r, offer)
	root := r.recorded(key)
	if root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
		t.Errorf("absent answer %d changed the wait: %s", offer.ID, waitShown(root))
	}
}

func TestReadbackDropsAnAbsentPriorityUpdateAtVisibleRevision(t *testing.T) {
	r := newBusRig(t)
	key := r.key(1)
	r.seedRoot(r.rootAt(key, phase.Admitted))
	r.boot()
	readbackFillHistory(r, key, 2, 50)
	offer := r.issueUpdated(key, "in_progress", 50).with(map[string]any{
		"changed": []string{"priority", "resolved_priority"}, "priority": 1, "resolved_priority": 1,
	})
	readbackCheckAbsentNotice(t, r, offer)
	root := r.recorded(key)
	if root.LastDispatchSeq != 1 || root.Priority.String() == "P1" {
		t.Errorf("absent update %d changed stored priority or sequence: priority=%s sequence=%d", offer.ID, root.Priority.String(), root.LastDispatchSeq)
	}
}

func TestReadbackAppliesACopiedIDOnlyWhenItExists(t *testing.T) {
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	genuine := r.approval(key, artifact, 1, 2, busPerson)
	r.store(genuine)
	r.board.feed(key, 2)
	copied := genuine
	copied.ID = r.freshID()
	readbackCheckAbsentNotice(t, r, copied)
	if record.GateOpen(r.gate(key)) || r.processed(genuine.ID) {
		t.Errorf("absent copied ID %d applied its own approval or the original approval %d", copied.ID, genuine.ID)
	}
	copied.Seq = 3
	r.store(copied)
	r.board.feed(key, 3)
	seq := r.publish(copied)
	if !record.GateOpen(r.gate(key)) && !readbackDeliverySettled(t, r, seq) {
		t.Errorf("copied event %d did not settle after Dispatch stored it at revision 3", copied.ID)
	}
	if !record.GateOpen(r.gate(key)) || r.processed(genuine.ID) {
		t.Errorf("genuine copied ID %d did not become the only approval to open its gate", copied.ID)
	}
	readbackRequireOneReceipt(t, r, copied.ID)
}

func TestReadbackRequiresTheIssueAsWellAsTheStoredID(t *testing.T) {
	r := newBusRig(t)
	owner, other := r.key(1), r.key(2)
	for _, key := range []string{owner, other} {
		r.seedRoot(r.rootAt(key, phase.Admitted))
	}
	r.boot()
	readbackFillHistory(r, other, 2, 2)
	stored := r.issueUpdated(owner, "in_progress", 2).with(map[string]any{
		"changed": []string{"priority", "resolved_priority"}, "priority": 1, "resolved_priority": 1,
	})
	r.store(stored)
	r.board.feed(owner, 2)
	offered := stored.with(map[string]any{"key": other})
	offered.Key = other
	readbackCheckAbsentNotice(t, r, offered)
	if issue := r.recorded(other); issue.LastDispatchSeq != 1 || issue.Priority.String() == "P1" {
		t.Errorf("foreign event %d changed %s at sequence %d and priority %s", stored.ID, other, issue.LastDispatchSeq, issue.Priority.String())
	}
	own := r.publish(stored)
	if !readbackDeliverySettled(t, r, own) || r.recorded(owner).Priority.String() != "P1" {
		t.Errorf("event %d did not settle and apply priority on its own issue %s", stored.ID, owner)
	}
	readbackRequireOneReceipt(t, r, stored.ID)
	reads := r.board.idReadsOf(stored.ID)
	if len(reads) < 2 || reads[0].Issue != other || reads[len(reads)-1].Issue != owner {
		t.Errorf("exact reads of ID %d were %v, want the other issue's lookup followed by the owner's", stored.ID, reads)
	}
}

func readbackFillHistory(r *busRig, key string, from, through int64) {
	for seq := from; seq <= through; seq++ {
		r.store(r.issueUpdated(key, "in_progress", seq).with(map[string]any{"changed": []string{"title"}}))
	}
	r.board.feed(key, through)
}

func readbackCheckAbsentNotice(t *testing.T, r *busRig, offer busEvent) {
	t.Helper()
	stream := r.publish(offer)
	settled := readbackDeliverySettled(t, r, stream)
	reads := r.board.idReadsOf(offer.ID)
	warnings := r.notStoredLines(dispatchSubject(offer.Key, offer.Type), offer.ID)
	t.Logf("event=%d issue=%s visible_revision=%d stream=%d settled=%t id_reads=%+v warnings=%+v", offer.ID, offer.Key, offer.Seq, stream, settled, reads, warnings)
	if len(reads) == 0 || reads[0].Issue != offer.Key {
		t.Errorf("the visible-revision fixture did not read event %d under %s", offer.ID, offer.Key)
	}
	if !settled {
		t.Errorf("the worker did not acknowledge absent event %d at visible revision %d", offer.ID, offer.Seq)
	}
	if len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["project"] != "" || fmt.Sprint(warnings[0]["seq"]) != fmt.Sprint(offer.Seq) || warnings[0]["dispatch_answer"] != "[]" {
		t.Errorf("absent event %d did not produce the required warning: %+v", offer.ID, warnings)
	}
	if r.processed(offer.ID) {
		t.Errorf("absent event %d created a receipt", offer.ID)
	}
}
