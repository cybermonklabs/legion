package api

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// conversationSession is the Envoy session the conversation-owned artifact belongs to.
const conversationSession = "session-0123456789abcdef"

// everyProjectViewer is the server's viewer, which sees every project.
var everyProjectViewer = *model.ServerViewer

// withoutViewer removes the caller's viewer, the last argument of a search statement once its
// snippet-origin flag and cut are removed (searchArgumentsWithoutOrigins).
func withoutViewer[T any](arguments []T) []T {
	return slices.Clone(arguments[:len(arguments)-1])
}

// seedMember creates a member and optionally adds them to a project's access list.
func seedMember(t *testing.T, database *store.Store, deps Deps, email, kind, project string) {
	t.Helper()
	seedExec(t, database, "member "+email, `insert into people (email, member_kind) values ($1, $2)
		on conflict (email) do update set member_kind = excluded.member_kind`, email, kind)
	if project == "" {
		return
	}
	ctx := context.Background()
	accessWrite(t, database, "name "+email+" on "+project+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(ctx, tx, deps.Events, project, access.PrincipalPerson, email, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

// accessWrite commits one of the access package's writes in a transaction of its own.
func accessWrite(t *testing.T, database *store.Store, what string, write func(tx pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if err := write(tx); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

// seedConversationFileComment stores a file of the conversation of conversationSession and a
// comment on it holding "zebraquill", and answers the comment's id. No route writes a comment on a
// conversation's file (ARTIFACT_AGENT_OWNED); a row an older binary left is what a search reads, as
// TestArtifactReadsServeARowWithNoProject seeds it.
func seedConversationFileComment(t *testing.T, database *store.Store) string {
	t.Helper()
	var file string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	const fileComment = "00000000-0000-4000-8000-000000000542"
	seedExec(t, database, "a comment on the conversation's file", `
		insert into comments (id, artifact_id, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'Zebraquill wording here.')
	`, fileComment, file)
	return fileComment
}
