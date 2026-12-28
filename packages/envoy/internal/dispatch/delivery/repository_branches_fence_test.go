package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

// The window pass records a repository's default branch under its lease's fence, as it fences its
// other writes: once a successor advanced the generation, the former holder's write writes nothing.
func TestTheRepositoryBranchWriteOfAHolderThatLostItsLeaseWritesNothing(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	broker := events.NewBroker()
	const repo = "acme/widgets"
	readAt := time.Date(2026, 12, 28, 8, 0, 0, 0, time.UTC)
	holder := func() context.Context {
		t.Helper()
		fence, err := duty.AdvanceGeneration(t.Context(), pool, windowReconcileLease)
		if err != nil {
			t.Fatal(err)
		}
		ctx, end := duty.WithFence(t.Context(), fence)
		t.Cleanup(end)
		return ctx
	}
	rows := func() string {
		t.Helper()
		var held string
		if err := pool.QueryRow(t.Context(), `
			select coalesce((select jsonb_agg(to_jsonb(b) order by b.repo) from repository_default_branches b), '[]')::text`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	former, successor := holder(), holder()
	before := rows()
	if err := writeRepositoryBranch(former, pool, broker, repo, "trunk", readAt, nil); !errors.Is(err, duty.ErrFenced) {
		t.Errorf("the former holder's write answered %v, want %v", err, duty.ErrFenced)
	}
	if after := rows(); after != before {
		t.Errorf("the former holder's write left %s, want %s", after, before)
	}
	if err := writeRepositoryBranch(successor, pool, broker, repo, "trunk", readAt, nil); err != nil {
		t.Fatalf("the successor's write: %v", err)
	}
	if rows() == before {
		t.Error("control: the successor's write changed no row")
	}
}
