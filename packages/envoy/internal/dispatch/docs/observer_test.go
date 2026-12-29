package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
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
				return service.events.QueueAppend(batch, model.Event{IssueKey: issueKey, Type: "artifact.edited", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": "observer-probe"}}, func(event model.Event) { id = event.ID; sink(event) })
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

// sentCommitTimes keeps the commit times that a LiveDelivery sends the other processes, by event id.
type sentCommitTimes map[int64]time.Time

func (sent sentCommitTimes) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	for _, payload := range args[0].([]string) {
		var stamps [][2]int64
		if err := json.Unmarshal([]byte(payload), &stamps); err != nil {
			return pgconn.CommandTag{}, err
		}
		for _, stamp := range stamps {
			sent[stamp[1]] = time.UnixMicro(stamp[0]).UTC()
		}
	}
	return pgconn.CommandTag{}, nil
}

// A ledger's own event and one that its caller publishes have the time at which the ledger's commit was
// answered: not 3 s later, when the document's room has applied the write, and not 5 s after that, when the
// caller publishes. A second ledger of the same request has the time of its own commit.
func TestTheEventsOfALedgerHaveTheTimeOfItsCommit(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	fake := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	delivery := events.NewLiveDelivery(metrics.New(), fake)
	service.events.TimeDeliveries(delivery)
	service.afterLiveCommit = func(string) { fake.Advance(3 * time.Second) }
	ctx := context.Background()
	var issueKey *string
	if err := service.store.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, artifactID).Scan(&issueKey); err != nil {
		t.Fatal(err)
	}
	actor := model.Actor{Kind: "user", ID: "alice"}
	probe := model.Event{IssueKey: issueKey, Type: "artifact.edited", Actor: actor, Payload: map[string]any{"id": "commit-time-probe"}}
	want := sentCommitTimes{}
	for _, op := range []model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}, {Op: "replace", Find: "Beta", With: "Gamma"}} {
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		joined, ledger := service.Join(ctx, tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{op}, actor, nil); err != nil {
			t.Fatal(err)
		}
		var own, callers model.Event
		sink := eventSink(joined)
		if err := ledger.Queue(func(batch *store.WriteBatch) error {
			if err := service.events.QueueAppend(batch, probe, func(event model.Event) { own = event; sink(event) }); err != nil {
				return err
			}
			return service.events.QueueAppend(batch, probe, func(event model.Event) { callers = event })
		}); err != nil {
			t.Fatal(err)
		}
		committed := fake.Now()
		if err := ledger.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if took := fake.Now().Sub(committed); took != 3*time.Second {
			t.Fatalf("the commit's work on the document's room took %v, want 3s", took)
		}
		fake.Advance(5 * time.Second)
		service.events.PublishAt(ledger.CommittedAt(), callers)
		want[own.ID], want[callers.ID] = committed, committed
	}
	sent := sentCommitTimes{}
	delivery.SendLast(ctx, sent)
	for id, committed := range want {
		if got := sent[id]; !got.Equal(committed) {
			t.Errorf("event %d has the commit time %v, want %v", id, got, committed)
		}
	}
}
