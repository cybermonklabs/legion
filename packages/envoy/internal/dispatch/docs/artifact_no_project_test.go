package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestDocumentOwnerReadsServeARowWithNoProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	issueDocument := createDocument(t, database, "# Notes\n\nThe plan stands.\n")
	var pgErr *pgconn.PgError
	if _, err := database.Pool.Exec(ctx, `update artifacts set project_key = null where id = $1`, issueDocument); !errors.As(err, &pgErr) || pgErr.ConstraintName != "artifacts_one_owner" {
		t.Fatalf("nulling an issue document's project = %v, want artifacts_one_owner to refuse it", err)
	}
	const session = "session-0123456789abcdef"
	var conversationFile string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'document.md', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, session).Scan(&conversationFile); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	const commentID = "00000000-0000-4000-8000-000000000542"
	anchor, err := json.Marshal(model.Anchor{ArtifactID: conversationFile, MarkID: commentID, Version: 1, Quote: "plan"})
	if err != nil {
		t.Fatalf("encode anchor: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into comments (id, artifact_id, author, body, anchor)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'Anchored comment', $3)
	`, commentID, conversationFile, anchor); err != nil {
		t.Fatalf("insert anchored comment: %v", err)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	owner, open, err := lockArtifactOwner(ctx, tx, conversationFile)
	if err != nil {
		t.Fatalf("lockArtifactOwner: %v", err)
	}
	if owner.Project != "" || owner.IssueKey != nil || !open {
		t.Errorf("lockArtifactOwner = %#v open %t, want no project, no issue, open", owner, open)
	}
	payloads, err := loadAnchorRefreshedCommentPayloads(ctx, tx, []string{commentID})
	if err != nil {
		t.Fatalf("loadAnchorRefreshedCommentPayloads: %v", err)
	}
	payload := payloads[commentID]
	if payload.ProjectKey != "" || payload.ArtifactName != "document.md" || payload.ID != commentID {
		t.Errorf("loadAnchorRefreshedCommentPayloads = project %q name %q comment %q, want no project", payload.ProjectKey, payload.ArtifactName, payload.ID)
	}
}
