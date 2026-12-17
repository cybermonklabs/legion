package mergebotstore_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"time"
)

func TestQueueActionIntentIsDurableAndIdempotent(t *testing.T) {
	t.Parallel()
	s, p, staging := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), staging.Repo, staging.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatalf("record passing staging: %t %v", ok, err)
	}
	journal, ok := any(s).(interface {
		IntendQueueAction(context.Context, string, uuid.UUID, int, string, string) (int64, error)
		ConfirmQueueAction(context.Context, int64, string) error
	})
	if !ok {
		t.Fatal("the store cannot journal and confirm a queue write")
	}
	id, err := journal.IntendQueueAction(t.Context(), staging.Repo, staging.ID, 1, "head-1", "enqueue")
	if err != nil || id <= 0 {
		t.Fatalf("intent = %d, %v", id, err)
	}
	var confirmed bool
	if err := p.QueryRow(t.Context(), `select confirmed_at is not null from merge_bot_queue_actions where id=$1`, id).Scan(&confirmed); err != nil || confirmed {
		t.Fatalf("intent not visible before GitHub: confirmed=%t err=%v", confirmed, err)
	}
	again, err := journal.IntendQueueAction(t.Context(), staging.Repo, staging.ID, 1, "head-1", "enqueue")
	if err != nil || again != id {
		t.Fatalf("repeated intent = %d, %v; want %d", again, err, id)
	}
	if _, err := journal.IntendQueueAction(t.Context(), staging.Repo, staging.ID, 1, "changed-head", "enqueue"); err == nil {
		t.Fatal("accepted an intent at a head not tested in the staging")
	}
	if err := journal.ConfirmQueueAction(t.Context(), id, `{"position":1}`); err != nil {
		t.Fatal(err)
	}
	if err := p.QueryRow(t.Context(), `select confirmed_at is not null from merge_bot_queue_actions where id=$1`, id).Scan(&confirmed); err != nil || !confirmed {
		t.Fatalf("confirmation not visible: confirmed=%t err=%v", confirmed, err)
	}
	if err := journal.ConfirmQueueAction(t.Context(), id, `{"position":2}`); err == nil {
		t.Fatal("accepted a conflicting receipt for the same intent")
	}
}

// An enqueue's receipt names its entry by id and enqueuedAt, and adoption keeps that identity: a
// read of the same id at another enqueuedAt is another entry, and adoption refuses it. The same
// pair is the control.
func TestAdoptQueueEntryKeepsTheReceiptsEntryIdentity(t *testing.T) {
	t.Parallel()
	s, _, staging := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), staging.Repo, staging.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatal(ok, err)
	}
	id, err := s.IntendQueueAction(t.Context(), staging.Repo, staging.ID, 1, "head-1", "enqueue")
	if err != nil {
		t.Fatal(err)
	}
	enqueued := time.Date(2026, 12, 17, 18, 0, 1, 0, time.UTC)
	if err := s.ConfirmQueueAction(t.Context(), id, `{"position":1,"entry":"MQE_1","enqueued_at":"2026-12-17T18:00:01Z"}`); err != nil {
		t.Fatal(err)
	}
	if err := s.AdoptQueueEntry(t.Context(), id, `{"position":1,"entry":"MQE_1","enqueued_at":"2026-12-17T18:00:01Z"}`, enqueued); err != nil {
		t.Fatalf("adopting the receipt's own entry: %v", err)
	}
	if err := s.AdoptQueueEntry(t.Context(), id, `{"position":1,"entry":"MQE_1","enqueued_at":"2026-12-17T18:05:09Z"}`, enqueued.Add(5*time.Minute+8*time.Second)); err == nil {
		t.Fatal("adopted the same entry id at another enqueuedAt as the receipt's entry")
	}
}
