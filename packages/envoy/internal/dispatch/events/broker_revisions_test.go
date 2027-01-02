package events

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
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

func TestAnEventRecordsTheRankRevisionOfAProjectThatItsWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee, visibility) values
		('PUB', 'Public', 'alice', 'public'), ('PRIV', 'Private', 'alice', 'private')`); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, db).Pool
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PUB"}, Open: true}),
		"POST /projects", []ownerrule.Rule{store.OwnerCreatesProject, store.OwnerLogsWrites})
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
	var recorded *int64
	create("record the new project", func(tx pgx.Tx) error {
		event, err := NewBroker().Append(ctx, tx, model.Event{
			ProjectKey: new("NEW"), Type: "project.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.ProjectCreatedPayload{Project: model.Project{Key: "NEW"}, Visibility: model.ProjectPublic},
		})
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select (payload->>'rank_revision')::bigint from events where id = $1`, event.ID).Scan(&recorded)
	})
	if recorded == nil || *recorded != 0 {
		t.Fatalf("the event records the revision %v, want 0", recorded)
	}
}

func TestAnAppendNeedsAWriterThatSeesItsSubjectAndNoOtherRight(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedEventOwners(t, db)
	if _, err := db.Pool.Exec(t.Context(), `insert into issue_links (issue_key, kind, target_key) values ('PP-1', 'blocked_by', 'PP-2');
		insert into projects (key, name, default_assignee, visibility) values ('PRIV', 'Private', 'bob', 'private');
		insert into issues (key, project_key, number, title, created_by, rank) values ('PRIV-1', 'PRIV', 1, 'Hidden', '{"kind":"user","id":"bob"}', 'U');
		revoke all on public.workflow_task_slots, public.pull_request_heads, public.merge_window_repositories from `+store.RequestRole); err != nil {
		t.Fatal(err)
	}
	var hiddenDocument string
	if err := db.Pool.QueryRow(t.Context(), `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('PRIV', 'hidden-md', 'hidden.md', 'doc', '{"kind":"user","id":"bob"}') returning id::text`).Scan(&hiddenDocument); err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, db).Pool
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: "alice", Sees: []string{"PP"}, Open: true}), "PATCH /issues", []ownerrule.Rule{store.OwnerLogsWrites})
	tx, err := requests.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	alice := model.Actor{Kind: "user", ID: "alice"}
	attributed := model.IssuePullRequestAttributionChanged.New(model.Event{IssueKey: new("PP-1")}, alice,
		model.IssuePullRequestAttributionEventPayload{Repo: "acme/widgets", Number: 7, To: new("PP-1"), Source: "branch", Reason: "its branch names PP-1"})
	updatedIssue := func(key string) model.Event {
		return model.Event{IssueKey: &key, Type: "issue.updated", Actor: alice,
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: key}, Changed: []string{"external_links"}}}
	}
	var appended []model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		return NewBroker().OwnerAppends(batch).QueueRun([]model.Event{attributed, attributed, updatedIssue("PP-1")}, func(event model.Event) { appended = append(appended, event) })
	}); err != nil {
		t.Fatalf("append the events of an issue: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if len(appended) != 3 {
		t.Fatalf("%d events were appended, want 3", len(appended))
	}
	payload, ok := appended[2].Payload.(model.IssueEventPayload)
	if !ok || !slices.Equal(payload.UnmetBlockers, []string{"PP-2"}) {
		t.Fatalf("the update names the blockers %#v, want PP-2", appended[2].Payload)
	}

	for _, hidden := range []model.Event{
		updatedIssue("PRIV-1"),
		model.ArtifactRenamed.New(model.Event{ArtifactID: &hiddenDocument}, alice, model.ArtifactRenamedEventPayload{}),
		model.SpecSourceUpdated.New(model.Event{ProjectKey: new("PRIV")}, alice, model.SpecSourceEventPayload{}),
	} {
		refused, err := requests.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewBroker().Append(ctx, refused, hidden); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("an append of %s to an owner that its writer does not see answers %v, want that there is no such row", hidden.Type, err)
		}
		if err := refused.Commit(ctx); err == nil {
			t.Errorf("the transaction of the refused %s commits", hidden.Type)
		}
	}
	var logged int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = 'PRIV-1' or artifact_id = $1 or project_key = 'PRIV'`,
		hiddenDocument).Scan(&logged); err != nil || logged != 0 {
		t.Fatalf("the log holds %d events of what the writer does not see (%v), want none", logged, err)
	}
}
