package events

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnEventSaysWhetherItsProjectWasPrivateAtItsWrite writes an event of each kind of owner in a
// private and in a public project, turns both projects round and reads what the events say.
func TestAnEventSaysWhetherItsProjectWasPrivateAtItsWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database, broker := storetest.Open(t), NewBroker()
	by := model.Actor{Kind: "user", ID: "alice"}
	type written struct {
		what    string
		id      int64
		private *bool
	}
	var all []written
	write := func(what string, private *bool, event model.Event) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			appended, err := broker.Append(ctx, tx, event)
			all = append(all, written{what, appended.ID, private})
			return err
		}); err != nil {
			t.Fatalf("append the event of %s: %v", what, err)
		}
	}
	for _, project := range []struct {
		key, visibility string
	}{{"PV", model.ProjectPrivate}, {"PB", model.ProjectPublic}} {
		issue, private := project.key+"-1", new(project.visibility == model.ProjectPrivate)
		if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ($1, $1, 'alice', $2)`,
			project.key, project.visibility); err != nil {
			t.Fatalf("seed the project %s: %v", project.key, err)
		}
		if _, err := database.Pool.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
			values ($1, $2, 1, 'Issue', '{"kind":"user","id":"alice"}', 'U')`, issue, project.key); err != nil {
			t.Fatalf("seed the issue %s: %v", issue, err)
		}
		document := func(slug string, issue *string) string {
			var id string
			if err := database.Pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
				values ($1, $2, $3, $3, 'doc', '{"kind":"user","id":"alice"}') returning id::text`, issue, project.key, slug).Scan(&id); err != nil {
				t.Fatalf("seed the document %s of %s: %v", slug, project.key, err)
			}
			return id
		}
		linked, unlinked := document("linked", &issue), document("unlinked", nil)
		for _, event := range []struct {
			owner string
			event model.Event
		}{
			{"an issue", model.Event{IssueKey: &issue, Type: "issue.updated", Payload: model.IssueEventPayload{Issue: model.Issue{Title: "Issue"}}}},
			{"a linked document", model.Event{IssueKey: &issue, Type: "artifact.version", Payload: model.ArtifactVersionEventPayload{ArtifactID: linked}}},
			{"an unlinked document", model.Event{ArtifactID: &unlinked, Type: "artifact.version", Payload: model.ArtifactVersionEventPayload{ArtifactID: unlinked}}},
			{"a project", model.Event{ProjectKey: &project.key, Type: "project.updated", Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Name: project.key}}}},
			{"a plan's record", model.Event{Type: model.PlanRecordedEventType, Payload: model.PlanRecordedEventPayload{
				PlanRecord: model.PlanRecord{ID: "plan-" + issue, Issue: issue, Generation: 1, Source: "default"}, Changed: []string{"issue"}}}},
			{"a step's record", model.Event{Type: model.StepRecordedEventType, Payload: model.StepRecordedEventPayload{
				StepRecord: model.StepRecord{ID: "step-" + issue, Issue: issue, Task: "default", Step: 1, Kind: "step", Role: "tester"}, Changed: []string{"issue"}}}},
		} {
			event.event.Actor = by
			write(fmt.Sprintf("%s in the %s project", event.owner, project.visibility), private, event.event)
		}
	}
	write("no project", nil, model.Event{Type: "priority.updated", Actor: by, Payload: model.PriorityEventPayload{ID: "priority-1", Change: model.PriorityCreated}})

	if _, err := database.Pool.Exec(ctx, `update projects set visibility = case visibility when 'private' then 'public' else 'private' end`); err != nil {
		t.Fatalf("turn the projects round: %v", err)
	}
	say := func(private *bool) string {
		if private == nil {
			return "nothing"
		}
		return fmt.Sprintf("private=%t", *private)
	}
	for _, event := range all {
		var private *bool
		if err := database.Pool.QueryRow(ctx, `select private_at_write from events where id = $1`, event.id).Scan(&private); err != nil {
			t.Fatalf("read the event of %s: %v", event.what, err)
		}
		if say(private) != say(event.private) {
			t.Errorf("the event of %s says %s of its write, want %s", event.what, say(private), say(event.private))
		}
	}
}
