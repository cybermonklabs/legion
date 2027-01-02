package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestReadbackUsesTheStoredApprovalActorOnTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	person, session := r.key(1), r.key(2)
	for _, key := range []string{person, session} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, person, session)
	for _, key := range []string{person, session} {
		r.board.holdDocument("spec-" + key)
	}
	for _, row := range []struct {
		key       string
		stored    map[string]any
		delivered map[string]any
		gateOpen  bool
	}{
		{person, busPerson, busSession, true},
		{session, busSession, busPerson, false},
	} {
		stored := r.approval(row.key, "spec-"+row.key, 1, 2, row.stored)
		r.store(stored)
		r.board.feed(row.key, stored.Seq)
		notice := stored.with(map[string]any{"actor": row.delivered})
		notice.Actor = row.delivered
		if !readbackDeliverySettled(t, r, r.publish(notice)) {
			t.Errorf("approval %d for %s did not settle", stored.ID, row.key)
		}
		gate := r.gate(row.key)
		if record.GateOpen(gate) != row.gateOpen {
			t.Errorf("approval %d from stored actor %v delivered as %v left %s's gate %s; want open=%t", stored.ID, row.stored, row.delivered, row.key, gateShown(gate), row.gateOpen)
		}
		t.Logf("approval=%d stored_actor=%v delivered_actor=%v gate_open=%t", stored.ID, row.stored, row.delivered, record.GateOpen(gate))
		readbackRequireOneReceipt(t, r, stored.ID)
	}
}

func TestReadbackUsesTheStoredAskResponderOnTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	person, session := r.key(1), r.key(2)
	for _, key := range []string{person, session} {
		r.waitingOnAsk(key, "ask-"+key)
	}
	r.boot()
	for _, row := range []struct {
		key       string
		stored    map[string]any
		delivered map[string]any
		closer    string
		personSeq int64
	}{
		{person, busPerson, busSession, record.ClosedByPerson, 2},
		{session, busSession, busPerson, record.ClosedByOther, 0},
	} {
		ask := "ask-" + row.key
		stored := r.askAnswered(row.key, ask, 2, row.stored)
		r.store(stored)
		r.board.feed(row.key, stored.Seq)
		notice := stored
		notice.Actor = row.delivered
		if !readbackDeliverySettled(t, r, r.publish(notice)) {
			t.Errorf("ask answer %d for %s did not settle", stored.ID, ask)
		}
		mirrored, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the stored responder's ask mirror", func(ctx context.Context, tx pgx.Tx) (*record.RootAsk, error) {
			return r.records.RootAsk(ctx, tx, row.key, ask)
		})
		if err != nil || mirrored == nil {
			t.Fatalf("read the mirror of %s: %+v, %v", ask, mirrored, err)
		}
		if mirrored.Open || mirrored.ClosedBy != row.closer || mirrored.ClosedSeq != stored.Seq || mirrored.PersonAnswerSeq != row.personSeq {
			t.Errorf("answer %d stored as %v and delivered as %v left the ask mirror %+v; want closed by %s at %d, person answer sequence %d",
				stored.ID, row.stored, row.delivered, mirrored, row.closer, stored.Seq, row.personSeq)
		}
		personAnswers := len(r.answeredByAsk(row.key))
		if got := personAnswers == 1; got != (row.personSeq > 0) {
			t.Errorf("answer %d left %d person-answer logs for %s, want person answer=%t", stored.ID, personAnswers, ask, row.personSeq > 0)
		}
		t.Logf("answer=%d stored_actor=%v delivered_actor=%v closed_by=%s person_answer_sequence=%d person_answer_logs=%d",
			stored.ID, row.stored, row.delivered, mirrored.ClosedBy, mirrored.PersonAnswerSeq, personAnswers)
		readbackRequireOneReceipt(t, r, stored.ID)
	}
}

func TestReadbackUsesTheStoredChangeRequestActorAndReasonOnTheBus(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	const storedReason = "Name the exact rollback procedure."
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	payload := reviewPayload(artifact, 1, busPerson)
	payload["reason"] = storedReason
	stored := r.event(key, "artifact.changes_requested", 2, busPerson, payload)
	r.store(stored)
	r.board.feed(key, stored.Seq)
	notice := stored.with(map[string]any{"actor": busSession, "reason": "Replace the acceptance condition."})
	notice.Actor = busSession
	if !readbackDeliverySettled(t, r, r.publish(notice)) {
		t.Errorf("change request %d for %s did not settle", stored.ID, key)
	}
	const kind = "design-changes-requested"
	notices := append(noticesOfKind(t, r.st.Pool(), key, kind), noticesIn(t, r.st.Pool(), "outbox_written", key, kind)...)
	var matched []record.Notice
	for _, landed := range notices {
		if landed.Artifact == artifact && landed.Review.Seq == stored.Seq {
			matched = append(matched, landed)
		}
	}
	if len(matched) != 1 || matched[0].Actor != "user:smoke" || matched[0].Reason != storedReason {
		t.Errorf("change request %d produced notices %+v; want one notice naming the stored actor user:smoke and reason %q", stored.ID, matched, storedReason)
	}
	t.Logf("change_request=%d persisted_notices=%+v", stored.ID, matched)
	readbackRequireOneReceipt(t, r, stored.ID)
}
