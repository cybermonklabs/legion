package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var refsGrammarWritten = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func createRawSpec(t *testing.T, database *store.Store, markdown string) string {
	t.Helper()
	ctx := context.Background()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&id); err != nil {
		t.Fatalf("create the spec: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, created_at, authors)
		values ($1, 1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, id, markdown, refsGrammarWritten); err != nil {
		t.Fatalf("write version 1 of the spec: %v", err)
	}
	return id
}

func settleQuestion(t *testing.T, database *store.Store, artifactID, blockID, question string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into asks (issue_key, author, question, block_id, block_artifact_id, created_at)
		values ('CORE-1', '{"kind":"session","id":"s1"}', $1, $2, $3, $4)
		returning id::text
	`, question, blockID, artifactID, refsGrammarWritten).Scan(&id); err != nil {
		t.Fatalf("settle question block %s: %v", blockID, err)
	}
	return id
}

func createRawComment(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', $1, $2)
		returning id::text
	`, body, refsGrammarWritten).Scan(&id); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	return id
}

func createRawMessage(t *testing.T, database *store.Store, body string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, created_at)
		values ('CORE-1', '{"kind":"session","id":"s1"}', $1, $2)
		returning id::text
	`, body, refsGrammarWritten).Scan(&id); err != nil {
		t.Fatalf("write the message: %v", err)
	}
	return id
}

func assertRef(t *testing.T, database *store.Store, fromKind, fromID, toKind, toID string, writtenAt time.Time) {
	t.Helper()
	for _, ref := range refsFrom(t, database, fromKind, fromID) {
		if ref.ToKind != toKind || ref.ToID != toID {
			continue
		}
		if !ref.CreatedAt.Equal(writtenAt) {
			t.Fatalf("%s %s -> %s %s is dated %v, want the source's own write time %v",
				fromKind, fromID, toKind, toID, ref.CreatedAt, writtenAt)
		}
		return
	}
	t.Fatalf("%s %s has edges %#v, want one to %s %s", fromKind, fromID, refsFrom(t, database, fromKind, fromID), toKind, toID)
}

func reconcileRefsForms(t *testing.T, service *Service) RefsFormsTick {
	t.Helper()
	tick, err := service.reconcileRefsForms(context.Background(), refs.Owed{}, newFormsLiveAhead())
	if err != nil {
		t.Fatalf("forms drain pass: %v", err)
	}
	return tick
}
