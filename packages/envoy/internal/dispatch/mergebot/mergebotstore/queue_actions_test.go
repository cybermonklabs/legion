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

func TestQueueJournalRecordsObservedAutomaticRemovalOnce(t *testing.T) {
	t.Parallel()
	s, p, staging := pushStaging(t)
	if ok, err := s.EndStaging(t.Context(), staging.Repo, staging.ID, 1, 101, mergebot.StagingPassed, nil, nil, mergebot.ModeLand); !ok || err != nil {
		t.Fatal(ok, err)
	}
	id, err := s.IntendQueueAction(t.Context(), staging.Repo, staging.ID, 1, "head-1", "enqueue")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfirmQueueAction(t.Context(), id, `{"position":1}`); err != nil {
		t.Fatal(err)
	}
	var observed time.Time
	if err := p.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&observed); err != nil {
		t.Fatal(err)
	}
	recorder, ok := any(s).(interface {
		RecordQueueRemoval(context.Context, string, int, string, string, time.Time) (bool, error)
	})
	if !ok {
		t.Fatal("queue journal cannot record automatic removals")
	}
	for n := range 2 {
		recorded, err := recorder.RecordQueueRemoval(t.Context(), staging.Repo, 1, "head-1", "FAILED_CHECKS", observed)
		if err != nil || !recorded {
			t.Fatalf("removal %d: recorded=%t err=%v", n, recorded, err)
		}
	}
	var count int
	var reason string
	var confirmed time.Time
	if err := p.QueryRow(t.Context(), `select count(*),min(reason),min(confirmed_at) from merge_bot_queue_actions where repo=$1 and staging=$2 and action='removed'`, staging.Repo, staging.ID).Scan(&count, &reason, &confirmed); err != nil || count != 1 || reason != "FAILED_CHECKS" || !confirmed.Equal(observed) {
		t.Fatalf("removal journal count=%d reason=%s at=%v err=%v", count, reason, confirmed, err)
	}
	if recorded, err := recorder.RecordQueueRemoval(t.Context(), staging.Repo, 9, "unowned", "FAILED_CHECKS", observed); err != nil || recorded {
		t.Fatalf("unowned removal was attributed to bot: %t %v", recorded, err)
	}
}
