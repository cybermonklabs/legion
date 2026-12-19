package events

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAnEventOnAConversationFileTakesItsSessionKeyBeforeItsRow: a writer that appends an event to a
// conversation file (lockEventOwner, which takes the file's row) and then writes a version of it,
// while the file's session is placed into PRIV on another connection, commits, and so does the
// placement, and the file and the version hold PRIV. The placement waits on the writer's shared
// session key lock, which lockEventOwner took before the row, rather than on the row while the
// version's key trigger waits on its exclusive one.
//
// Control: lockEventOwner made to take no session key lock fails it at the placement's or the
// write's error: the two deadlock, and Postgres aborts one with 40P01.
func TestAnEventOnAConversationFileTakesItsSessionKeyBeforeItsRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	var file string
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice')),
		session as (insert into agent_sessions (id) values ('ses_event'))
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ('ses_event', 'file', 'file', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`).Scan(&file); err != nil {
		t.Fatalf("seed the project, the session and its file: %v", err)
	}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writer: %v", err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	if _, err := NewBroker().Append(ctx, writer, model.Event{
		ArtifactID: &file, Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{},
	}); err != nil {
		t.Fatalf("append an event to the file: %v", err)
	}
	placed := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			placed <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(ctx, `update agent_sessions set project_key = 'PRIV' where id = 'ses_event'`); err != nil {
			placed <- err
			return
		}
		placed <- tx.Commit(ctx)
	}()
	storetest.WaitForLockWaiters(t, writer, 1)
	if _, err := writer.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, 'one', '[]')`, file); err != nil {
		t.Fatalf("the writer's version of the file, beside the placement: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	if err := testwait.Receive(t, "the placement to finish once the writer commits", placed); err != nil {
		t.Fatalf("the placement beside the writer: %v", err)
	}
	want := []string{"PRIV", "", ""}
	for _, read := range []struct{ what, statement string }{
		{"the file", `select coalesce(subject_project, ''), coalesce(owner, ''), coalesce(parties::text, '') from artifacts where id = $1::uuid`},
		{"the version", `select coalesce(project_key, ''), coalesce(owner, ''), coalesce(parties::text, '') from artifact_versions where artifact_id = $1::uuid`},
	} {
		got := make([]string, 3)
		if err := database.Pool.QueryRow(ctx, read.statement, file).Scan(&got[0], &got[1], &got[2]); err != nil {
			t.Fatalf("read %s's keys: %v", read.what, err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s holds the keys %v, want PRIV and no owner", read.what, got)
		}
	}
}
