package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestLedgerObservesOnlySuccessfullyCommittedEvents(t *testing.T) {
	t.Parallel()
	for _, rollback := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed", true: "rolled_back"}[rollback], func(t *testing.T) {
			service, artifactID := newTestService(t)
			var issueKey *string
			if err := service.store.Pool.QueryRow(t.Context(), `select issue_key from artifacts where id = $1`, artifactID).Scan(&issueKey); err != nil {
				t.Fatal(err)
			}
			var observed []int64
			ctx := events.WithCommittedObserver(context.Background(), func(id int64) { observed = append(observed, id) })
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			ctx, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			sink := eventSink(ctx)
			var id int64
			if err := ledger.Queue(func(batch *store.WriteBatch) error {
				return service.events.QueueAppend(batch, model.Event{IssueKey: issueKey, Type: "artifact.edited", Actor: model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}, Payload: map[string]any{"id": "observer-probe"}}, func(event model.Event) { id = event.ID; sink(event) })
			}); err != nil {
				t.Fatal(err)
			}
			refused := errors.New("refuse this ledger after its event insert")
			if rollback {
				if err := ledger.AfterWrites(func(*store.WriteBatch) error { return refused }); err != nil {
					t.Fatal(err)
				}
			}
			err = ledger.Commit(ctx)
			if rollback && !errors.Is(err, refused) {
				t.Fatalf("rollback error = %v", err)
			}
			if !rollback && err != nil {
				t.Fatal(err)
			}
			var count int
			if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from events where id = $1`, id).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if rollback {
				if len(observed) != 0 || count != 0 {
					t.Fatalf("rolled-back event was observed: %#v, rows=%d", observed, count)
				}
			} else if len(observed) != 1 || observed[0] != id || count != 1 {
				t.Fatalf("committed event missing: %#v, id=%d rows=%d", observed, id, count)
			}
		})
	}
}
