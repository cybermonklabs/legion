package store

import (
	"context"
	"fmt"
	"testing"
)

func TestMeaningVectorEachOwnerAuthorTrigger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, table, trigger, kind, ownerID, ownerKey, authorColumn string
	}{
		{"issue", "issues", "meaning_vectors_issue_changed", "issue", "LABL-1", "key", "created_by"},
		{"document", "artifacts", "meaning_vectors_artifact_changed", "document_block", "11111111-1111-4111-8111-111111111111", "id", "created_by"},
		{"comment", "comments", "meaning_vectors_comment_changed", "comment_block", "22222222-2222-4222-8222-222222222222", "id", "author"},
		{"message", "messages", "meaning_vectors_message_changed", "message_block", "33333333-3333-4333-8333-333333333333", "id", "author"},
		{"ask", "asks", "meaning_vectors_ask_changed", "ask_part", "44444444-4444-4444-8444-444444444444", "id", "author"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.kind {
			case "document_block":
				exec(`insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, tc.ownerID)
			case "comment_block":
				exec(`insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, tc.ownerID)
			case "message_block":
				exec(`insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, tc.ownerID)
			case "ask_part":
				exec(`insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question')`, tc.ownerID)
			}
			window := tc.ownerID
			switch tc.kind {
			case "document_block":
				window += "#b1"
			case "comment_block":
				window = "comment/" + window + "#b1"
			case "message_block":
				window = "message/" + window + "#b1"
			case "ask_part":
				window = "ask/" + window + "#b1"
			}
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
				values ($1, $2, 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())
				on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model, embedded_at = excluded.embedded_at`, tc.kind, window)
			readAuthor := func() string {
				t.Helper()
				var author string
				if err := db.Pool.QueryRow(ctx, `select author_kind from meaning_vectors where kind = $1 and owner_id = $2`, tc.kind, tc.ownerID).Scan(&author); err != nil {
					t.Fatal(err)
				}
				return author
			}
			keyExpr := "$1"
			if tc.ownerKey == "id" {
				keyExpr += "::uuid"
			}
			change := fmt.Sprintf(`update %s set %s = $2::jsonb where %s = %s`, tc.table, tc.authorColumn, tc.ownerKey, keyExpr)
			exec(change, tc.ownerID, `{"kind":"session","id":"s"}`)
			if got := readAuthor(); got != "session" {
				t.Fatalf("updated author = %q, want session", got)
			}
			exec(fmt.Sprintf(`alter table %s disable trigger %s`, tc.table, tc.trigger))
			exec(change, tc.ownerID, `{"kind":"user","id":"alice"}`)
			if got := readAuthor(); got != "session" {
				t.Fatalf("control with trigger disabled: author = %q, want stale session", got)
			}
		})
	}
}
