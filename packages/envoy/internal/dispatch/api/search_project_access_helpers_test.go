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

// everyProjectViewer is the server's viewer, which sees every project.
var everyProjectViewer = *model.ServerViewer

// withoutViewer removes the caller's viewer, the last search statement argument.
func withoutViewer(arguments []any) []any {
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
	accessWrite(t, database, "name "+email+" on "+project+"'s access list", func(tx pgx.Tx, bucket *access.BucketWrite) error {
		_, _, err := access.AddPrincipal(ctx, tx, bucket, deps.Events, project, access.PrincipalPerson, email, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

// accessWrite commits an access write through the access package's transaction and bucket lifecycle.
func accessWrite(t *testing.T, database *store.Store, what string, write func(tx pgx.Tx, bucket *access.BucketWrite) error) {
	t.Helper()
	ctx := context.Background()
	if err := access.WriteWithBucket(ctx, database.Pool.Begin, access.NoBucket(), write); err != nil {
		t.Fatalf("%s: %v", what, err)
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
