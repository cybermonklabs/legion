//go:build testhooks

package events

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnEventRecordsTheRankRevisionOfAProjectThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, db).Pool
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true})
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('NEW', 'New', 'alice')`); err != nil {
		t.Fatal(err)
	}
	var seen *int64
	if err := tx.QueryRow(ctx, `select `+store.ProjectRankRevisionOf("'NEW'")).Scan(&seen); err != nil || seen != nil {
		t.Fatalf("the writer reads the revision %v of the new project: %v, want none while another project is private", seen, err)
	}
	event, err := NewBroker().Append(ctx, tx, model.Event{
		ProjectKey: new("NEW"), Type: "project.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ProjectCreatedPayload{Project: model.Project{Key: "NEW"}, Visibility: model.ProjectPublic},
	})
	if err != nil {
		t.Fatalf("record the new project: %v", err)
	}
	var recorded *int64
	if err := tx.QueryRow(ctx, `select (payload->>'rank_revision')::bigint from events where id = $1`, event.ID).Scan(&recorded); err != nil || recorded == nil || *recorded != 0 {
		t.Fatalf("the event records the revision %v: %v, want 0", recorded, err)
	}
}
