package events

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestIssueEventsCarryTheRankRevision(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedEventOwners(t, db)
	broker := NewBroker()
	for _, tc := range []struct {
		name, update string
		want         int64
	}{
		{"title", `update issues set title = 'renamed' where key = 'PP-1'`, 0},
		{"rank", `update issues set rank = 'A' where key = 'PP-1'`, 1},
		{"title again", `update issues set title = 'renamed again' where key = 'PP-1'`, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if _, err := tx.Exec(ctx, tc.update); err != nil {
				t.Fatal(err)
			}
			event, err := broker.Append(ctx, tx, model.Event{
				IssueKey: new("PP-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: "PP-1"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			payload, ok := event.Payload.(model.IssueEventPayload)
			if !ok || payload.RankRevision == nil || *payload.RankRevision != tc.want {
				t.Fatalf("returned payload = %#v, want revision %d", event.Payload, tc.want)
			}
			var raw []byte
			if err := tx.QueryRow(ctx, `select payload from events where id = $1`, event.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var stored struct {
				RankRevision *int64 `json:"rank_revision"`
			}
			if err := json.Unmarshal(raw, &stored); err != nil || stored.RankRevision == nil || *stored.RankRevision != tc.want {
				t.Fatalf("stored payload = %s (%v), want revision %d", raw, err, tc.want)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestProjectEventsCarryTheRankRevision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change string
		event        model.Event
	}{
		{"setting", `insert into project_rank_orders (project_key, rank_order) values ('PP', 'one_board_order')`, model.Event{
			ProjectKey: new("PP"), Type: "project.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Key: "PP"}},
		}},
		{"visibility", `update projects set visibility = 'private' where key = 'PP'`, model.Event{
			ProjectKey: new("PP"), Type: "project.access_changed", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.ProjectAccessEventPayload{Project: "PP", Change: model.AccessVisibilityChanged},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.Open(t)
			seedEventOwners(t, db)
			ctx := t.Context()
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			if _, err := tx.Exec(ctx, tc.change); err != nil {
				t.Fatal(err)
			}
			event, err := NewBroker().Append(ctx, tx, tc.event)
			if err != nil {
				t.Fatal(err)
			}
			var returned *int64
			switch payload := event.Payload.(type) {
			case model.ProjectUpdatedEventPayload:
				returned = payload.RankRevision
			case model.ProjectAccessEventPayload:
				returned = payload.RankRevision
			}
			if returned == nil || *returned != 1 {
				t.Fatalf("returned project payload = %#v, want revision 1", event.Payload)
			}
			var stored struct {
				RankRevision *int64 `json:"rank_revision"`
			}
			var raw []byte
			if err := tx.QueryRow(ctx, `select payload from events where id = $1`, event.ID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &stored); err != nil || stored.RankRevision == nil || *stored.RankRevision != 1 {
				t.Fatalf("stored project payload = %s (%v), want revision 1", raw, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestAnEventRecordsTheRankRevisionOfAProjectThatItsWriterDoesNotSee: only an owner rule appends such an event, and there
// ProjectRankRevisionOf answers the stored number too. The request itself is refused twice, by the row of the project that
// Append locks and by the policy of events. Both ask dispatch_viewer_projects, as ProjectRankRevisionOf does, so that a
// request is refused exactly where that function would give it no number.
func TestAnEventRecordsTheRankRevisionOfAProjectThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	requests, err := store.OpenRequestPoolForTest(t.Context(), db.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true}),
		"POST /projects", []store.OwnerRule{store.OwnerCreatesProject})
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	create := func(what string, step func(tx pgx.Tx) error) {
		t.Helper()
		if err := store.AsOwner(ctx, tx, store.OwnerCreatesProject, step); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	create("store the new project", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('NEW', 'New', 'alice')`)
		return err
	})
	var seen *int64
	if err := tx.QueryRow(ctx, `select `+store.ProjectRankRevisionOf("'NEW'")).Scan(&seen); err != nil || seen != nil {
		t.Fatalf("the writer reads the revision %v of the new project: %v, want none while another project is private", seen, err)
	}
	created := model.Event{
		ProjectKey: new("NEW"), Type: "project.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ProjectCreatedPayload{Project: model.Project{Key: "NEW"}, Visibility: model.ProjectPublic},
	}
	refused := func(what string, step func(tx pgx.Tx) error, want func(error) bool) {
		t.Helper()
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := step(savepoint); !want(err) {
			t.Errorf("%s: %v, want the refusal of a project that the writer does not see", what, err)
		}
		if err := savepoint.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	refused("the request itself appends the event", func(tx pgx.Tx) error {
		_, err := NewBroker().Append(ctx, tx, created)
		return err
	}, func(err error) bool { return errors.Is(err, pgx.ErrNoRows) })
	refused("the request itself stores the event", func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into events (project_key, seq, type, actor, payload, notify)
			values ('NEW', 1, 'project.created', '{"kind":"user","id":"alice"}', '{"rank_revision":0}', false)`)
		return err
	}, func(err error) bool {
		return store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) && strings.Contains(err.Error(), `row-level security policy for table "events"`)
	})
	var recorded *int64
	create("record the new project", func(tx pgx.Tx) error {
		event, err := NewBroker().Append(ctx, tx, created)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select (payload->>'rank_revision')::bigint from events where id = $1`, event.ID).Scan(&recorded)
	})
	if recorded == nil || *recorded != 0 {
		t.Fatalf("the event records the revision %v, want 0", recorded)
	}
}
