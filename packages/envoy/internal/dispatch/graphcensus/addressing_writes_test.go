package graphcensus

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type addressingWrites struct {
	database *store.Store
	broker   *events.Broker
}

func newAddressingWrites(t *testing.T) addressingWrites {
	t.Helper()
	writes := addressingWrites{database: storetest.Open(t), broker: events.NewBroker()}
	if _, err := writes.database.Pool.Exec(context.Background(),
		`insert into projects (key, name, default_assignee) values ('CENS', 'Census', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	return writes
}

func (w addressingWrites) write(t *testing.T, rows func(ctx context.Context, tx pgx.Tx) (model.Event, error)) model.Event {
	t.Helper()
	ctx := context.Background()
	tx, err := w.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	event, err := rows(ctx, tx)
	if err != nil {
		t.Fatalf("write the rows of a %s: %v", event.Type, err)
	}
	appended, err := w.broker.Append(ctx, tx, event)
	if err != nil {
		t.Fatalf("append the %s event: %v", event.Type, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the %s: %v", event.Type, err)
	}
	w.broker.Publish(appended)
	return appended
}

func (w addressingWrites) createIssue(t *testing.T, key string, number int, rank string, by model.Actor) model.Event {
	t.Helper()
	return w.write(t, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
		creator, err := json.Marshal(by)
		if err != nil {
			return model.Event{}, err
		}
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, 'CENS', $2, 'Routed and re-routed', $3, $4)
		`, key, number, creator, rank); err != nil {
			return model.Event{}, err
		}
		return model.Event{
			IssueKey: new(key), Type: "issue.created", Actor: by,
			Payload: model.IssueEventPayload{
				Issue:   model.Issue{Key: key, Title: "Routed and re-routed", Status: "todo"},
				Changed: []string{"title", "status"},
			},
		}, nil
	})
}
