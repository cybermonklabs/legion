package events

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryInsertOfAProvenActPlacesItsSession: each event inserted with a session a credential
// proved records that session in the project the event's owner is in (session_projects, the
// trigger events_session_projects_inserted): a session acting as itself, on an issue, on a
// project's document and on the project itself, and the session of a person's act made through
// such a credential. The append of this build places them, and so does a plain insert, as the
// release before writes an event while this one rolls out. A second act there records no second
// pair. A session a request body named (no proven mark, on the actor or on its act) and a message
// to a session, which belongs to no project, record nothing.
//
// Control: drop the trigger, and none of the proven sessions is placed.
func TestEveryInsertOfAProvenActPlacesItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := seedEventOwners(t, database)
	broker := NewBroker()
	proven := func(session string) model.Actor {
		return model.Actor{Kind: "session", ID: session, Proven: true}
	}
	named := func(session string) model.Actor { return model.Actor{Kind: "session", ID: session} }
	forPerson := func(session string, proven bool) model.Actor {
		return model.Actor{Kind: "user", ID: "alice", Proven: true, Act: &model.ActorAct{Session: session, SessionProven: proven}}
	}
	for _, event := range []model.Event{
		{IssueKey: new("PP-1"), Type: "comment.created", Actor: proven("ses_issue"), Payload: map[string]any{}},
		{IssueKey: new("PP-2"), Type: "comment.created", Actor: proven("ses_issue"), Payload: map[string]any{}},
		{ArtifactID: new(artifactID), Type: "comment.created", Actor: proven("ses_document"), Payload: map[string]any{}},
		{ProjectKey: new("PP"), Type: "project.updated", Actor: proven("ses_project"), Payload: map[string]any{}},
		{IssueKey: new("PP-1"), Type: "comment.created", Actor: forPerson("ses_person", true), Payload: map[string]any{}},
		{IssueKey: new("PP-1"), Type: "comment.created", Actor: named("ses_named"), Payload: map[string]any{}},
		{IssueKey: new("PP-1"), Type: "comment.created", Actor: forPerson("ses_named_person", false), Payload: map[string]any{}},
		{
			Type: "message.created", Actor: proven("ses_message"),
			Payload: model.MessageEventPayload{Target: new("session:ses_target")},
		},
	} {
		appendEvent(t, database, broker, event)
	}
	// The release before inserts its events with no word of session_projects: a plain insert of a
	// proven session's act, and of a person's act through one, as its broker does.
	if _, err := database.Pool.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('PP-2', 100, 'comment.created', '{"kind":"session","id":"ses_older","proven":true}', '{}', false),
			('PP-2', 101, 'comment.created', '{"kind":"user","id":"alice","proven":true,"act":{"session":"ses_older_person","session_proven":true}}', '{}', false),
			('PP-2', 102, 'comment.created', '{"kind":"session","id":"ses_older_named"}', '{}', false)
	`); err != nil {
		t.Fatalf("insert the release before's events: %v", err)
	}

	rows, err := database.Pool.Query(ctx, `select session_id || ' ' || project_key from session_projects order by 1 collate "C"`)
	if err != nil {
		t.Fatalf("read session_projects: %v", err)
	}
	pairs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read session_projects: %v", err)
	}
	want := []string{"ses_document PP", "ses_issue PP", "ses_older PP", "ses_older_person PP", "ses_person PP", "ses_project PP"}
	if !slices.Equal(pairs, want) {
		t.Fatalf("after the inserts session_projects holds %v, want %v", pairs, want)
	}
}
