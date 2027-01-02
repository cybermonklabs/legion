package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const windowLaneEpoch = 1

const windowLaneFloor = 100000

func windowLanePosition(t *testing.T, ctx context.Context, pool *store.Pool) uint64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(ctx, `select greatest(coalesce(max(stream_seq), 0), $1::bigint) from ci_check_runs`, windowLaneFloor).Scan(&seq); err != nil {
		t.Fatalf("read the CI record's newest position: %v", err)
	}
	return uint64(seq)
}

func applyWindowLane(t *testing.T, ctx context.Context, pool *store.Pool, window CIWindow, repo, head string, after uint64, messages ...contracts.Envelope) {
	t.Helper()
	raws := make([]cievents.Raw, 0, len(messages))
	for i, message := range messages {
		data, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		raws = append(raws, cievents.Raw{Stream: ciStreamOf(message.Topic), Subject: message.Topic, Data: data, StreamEpoch: windowLaneEpoch, StreamSeq: after + 1 + uint64(i),
			PublishedAt: time.Now().UTC()})
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := cievents.ApplyBatch(ctx, tx, cievents.Default(), raws)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	var applied []cievents.Applied
	for i, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("the record did not apply message %d (%s): parked %q, refused %q: %v", i, messages[i].PayloadSummary, result.Parked,
				result.Refused, result.Err)
		}
		applied = append(applied, result.Applied...)
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := window.RecordHead(ctx, pool, cievents.StoreReader{Queryer: pool}, repo, head); err != nil {
		t.Fatalf("record the window's view of %s at %s: %v", repo, head, err)
	}
}
