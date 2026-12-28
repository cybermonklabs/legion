package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pgparser "github.com/wasilibs/go-pgquery/parser"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var questionMapRevisionTables = []string{
	"question_document_revisions",
	"question_owner_revisions",
	"question_project_revisions",
	"question_version_revisions",
}

var questionMapAccessOnlyTables = []string{
	"project_access",
	"projects",
}

type revQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func docRev(t *testing.T, ctx context.Context, q revQueryer, artifactID string) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_document_revisions where artifact_id = $1::uuid`, artifactID).Scan(&n); err != nil {
		t.Fatalf("read document revision of %s: %v", artifactID, err)
	}
	return n
}

func ownerIssueRev(t *testing.T, ctx context.Context, q revQueryer, issueKey string) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where issue_key = $1`, issueKey).Scan(&n); err != nil {
		t.Fatalf("read issue owner revision of %s: %v", issueKey, err)
	}
	return n
}

func ownerArtifactRev(t *testing.T, ctx context.Context, q revQueryer, artifactID string) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_owner_revisions where artifact_id = $1::uuid`, artifactID).Scan(&n); err != nil {
		t.Fatalf("read artifact owner revision of %s: %v", artifactID, err)
	}
	return n
}

func projectRev(t *testing.T, ctx context.Context, q revQueryer, projectKey string) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_project_revisions where project_key = $1`, projectKey).Scan(&n); err != nil {
		t.Fatalf("read project revision of %s: %v", projectKey, err)
	}
	return n
}

func versionRev(t *testing.T, ctx context.Context, q revQueryer, artifactID string, number int) int64 {
	t.Helper()
	var n int64
	if err := q.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_version_revisions where artifact_id = $1::uuid and number = $2`, artifactID, number).Scan(&n); err != nil {
		t.Fatalf("read version revision of %s#%d: %v", artifactID, number, err)
	}
	return n
}

func execSQL(t *testing.T, ctx context.Context, q revQueryer, what, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

func seedProject(t *testing.T, ctx context.Context, q revQueryer, key string) {
	t.Helper()
	execSQL(t, ctx, q, "insert project "+key, `
		insert into projects (key, name, default_assignee) values ($1, $2, 'alice')
	`, key, key+" project")
}

func seedIssue(t *testing.T, ctx context.Context, q revQueryer, key, project string, number int) {
	t.Helper()
	execSQL(t, ctx, q, "insert issue "+key, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, 'Issue', '{"kind":"user","id":"alice"}', $4)
	`, key, project, number, fmt.Sprintf("U%04d", number))
}

func seedArtifact(t *testing.T, ctx context.Context, q revQueryer, issueKey any, project, slug string, primary bool) (id, refKey string) {
	t.Helper()
	if err := q.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, $3, $3, 'doc', $4, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`, issueKey, project, slug, primary).Scan(&id, &refKey); err != nil {
		t.Fatalf("insert artifact %s: %v", slug, err)
	}
	return id, refKey
}

func seedVersion(t *testing.T, ctx context.Context, q revQueryer, artifactID string, number int, markdown string) string {
	t.Helper()
	var id string
	if err := q.QueryRow(ctx, `
		insert into artifact_versions (artifact_id, number, markdown) values ($1::uuid, $2, $3)
		returning id::text
	`, artifactID, number, markdown).Scan(&id); err != nil {
		t.Fatalf("insert version %s#%d: %v", artifactID, number, err)
	}
	return id
}

func seedDocumentBlock(t *testing.T, ctx context.Context, q revQueryer, artifactID, blockID, blockType string, nodeKind, nodeAddress any) {
	t.Helper()
	if nodeKind != nil && nodeAddress != nil {
		execSQL(t, ctx, q, "insert the block node "+blockID, `
			insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
			values ($1, $2, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0)
			on conflict (kind, id) do nothing
		`, nodeKind, nodeAddress)
	}
	execSQL(t, ctx, q, "insert document_blocks "+blockID, `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1::uuid, $2, $3, $4, 'sha', 'excerpt', 1, now(), $5, $6)
	`, artifactID, blockID, artifactID+"/"+blockID, blockType, nodeKind, nodeAddress)
}

func seedGraphNode(t *testing.T, ctx context.Context, q revQueryer, kind, id, visibility, madeBy string) {
	t.Helper()
	execSQL(t, ctx, q, "insert graph_nodes "+kind+"/"+id, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ($1, $2, $1, $3, 'live', now(), $4::jsonb, 0)
	`, kind, id, visibility, madeBy)
}

func seedCopiedFromTuple(t *testing.T, ctx context.Context, q revQueryer, fromKind, fromID, toKind, toID string, asserted bool) {
	t.Helper()
	execSQL(t, ctx, q, "insert graph_tuples copied_from", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ($1, $2, 'copied_from', $3, $4, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, $5)
	`, fromKind, fromID, toKind, toID, asserted)
}

type watchedKey struct {
	kind       string
	id         string
	versionNum int
	label      string
}

func (k watchedKey) read(t *testing.T, ctx context.Context, q revQueryer) int64 {
	t.Helper()
	switch k.kind {
	case "doc":
		return docRev(t, ctx, q, k.id)
	case "owner_issue":
		return ownerIssueRev(t, ctx, q, k.id)
	case "owner_artifact":
		return ownerArtifactRev(t, ctx, q, k.id)
	case "project":
		return projectRev(t, ctx, q, k.id)
	case "version":
		return versionRev(t, ctx, q, k.id, k.versionNum)
	default:
		t.Fatalf("unknown watchedKey kind %q", k.kind)
		return 0
	}
}

func docKey(label, id string) watchedKey { return watchedKey{kind: "doc", id: id, label: label} }
func ownerIssueKey(label, key string) watchedKey {
	return watchedKey{kind: "owner_issue", id: key, label: label}
}
func ownerArtifactKey(label, id string) watchedKey {
	return watchedKey{kind: "owner_artifact", id: id, label: label}
}
func projectKey(label, key string) watchedKey {
	return watchedKey{kind: "project", id: key, label: label}
}
func versionKey(label, id string, n int) watchedKey {
	return watchedKey{kind: "version", id: id, versionNum: n, label: label}
}

func assertDelta(t *testing.T, ctx context.Context, pool revQueryer, rise, stay []watchedKey, fn func()) {
	t.Helper()
	beforeRise := make([]int64, len(rise))
	for i, k := range rise {
		beforeRise[i] = k.read(t, ctx, pool)
	}
	beforeStay := make([]int64, len(stay))
	for i, k := range stay {
		beforeStay[i] = k.read(t, ctx, pool)
	}
	fn()
	for i, k := range rise {
		after := k.read(t, ctx, pool)
		if after != beforeRise[i]+1 {
			t.Errorf("key %s (%s): revision = %d, want %d (+1)", k.label, k.kind, after, beforeRise[i]+1)
		}
	}
	for i, k := range stay {
		after := k.read(t, ctx, pool)
		if after != beforeStay[i] {
			t.Errorf("key %s (%s): revision = %d, want unchanged %d", k.label, k.kind, after, beforeStay[i])
		}
	}
}

func TestEveryWriteOfAQuestionMapInputMovesItsKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "ACME")
	seedProject(t, ctx, pool, "OTHER")
	seedIssue(t, ctx, pool, "ACME-1", "ACME", 1)
	seedIssue(t, ctx, pool, "ACME-2", "ACME", 2)
	seedIssue(t, ctx, pool, "OTHER-1", "OTHER", 1)

	unrelDoc, _ := seedArtifact(t, ctx, pool, "OTHER-1", "OTHER", "spec", true)
	unrelated := []watchedKey{
		docKey("unrelated doc", unrelDoc),
		ownerIssueKey("unrelated owner", "OTHER-1"),
		projectKey("unrelated project", "OTHER"),
	}

	spec1, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "spec", true)
	doc1A, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "doc1a", false)
	doc1B, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "doc1b", false)
	doc1C, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "doc1c", false)
	seedArtifact(t, ctx, pool, "ACME-2", "ACME", "spec", true)
	doc2A, _ := seedArtifact(t, ctx, pool, "ACME-2", "ACME", "doc2a", false)

	t.Run("asks: move between two blocks of documents of one issue", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Q?', $1::uuid, 'b1') returning id::text
		`, doc1A).Scan(&askID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), docKey("doc1B", doc1B)},
			append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), docKey("doc1C", doc1C)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "move ask doc1A->doc1B", `
					update asks set block_artifact_id = $1::uuid, block_id = 'b2' where id = $2::uuid
				`, doc1B, askID)
			})
	})

	t.Run("asks: move to a document of another issue", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Q?', $1::uuid, 'b_other1') returning id::text
		`, doc1A).Scan(&askID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), docKey("doc2A", doc2A)},
			append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), ownerIssueKey("ACME-2", "ACME-2")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "move ask across issues", `
					update asks set issue_key = 'ACME-2', block_artifact_id = $1::uuid, block_id = 'b_other2' where id = $2::uuid
				`, doc2A, askID)
			})
	})

	t.Run("asks: documentless ask given a block, and the reverse", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Docless?') returning id::text
		`).Scan(&askID); err != nil {
			t.Fatalf("insert docless ask: %v", err)
		}
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), ownerIssueKey("ACME-1", "ACME-1")},
			append([]watchedKey{docKey("spec1", spec1)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "give docless ask a block", `
					update asks set block_artifact_id = $1::uuid, block_id = 'b_from_docless' where id = $2::uuid
				`, doc1A, askID)
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), ownerIssueKey("ACME-1", "ACME-1")},
			append([]watchedKey{docKey("spec1", spec1)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "remove block from ask", `
					update asks set block_artifact_id = null, block_id = null where id = $1::uuid
				`, askID)
			})
	})

	t.Run("asks: answer and reword of a documentless ask move no key", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Docless Q?') returning id::text
		`).Scan(&askID); err != nil {
			t.Fatalf("insert docless ask: %v", err)
		}
		stay := append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), docKey("spec1", spec1)}, unrelated...)
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "answer docless ask", `
				update asks set state = 'answered', answer = '{"selected":[],"note":"yes"}'::jsonb where id = $1::uuid
			`, askID)
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "reword docless ask", `
				update asks set question = 'Docless Q reworded?' where id = $1::uuid
			`, askID)
		})
	})

	t.Run("asks: question and state written on a document ask", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Q?', $1::uuid, 'b_qs') returning id::text
		`, doc1A).Scan(&askID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		stay := append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), docKey("doc1B", doc1B)}, unrelated...)
		assertDelta(t, ctx, pool, []watchedKey{docKey("doc1A", doc1A)}, stay, func() {
			execSQL(t, ctx, pool, "reword ask", `update asks set question = 'Q2?' where id = $1::uuid`, askID)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("doc1A", doc1A)}, stay, func() {
			execSQL(t, ctx, pool, "answer ask", `
				update asks set state = 'answered', answer = '{"selected":[],"note":"ok"}'::jsonb where id = $1::uuid
			`, askID)
		})
	})

	t.Run("asks: block ask with non-UUID and JSON number anchor artifact_id answered", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			blockID string
			rawJSON string
		}{
			{"not-a-uuid", "b_nonuuid", `"not-a-uuid"`},
			{"json number 5", "b_num5", `5`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var askID string
				if err := pool.QueryRow(ctx, `
					insert into asks (issue_key, author, question, block_artifact_id, block_id, anchor)
					values ('ACME-1', '{"kind":"user","id":"alice"}', 'Weird anchor?', $1::uuid, $2,
					        jsonb_build_object('artifact_id', $3::jsonb, 'mark_id', 'm1'))
					returning id::text
				`, doc1A, tc.blockID, tc.rawJSON).Scan(&askID); err != nil {
					t.Fatalf("insert ask with %s anchor: %v", tc.name, err)
				}
				assertDelta(t, ctx, pool,
					[]watchedKey{docKey("doc1A", doc1A)},
					append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
					func() {
						execSQL(t, ctx, pool, "answer ask with "+tc.name, `
							update asks
							set state = 'answered',
							    answer = '{"selected":[],"note":"answered"}'::jsonb,
							    resolution = null
							where id = $1::uuid and state = 'open'
						`, askID)
					})
			})
		}
	})

	t.Run("asks: insert and delete", func(t *testing.T) {
		var askID string
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), docKey("doc1B", doc1B)},
			append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				if err := pool.QueryRow(ctx, `
					insert into asks (issue_key, author, question, block_artifact_id, block_id, anchor)
					values ('ACME-1', '{"kind":"user","id":"alice"}', 'Insert?', $1::uuid, 'b_insdel',
					        jsonb_build_object('artifact_id', $2::text, 'mark_id', 'm1'))
					returning id::text
				`, doc1A, doc1B).Scan(&askID); err != nil {
					t.Fatalf("insert ask: %v", err)
				}
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), docKey("doc1B", doc1B), ownerIssueKey("ACME-1", "ACME-1")},
			unrelated,
			func() {
				execSQL(t, ctx, pool, "delete ask", `delete from asks where id = $1::uuid`, askID)
			})
	})

	t.Run("asks: update outside WHEN moves nothing", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Q?', $1::uuid, 'b_when') returning id::text
		`, doc1A).Scan(&askID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		assertDelta(t, ctx, pool, nil,
			append([]watchedKey{docKey("doc1A", doc1A), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "update asked_of and urgency", `
					update asks set asked_of = 'bob', urgency = 'high' where id = $1::uuid
				`, askID)
			})
	})

	t.Run("graph_nodes: ask node reserved for its author", func(t *testing.T) {
		var askID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Private?', $1::uuid, 'b_priv') returning id::text
		`, doc1A).Scan(&askID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		seedGraphNode(t, ctx, pool, graphstore.KindAsk, askID, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1A", doc1A), ownerIssueKey("ACME-1", "ACME-1")},
			unrelated,
			func() {
				execSQL(t, ctx, pool, "reserve ask node for author", `
					update graph_nodes set visibility = 'author' where kind = 'ask' and id = $1
				`, askID)
			})
	})

	t.Run("graph_nodes: document node reserved for its author, changed while reserved, and removed", func(t *testing.T) {
		docPriv, docPrivRef := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "privdoc", false)
		docInsert, docInsertRef := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "privdoc-insert", false)
		stay := append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated...)
		assertDelta(t, ctx, pool, nil, append([]watchedKey{docKey("privdoc", docPriv)}, stay...), func() {
			seedGraphNode(t, ctx, pool, graphstore.KindArtifact, docPrivRef, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("privdoc-insert", docInsert)}, stay, func() {
			seedGraphNode(t, ctx, pool, graphstore.KindArtifact, docInsertRef, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("privdoc", docPriv)}, stay, func() {
			execSQL(t, ctx, pool, "reserve the document node for its author", `
				update graph_nodes set visibility = 'author' where kind = 'artifact' and id = $1
			`, docPrivRef)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("privdoc", docPriv)}, stay, func() {
			execSQL(t, ctx, pool, "change made_by while reserved", `
				update graph_nodes set made_by = '{"kind":"user","id":"bob"}'::jsonb where kind = 'artifact' and id = $1
			`, docPrivRef)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("privdoc", docPriv)}, stay, func() {
			execSQL(t, ctx, pool, "delete the reserved document node", `
				delete from graph_nodes where kind = 'artifact' and id = $1
			`, docPrivRef)
		})
	})

	t.Run("graph_nodes: comment and message nodes reserved for author, and delete of author node", func(t *testing.T) {
		var commentID, msgID string
		if err := pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ('ACME-1', '{"kind":"user","id":"alice"}', 'hi') returning id::text
		`).Scan(&commentID); err != nil {
			t.Fatalf("insert comment: %v", err)
		}
		if err := pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body) values ('ACME-1', '{"kind":"user","id":"alice"}', 'hi') returning id::text
		`).Scan(&msgID); err != nil {
			t.Fatalf("insert message: %v", err)
		}
		assertDelta(t, ctx, pool, []watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated, func() {
			seedGraphNode(t, ctx, pool, graphstore.KindComment, commentID, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		})
		assertDelta(t, ctx, pool, []watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated, func() {
			execSQL(t, ctx, pool, "delete author comment node", `delete from graph_nodes where kind = 'comment' and id = $1`, commentID)
		})
		assertDelta(t, ctx, pool, []watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated, func() {
			seedGraphNode(t, ctx, pool, graphstore.KindMessage, msgID, graphstore.VisibilityAuthor, `{"kind":"user","id":"alice"}`)
		})
	})

	t.Run("graph_nodes: made_by change on non-author node moves nothing", func(t *testing.T) {
		docPub, docPubRef := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "pubdoc", false)
		seedGraphNode(t, ctx, pool, graphstore.KindArtifact, docPubRef, graphstore.VisibilityProject, `{"kind":"user","id":"alice"}`)
		assertDelta(t, ctx, pool, nil,
			append([]watchedKey{docKey("pubdoc", docPub), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "change made_by on project-visible node", `
					update graph_nodes set made_by = '{"kind":"user","id":"bob"}'::jsonb
					where kind = 'artifact' and id = $1
				`, docPubRef)
			})
	})

	t.Run("graph_tuples: copied_from asserted and retracted within an issue", func(t *testing.T) {
		var srcAskID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Source?', $1::uuid, 'src_b1') returning id::text
		`, doc1A).Scan(&srcAskID); err != nil {
			t.Fatalf("insert source ask: %v", err)
		}
		blockAddr := "ACME-1/doc1b#copy1"
		seedDocumentBlock(t, ctx, pool, doc1B, "copy1", "ask", "block", blockAddr)
		stay := append([]watchedKey{docKey("doc1A", doc1A), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...)
		assertDelta(t, ctx, pool, []watchedKey{docKey("doc1B", doc1B)}, stay, func() {
			seedCopiedFromTuple(t, ctx, pool, "block", blockAddr, graphstore.KindAsk, srcAskID, true)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("doc1B", doc1B)}, stay, func() {
			seedCopiedFromTuple(t, ctx, pool, "block", blockAddr, graphstore.KindAsk, srcAskID, false)
		})
	})

	t.Run("graph_tuples: copied_from between two unlinked project documents", func(t *testing.T) {
		projDocA, _ := seedArtifact(t, ctx, pool, nil, "ACME", "proj-doc-a", false)
		projDocB, _ := seedArtifact(t, ctx, pool, nil, "ACME", "proj-doc-b", false)
		var projAskID string
		if err := pool.QueryRow(ctx, `
			insert into asks (artifact_id, author, question, block_artifact_id, block_id)
			values ($1::uuid, '{"kind":"user","id":"alice"}', 'Proj source?', $1::uuid, 'pq1') returning id::text
		`, projDocA).Scan(&projAskID); err != nil {
			t.Fatalf("insert project ask: %v", err)
		}
		blockAddr := "ACME/proj-doc-b#pcopy1"
		seedDocumentBlock(t, ctx, pool, projDocB, "pcopy1", "ask", "block", blockAddr)
		stay := append([]watchedKey{
			docKey("projDocA", projDocA),
			ownerArtifactKey("owner projDocA", projDocA),
			ownerArtifactKey("owner projDocB", projDocB),
		}, unrelated...)
		assertDelta(t, ctx, pool, []watchedKey{docKey("projDocB", projDocB)}, stay, func() {
			seedCopiedFromTuple(t, ctx, pool, "block", blockAddr, graphstore.KindAsk, projAskID, true)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("projDocB", projDocB)}, stay, func() {
			seedCopiedFromTuple(t, ctx, pool, "block", blockAddr, graphstore.KindAsk, projAskID, false)
		})
	})

	t.Run("graph_tuples: copying document renamed then tuple retracted at stored block address", func(t *testing.T) {
		renDoc, renRef := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "ren-before", false)
		var srcAskID string
		if err := pool.QueryRow(ctx, `
			insert into asks (issue_key, author, question, block_artifact_id, block_id)
			values ('ACME-1', '{"kind":"user","id":"alice"}', 'Src?', $1::uuid, 'src_ren') returning id::text
		`, doc1A).Scan(&srcAskID); err != nil {
			t.Fatalf("insert ask: %v", err)
		}
		storedAddr := renRef + "#c_ren"
		seedDocumentBlock(t, ctx, pool, renDoc, "c_ren", "ask", "block", storedAddr)
		seedCopiedFromTuple(t, ctx, pool, "block", storedAddr, graphstore.KindAsk, srcAskID, true)
		execSQL(t, ctx, pool, "raw rename document", `update artifacts set slug = 'ren-after' where id = $1::uuid`, renDoc)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("renDoc", renDoc)},
			append([]watchedKey{docKey("doc1A", doc1A), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				seedCopiedFromTuple(t, ctx, pool, "block", storedAddr, graphstore.KindAsk, srcAskID, false)
			})
	})

	t.Run("graph_tuples: tuple from a block of no document, and tuples outside the WHEN, move nothing", func(t *testing.T) {
		stay := append([]watchedKey{docKey("doc1A", doc1A), docKey("doc1B", doc1B), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...)
		assertDelta(t, ctx, pool, nil, stay, func() {
			seedCopiedFromTuple(t, ctx, pool, "block", "ACME-1/no-such-doc#b99", graphstore.KindAsk, uuid.NewString(), true)
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "insert non-copied_from tuple", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				values ('block', 'ACME-1/doc1b#copy1', 'mentions', 'ask', $1, now(), '{"kind":"user","id":"alice"}'::jsonb, 0, true)
			`, uuid.NewString())
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			seedCopiedFromTuple(t, ctx, pool, "block", "ACME-1/doc1b#copy1", graphstore.KindArtifact, "ACME-1/doc1a", true)
		})
	})

	t.Run("document_blocks: copy block block_id changed, non-ask type with address insert/delete, no-address and type/parent updates", func(t *testing.T) {
		addr := "ACME-1/doc1c#blk1"
		seedDocumentBlock(t, ctx, pool, doc1C, "blk1", "ask", "block", addr)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("doc1C", doc1C)},
			append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "change block_id", `
					update document_blocks set block_id = 'blk1_renamed' where artifact_id = $1::uuid and block_id = 'blk1'
				`, doc1C)
			})
		assertDelta(t, ctx, pool, []watchedKey{docKey("doc1C", doc1C)}, unrelated, func() {
			seedDocumentBlock(t, ctx, pool, doc1C, "para_addr", "paragraph", "block", "ACME-1/doc1c#para_addr")
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("doc1C", doc1C)}, unrelated, func() {
			execSQL(t, ctx, pool, "delete paragraph block with address", `
				delete from document_blocks where artifact_id = $1::uuid and block_id = 'para_addr'
			`, doc1C)
		})
		stay := append([]watchedKey{docKey("doc1C", doc1C), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...)
		assertDelta(t, ctx, pool, nil, stay, func() {
			seedDocumentBlock(t, ctx, pool, doc1C, "noaddr", "paragraph", nil, nil)
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "update type and parent_block_id on no-address block", `
				update document_blocks set type = 'heading', parent_block_id = 'blk1_renamed'
				where artifact_id = $1::uuid and block_id = 'noaddr'
			`, doc1C)
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "update type and parent_block_id on addressed block", `
				update document_blocks set type = 'paragraph', parent_block_id = 'noaddr'
				where artifact_id = $1::uuid and block_id = 'blk1_renamed'
			`, doc1C)
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "delete no-address block", `
				delete from document_blocks where artifact_id = $1::uuid and block_id = 'noaddr'
			`, doc1C)
		})
	})

	t.Run("artifacts: primary spec insert, swap, move primary, move non-primary, slug rename, removal", func(t *testing.T) {
		seedIssue(t, ctx, pool, "ACME-3", "ACME", 3)
		seedIssue(t, ctx, pool, "ACME-4", "ACME", 4)
		var spec3, spec4 string
		assertDelta(t, ctx, pool,
			[]watchedKey{ownerIssueKey("ACME-3", "ACME-3")},
			unrelated,
			func() {
				spec3, _ = seedArtifact(t, ctx, pool, "ACME-3", "ACME", "spec", true)
			})
		spec4, _ = seedArtifact(t, ctx, pool, "ACME-4", "ACME", "spec", true)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("spec3", spec3), docKey("spec4", spec4), ownerIssueKey("ACME-3", "ACME-3"), ownerIssueKey("ACME-4", "ACME-4")},
			unrelated,
			func() {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin swap: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				execSQL(t, ctx, tx, "unmark primary", `update artifacts set is_primary = false where id in ($1::uuid, $2::uuid)`, spec3, spec4)
				execSQL(t, ctx, tx, "move spec3 to ACME-4", `update artifacts set issue_key = 'ACME-4', slug = 'spec-swapped-4', is_primary = true where id = $1::uuid`, spec3)
				execSQL(t, ctx, tx, "move spec4 to ACME-3", `update artifacts set issue_key = 'ACME-3', slug = 'spec-swapped-3', is_primary = true where id = $1::uuid`, spec4)
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit swap: %v", err)
				}
			})
		seedIssue(t, ctx, pool, "ACME-5", "ACME", 5)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("spec4", spec4), ownerIssueKey("ACME-3", "ACME-3"), ownerIssueKey("ACME-5", "ACME-5")},
			unrelated,
			func() {
				execSQL(t, ctx, pool, "move primary spec4 ACME-3->ACME-5", `
					update artifacts set issue_key = 'ACME-5', slug = 'spec-5' where id = $1::uuid
				`, spec4)
			})
		nonPrim, _ := seedArtifact(t, ctx, pool, "ACME-3", "ACME", "notes-3", false)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("nonPrim", nonPrim)},
			append([]watchedKey{ownerIssueKey("ACME-3", "ACME-3"), ownerIssueKey("ACME-5", "ACME-5")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "move non-primary doc", `
					update artifacts set issue_key = 'ACME-5', slug = 'notes-5' where id = $1::uuid
				`, nonPrim)
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("nonPrim", nonPrim)},
			append([]watchedKey{ownerIssueKey("ACME-5", "ACME-5")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "rename slug", `update artifacts set slug = 'notes-5-renamed' where id = $1::uuid`, nonPrim)
			})
		untouched, _ := seedArtifact(t, ctx, pool, "ACME-5", "ACME", "untouched", false)
		seedVersion(t, ctx, pool, untouched, 1, "")
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("untouched", untouched)},
			append([]watchedKey{ownerIssueKey("ACME-5", "ACME-5")}, unrelated...),
			func() {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin removal: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				execSQL(t, ctx, tx, "delete versions", `delete from artifact_versions where artifact_id = $1::uuid`, untouched)
				execSQL(t, ctx, tx, "delete artifact", `delete from artifacts where id = $1::uuid`, untouched)
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit removal: %v", err)
				}
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("spec4", spec4), ownerIssueKey("ACME-5", "ACME-5")},
			unrelated,
			func() {
				execSQL(t, ctx, pool, "delete primary spec", `delete from artifacts where id = $1::uuid`, spec4)
			})
	})

	t.Run("artifact_deletions: mark inserted, cleared, set again and moved, count and no-op updates, row deleted", func(t *testing.T) {
		delDoc, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "deleted-doc", false)
		movedTo, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "deleted-doc-moved", false)
		stay := append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), docKey("doc1A", doc1A)}, unrelated...)
		assertDelta(t, ctx, pool, []watchedKey{docKey("delDoc", delDoc)}, append([]watchedKey{docKey("movedTo", movedTo)}, stay...), func() {
			execSQL(t, ctx, pool, "mark the document deleted", `
				insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
				values ($1::uuid, now(), '{"kind":"user","id":"alice"}'::jsonb, 1)
			`, delDoc)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("delDoc", delDoc)}, append([]watchedKey{docKey("movedTo", movedTo)}, stay...), func() {
			execSQL(t, ctx, pool, "clear the mark", `
				update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid
			`, delDoc)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("delDoc", delDoc)}, append([]watchedKey{docKey("movedTo", movedTo)}, stay...), func() {
			execSQL(t, ctx, pool, "mark the document deleted again", `
				insert into artifact_deletions as d (artifact_id, deleted_at, deleted_by, delete_count)
				values ($1::uuid, now(), '{"kind":"user","id":"bob"}'::jsonb, 1)
				on conflict (artifact_id) do update
					set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by, delete_count = d.delete_count + 1
			`, delDoc)
		})
		noMove := append([]watchedKey{docKey("delDoc", delDoc), docKey("movedTo", movedTo)}, stay...)
		assertDelta(t, ctx, pool, nil, noMove, func() {
			execSQL(t, ctx, pool, "update delete_count alone", `
				update artifact_deletions set delete_count = delete_count + 1 where artifact_id = $1::uuid
			`, delDoc)
		})
		assertDelta(t, ctx, pool, nil, noMove, func() {
			execSQL(t, ctx, pool, "write the mark as it stands", `
				update artifact_deletions set deleted_at = deleted_at, deleted_by = deleted_by where artifact_id = $1::uuid
			`, delDoc)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("delDoc", delDoc), docKey("movedTo", movedTo)}, stay, func() {
			execSQL(t, ctx, pool, "move the row to another document", `
				update artifact_deletions set artifact_id = $1::uuid where artifact_id = $2::uuid
			`, movedTo, delDoc)
		})
		assertDelta(t, ctx, pool, []watchedKey{docKey("movedTo", movedTo)}, append([]watchedKey{docKey("delDoc", delDoc)}, stay...), func() {
			execSQL(t, ctx, pool, "delete the row", `delete from artifact_deletions where artifact_id = $1::uuid`, movedTo)
		})
	})

	t.Run("artifact_versions: insert, delete, renumber, swap, move across docs, markdown rewrite, summary-only update", func(t *testing.T) {
		vDocA, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "vdoc-a", false)
		vDocB, _ := seedArtifact(t, ctx, pool, "ACME-1", "ACME", "vdoc-b", false)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#1", vDocA, 1)},
			append([]watchedKey{versionKey("vDocA#2", vDocA, 2), ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				seedVersion(t, ctx, pool, vDocA, 1, "one")
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#2", vDocA, 2)},
			append([]watchedKey{versionKey("vDocA#1", vDocA, 1)}, unrelated...),
			func() {
				seedVersion(t, ctx, pool, vDocA, 2, "two")
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#1", vDocA, 1)},
			append([]watchedKey{versionKey("vDocA#2", vDocA, 2)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "rewrite markdown at v1", `
					update artifact_versions set markdown = 'one revised' where artifact_id = $1::uuid and number = 1
				`, vDocA)
			})
		assertDelta(t, ctx, pool, nil,
			append([]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#1", vDocA, 1), versionKey("vDocA#2", vDocA, 2)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "update summary only", `
					update artifact_versions set summary = 'metadata only' where artifact_id = $1::uuid and number = 1
				`, vDocA)
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#2", vDocA, 2), versionKey("vDocA#99", vDocA, 99)},
			append([]watchedKey{versionKey("vDocA#1", vDocA, 1)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "renumber 2->99", `
					update artifact_versions set number = 99 where artifact_id = $1::uuid and number = 2
				`, vDocA)
			})
		execSQL(t, ctx, pool, "renumber 99->2", `update artifact_versions set number = 2 where artifact_id = $1::uuid and number = 99`, vDocA)
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#1", vDocA, 1), versionKey("vDocA#2", vDocA, 2), versionKey("vDocA#100", vDocA, 100)},
			unrelated,
			func() {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin version swap: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				execSQL(t, ctx, tx, "1->100", `update artifact_versions set number = 100 where artifact_id = $1::uuid and number = 1`, vDocA)
				execSQL(t, ctx, tx, "2->1", `update artifact_versions set number = 1 where artifact_id = $1::uuid and number = 2`, vDocA)
				execSQL(t, ctx, tx, "100->2", `update artifact_versions set number = 2 where artifact_id = $1::uuid and number = 100`, vDocA)
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit version swap: %v", err)
				}
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), docKey("vDocB", vDocB), versionKey("vDocA#2", vDocA, 2), versionKey("vDocB#1", vDocB, 1)},
			append([]watchedKey{versionKey("vDocA#1", vDocA, 1)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "move version across documents", `
					update artifact_versions set artifact_id = $1::uuid, number = 1 where artifact_id = $2::uuid and number = 2
				`, vDocB, vDocA)
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{docKey("vDocA", vDocA), versionKey("vDocA#1", vDocA, 1)},
			append([]watchedKey{versionKey("vDocB#1", vDocB, 1)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "delete version 1", `delete from artifact_versions where artifact_id = $1::uuid and number = 1`, vDocA)
			})
	})

	t.Run("comments: insert and delete-mark move nothing; reply_to change and delete move owner", func(t *testing.T) {
		var c1, c2 string
		stay := append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), docKey("spec1", spec1)}, unrelated...)
		assertDelta(t, ctx, pool, nil, stay, func() {
			if err := pool.QueryRow(ctx, `
				insert into comments (issue_key, author, body) values ('ACME-1', '{"kind":"user","id":"alice"}', 'root') returning id::text
			`).Scan(&c1); err != nil {
				t.Fatalf("insert c1: %v", err)
			}
			if err := pool.QueryRow(ctx, `
				insert into comments (issue_key, author, body) values ('ACME-1', '{"kind":"user","id":"alice"}', 'child') returning id::text
			`).Scan(&c2); err != nil {
				t.Fatalf("insert c2: %v", err)
			}
		})
		assertDelta(t, ctx, pool, nil, stay, func() {
			execSQL(t, ctx, pool, "delete mark comment", `
				update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid
			`, c2)
		})
		assertDelta(t, ctx, pool, []watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated, func() {
			execSQL(t, ctx, pool, "change reply_to", `update comments set reply_to = $1::uuid where id = $2::uuid`, c1, c2)
		})
		assertDelta(t, ctx, pool, []watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated, func() {
			execSQL(t, ctx, pool, "delete comment", `delete from comments where id = $1::uuid`, c2)
		})
	})

	t.Run("messages: delete-mark moves nothing; move between issues moves both owners; delete moves owner", func(t *testing.T) {
		var mID string
		if err := pool.QueryRow(ctx, `
			insert into messages (issue_key, author, body) values ('ACME-1', '{"kind":"user","id":"alice"}', 'hello') returning id::text
		`).Scan(&mID); err != nil {
			t.Fatalf("insert message: %v", err)
		}
		assertDelta(t, ctx, pool, nil,
			append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), docKey("spec1", spec1)}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "delete mark message", `
					update messages set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1::uuid
				`, mID)
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{ownerIssueKey("ACME-1", "ACME-1"), ownerIssueKey("ACME-2", "ACME-2")},
			unrelated,
			func() {
				execSQL(t, ctx, pool, "move message ACME-1->ACME-2", `update messages set issue_key = 'ACME-2' where id = $1::uuid`, mID)
			})
		assertDelta(t, ctx, pool,
			[]watchedKey{ownerIssueKey("ACME-2", "ACME-2")},
			append([]watchedKey{ownerIssueKey("ACME-1", "ACME-1")}, unrelated...),
			func() {
				execSQL(t, ctx, pool, "delete message", `delete from messages where id = $1::uuid`, mID)
			})
	})

	t.Run("projects and project_access: visibility/owner/access writes move project; name and added_at alone move nothing", func(t *testing.T) {
		assertDelta(t, ctx, pool, []watchedKey{projectKey("ACME", "ACME")}, unrelated, func() {
			execSQL(t, ctx, pool, "change project visibility", `update projects set visibility = 'private' where key = 'ACME'`)
		})
		assertDelta(t, ctx, pool, nil, append([]watchedKey{projectKey("ACME", "ACME")}, unrelated...), func() {
			execSQL(t, ctx, pool, "change project name", `update projects set name = 'ACME Renamed' where key = 'ACME'`)
		})
		assertDelta(t, ctx, pool, []watchedKey{projectKey("ACME", "ACME")}, unrelated, func() {
			execSQL(t, ctx, pool, "add project_access", `
				insert into project_access (project_key, principal_kind, principal, added_by)
				values ('ACME', 'person', 'bob', '{"kind":"user","id":"alice"}'::jsonb)
			`)
		})
		assertDelta(t, ctx, pool, nil, append([]watchedKey{projectKey("ACME", "ACME")}, unrelated...), func() {
			execSQL(t, ctx, pool, "update project_access added_at alone", `
				update project_access set added_at = added_at + interval '1 minute'
				where project_key = 'ACME' and principal_kind = 'person' and principal = 'bob'
			`)
		})
		assertDelta(t, ctx, pool, []watchedKey{projectKey("ACME", "ACME")}, unrelated, func() {
			execSQL(t, ctx, pool, "update project_access principal", `
				update project_access set principal = 'carol'
				where project_key = 'ACME' and principal_kind = 'person' and principal = 'bob'
			`)
		})
		assertDelta(t, ctx, pool, []watchedKey{projectKey("ACME", "ACME")}, unrelated, func() {
			execSQL(t, ctx, pool, "delete project_access", `
				delete from project_access where project_key = 'ACME' and principal_kind = 'person' and principal = 'carol'
			`)
		})
	})
}

// fixedCaseArm is the one arm that a CASE over a constant can answer. The visibility test of a node names the source
// table of every kind, and a read of one kind reaches the table of that kind alone.
func fixedCaseArm(held map[string]any) (arm any, fixed bool) {
	constant := func(node any) (string, bool) {
		wrapped, _ := node.(map[string]any)
		held, _ := wrapped["A_Const"].(map[string]any)
		text, _ := held["sval"].(map[string]any)
		value, ok := text["sval"].(string)
		return value, ok
	}
	asked, ok := constant(held["arg"])
	if !ok {
		return nil, false
	}
	arms, _ := held["args"].([]any)
	for _, each := range arms {
		wrapped, _ := each.(map[string]any)
		when, _ := wrapped["CaseWhen"].(map[string]any)
		value, ok := constant(when["expr"])
		if !ok {
			return nil, false
		}
		if value == asked {
			return when["result"], true
		}
	}
	return held["defresult"], true
}

func sqlTables(t *testing.T, sql string) []string {
	t.Helper()
	raw, err := pgparser.ParseToJSON(sql)
	if err != nil {
		t.Fatalf("parse SQL %q: %v", sql, err)
	}
	var root any
	if err := json.Unmarshal([]byte(raw), &root); err != nil {
		t.Fatalf("unmarshal parse tree: %v", err)
	}
	ctes := map[string]bool{}
	rels := map[string]bool{}
	var walk func(any)
	walk = func(node any) {
		switch v := node.(type) {
		case map[string]any:
			if held, ok := v["CaseExpr"].(map[string]any); ok {
				if arm, fixed := fixedCaseArm(held); fixed {
					walk(arm)
					return
				}
			}
			if name, ok := v["ctename"].(string); ok && name != "" {
				ctes[strings.ToLower(name)] = true
			}
			if rel, ok := v["relname"].(string); ok && rel != "" {
				rels[strings.ToLower(rel)] = true
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(root)
	var out []string
	for rel := range rels {
		if !ctes[rel] {
			out = append(out, rel)
		}
	}
	slices.Sort(out)
	return out
}

func TestSQLTablesFollowsOnlyTheArmThatAConstantCaseReaches(t *testing.T) {
	t.Parallel()
	for _, each := range []struct {
		name, kind string
		want       []string
	}{
		{"a constant", `'ask'`, []string{"asks", "read"}},
		{"a constant of no arm", `'lens'`, []string{"others", "read"}},
		{"a column", `read.kind`, []string{"asks", "comments", "others", "read"}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			got := sqlTables(t, `select case `+each.kind+` when 'comment' then exists (select from comments)
				when 'ask' then exists (select from asks) else exists (select from others) end from read`)
			if !slices.Equal(got, each.want) {
				t.Errorf("the tables read are %v, want %v", got, each.want)
			}
		})
	}
}

func TestTheTablesTheQuestionMapReadsAreTheTablesItsTriggersWatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "INV")
	seedIssue(t, ctx, pool, "INV-1", "INV", 1)
	specID, _ := seedArtifact(t, ctx, pool, "INV-1", "INV", "spec", true)
	otherID, _ := seedArtifact(t, ctx, pool, "INV-1", "INV", "other", false)
	var ownAskID, srcAskID string
	if err := pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, block_artifact_id, block_id)
		values ('INV-1', '{"kind":"user","id":"alice"}', 'Own?', $1::uuid, 'q1') returning id::text
	`, specID).Scan(&ownAskID); err != nil {
		t.Fatalf("insert own ask: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, block_artifact_id, block_id)
		values ('INV-1', '{"kind":"user","id":"alice"}', 'Src?', $1::uuid, 's1') returning id::text
	`, otherID).Scan(&srcAskID); err != nil {
		t.Fatalf("insert src ask: %v", err)
	}
	seedVersion(t, ctx, pool, specID, 1, ":::ask{#q1}\nOwn?\n:::\n\n:::ask{#q2}\nCopied?\n:::\n")
	copyAddr := "INV-1/spec#q2"
	seedDocumentBlock(t, ctx, pool, specID, "q2", "ask", "block", copyAddr)
	seedCopiedFromTuple(t, ctx, pool, "block", copyAddr, graphstore.KindAsk, srcAskID, true)
	var rootCommentID, replyCommentID, msgID string
	if err := pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, ask_id)
		values ('INV-1', '{"kind":"user","id":"alice"}', 'root', $1::uuid) returning id::text
	`, ownAskID).Scan(&rootCommentID); err != nil {
		t.Fatalf("insert root comment: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		insert into comments (issue_key, author, body, reply_to)
		values ('INV-1', '{"kind":"user","id":"alice"}', 'reply', $1::uuid) returning id::text
	`, rootCommentID).Scan(&replyCommentID); err != nil {
		t.Fatalf("insert reply comment: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body)
		values ('INV-1', '{"kind":"user","id":"alice"}', 'msg') returning id::text
	`).Scan(&msgID); err != nil {
		t.Fatalf("insert message: %v", err)
	}

	var sent storetest.SentStatements
	watched := storetest.SentStore(t, db, &sent)
	who := model.Actor{Kind: "user", ID: "alice"}

	for _, tc := range []struct{ kind, id string }{
		{"artifact", specID},
		{"ask", ownAskID},
		{"comment", replyCommentID},
		{"message", msgID},
	} {
		scope, err := refs.ScopeOf(ctx, watched.Pool, who, tc.kind, tc.id)
		if err != nil {
			t.Fatalf("ScopeOf(%s): %v", tc.kind, err)
		}
		if scope.Document != specID {
			t.Fatalf("ScopeOf(%s) = %q, want %q", tc.kind, scope.Document, specID)
		}
	}
	qmap, err := refs.QuestionMap(ctx, watched.Pool, who, specID, refs.NewQuestionBlocksCache())
	if err != nil {
		t.Fatalf("QuestionMap: %v", err)
	}
	if !qmap.HasPendingCopies() {
		t.Fatalf("QuestionMap left no copy to read (%v), want the copied block's ask", qmap.Questions)
	}
	if qmap, err = refs.QuestionMapCopies(ctx, watched.Pool, who, qmap); err != nil {
		t.Fatalf("QuestionMapCopies: %v", err)
	}
	if len(qmap.Questions) != 2 {
		t.Fatalf("QuestionMap returned %d entries (%v), want 2 (own + copied)", len(qmap.Questions), qmap.Questions)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("SentStatements was blind to: %v", blind)
	}

	readTables := map[string]bool{}
	for _, stmt := range sent.Statements() {
		if stmt.SQL == storetest.PoolPing || strings.TrimSpace(stmt.SQL) == "" {
			continue
		}
		for _, tbl := range sqlTables(t, stmt.SQL) {
			readTables[tbl] = true
		}
	}
	if len(readTables) == 0 {
		t.Fatal("recorded no tables from map/scope reads")
	}

	rows, err := pool.Query(ctx, `
		select distinct c.relname::text
		from pg_trigger t
		join pg_class c on c.oid = t.tgrelid
		join pg_proc p on p.oid = t.tgfoid
		where not t.tgisinternal
		  and t.tgenabled <> 'D'
		  and p.prosrc ~ 'question_(document|owner|project|version)_bump\('
		order by 1
	`)
	if err != nil {
		t.Fatalf("list question-map revision triggers: %v", err)
	}
	watchedTables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan trigger table: %v", err)
		}
		watchedTables[name] = true
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate trigger tables: %v", err)
	}

	revSet := map[string]bool{}
	for _, name := range questionMapRevisionTables {
		revSet[name] = true
	}
	accessOnly := map[string]bool{}
	for _, name := range questionMapAccessOnlyTables {
		accessOnly[name] = true
	}

	for _, tbl := range slices.Sorted(maps.Keys(readTables)) {
		if revSet[tbl] {
			continue
		}
		if !watchedTables[tbl] {
			t.Errorf("source table %q is read by the question map or scope statements but carries no trigger that moves a question-map revision", tbl)
		}
	}
	for _, tbl := range slices.Sorted(maps.Keys(watchedTables)) {
		if !readTables[tbl] && !accessOnly[tbl] {
			t.Errorf("a trigger that moves a question-map revision watches %q, which no map/scope statement reads and is not in %v", tbl, questionMapAccessOnlyTables)
		}
	}
	for _, tbl := range questionMapAccessOnlyTables {
		if !watchedTables[tbl] {
			t.Errorf("access-rule table %q carries no trigger that moves a question-map revision", tbl)
		}
	}
}

func TestARolledBackWriteMovesNoRevision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "RB")
	seedIssue(t, ctx, pool, "RB-1", "RB", 1)
	docID, _ := seedArtifact(t, ctx, pool, "RB-1", "RB", "spec", true)

	before := docRev(t, ctx, pool, docID)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	seedVersion(t, ctx, tx, docID, 1, "rolled back")
	if got := docRev(t, ctx, tx, docID); got != before+1 {
		t.Fatalf("inside uncommitted tx: rev = %d, want %d", got, before+1)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if after := docRev(t, ctx, pool, docID); after != before {
		t.Errorf("after rollback: rev = %d, want %d", after, before)
	}

	tx, err = pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin savepoint tx: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	sp, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("savepoint: %v", err)
	}
	seedVersion(t, ctx, sp, docID, 1, "savepoint rolled back")
	if got := docRev(t, ctx, sp, docID); got != before+1 {
		t.Fatalf("inside savepoint: rev = %d, want %d", got, before+1)
	}
	if err := sp.Rollback(ctx); err != nil {
		t.Fatalf("rollback savepoint: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit outer tx: %v", err)
	}
	if after := docRev(t, ctx, pool, docID); after != before {
		t.Errorf("after savepoint rollback + outer commit: rev = %d, want %d", after, before)
	}
}

func TestBumpsOfSharedDocumentsInOppositeOrdersBothCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "ORD")
	seedIssue(t, ctx, pool, "ORD-1", "ORD", 1)
	docA, _ := seedArtifact(t, ctx, pool, "ORD-1", "ORD", "doc-a", false)
	docB, _ := seedArtifact(t, ctx, pool, "ORD-1", "ORD", "doc-b", false)
	seedVersion(t, ctx, pool, docA, 1, "init A")
	seedVersion(t, ctx, pool, docB, 1, "init B")
	beforeA := docRev(t, ctx, pool, docA)
	beforeB := docRev(t, ctx, pool, docB)

	tx1, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx1: %v", err)
	}
	defer func() { _ = tx1.Rollback(ctx) }()
	tx2, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx2: %v", err)
	}
	defer func() { _ = tx2.Rollback(ctx) }()

	execSQL(t, ctx, tx1, "tx1 lock_timeout", `set local lock_timeout = '5s'`)
	execSQL(t, ctx, tx2, "tx2 lock_timeout", `set local lock_timeout = '5s'`)

	var gateOnce [3]sync.Once
	firstDone := make(chan struct{})
	secondDone := make(chan struct{})
	releaseCommit := make(chan struct{})
	open := func(index int, gate chan struct{}) { gateOnce[index].Do(func() { close(gate) }) }
	var wg sync.WaitGroup
	errs := make(chan error, 2)

	insertAsk := func(tx pgx.Tx, doc, mark string) error {
		_, err := tx.Exec(ctx, `
			insert into asks (issue_key, author, question, anchor)
			values ('ORD-1', '{"kind":"user","id":"alice"}', 'Q?', jsonb_build_object('artifact_id', $1::text, 'mark_id', $2::text))
		`, doc, mark)
		return err
	}

	wg.Add(2)
	go func() {
		defer wg.Done()
		defer open(0, firstDone)
		if err := insertAsk(tx1, docA, "a1"); err != nil {
			errs <- fmt.Errorf("tx1 docA: %w", err)
			return
		}
		open(0, firstDone)
		<-secondDone
		if err := insertAsk(tx1, docB, "b1"); err != nil {
			errs <- fmt.Errorf("tx1 docB: %w", err)
			return
		}
		<-releaseCommit
		if err := tx1.Commit(ctx); err != nil {
			errs <- fmt.Errorf("tx1 commit: %w", err)
		}
	}()
	go func() {
		defer wg.Done()
		defer open(1, secondDone)
		defer open(2, releaseCommit)
		<-firstDone
		if err := insertAsk(tx2, docB, "b2"); err != nil {
			errs <- fmt.Errorf("tx2 docB: %w", err)
			return
		}
		open(1, secondDone)
		if err := insertAsk(tx2, docA, "a2"); err != nil {
			errs <- fmt.Errorf("tx2 docA: %w", err)
			return
		}
		open(2, releaseCommit)
		if err := tx2.Commit(ctx); err != nil {
			errs <- fmt.Errorf("tx2 commit: %w", err)
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
			t.Fatalf("deadlock (%s): %v", pgerrcode.DeadlockDetected, err)
		}
		t.Fatalf("opposite-order bump failed: %v", err)
	}
	if afterA := docRev(t, ctx, pool, docA); afterA != beforeA+2 {
		t.Errorf("docA rev = %d, want %d (+2)", afterA, beforeA+2)
	}
	if afterB := docRev(t, ctx, pool, docB); afterB != beforeB+2 {
		t.Errorf("docB rev = %d, want %d (+2)", afterB, beforeB+2)
	}
}

func TestARevisionNeverFalls(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "MON")
	seedIssue(t, ctx, pool, "MON-1", "MON", 1)
	docID, _ := seedArtifact(t, ctx, pool, "MON-1", "MON", "spec", true)
	startRev := docRev(t, ctx, pool, docID)

	const (
		writers       = 4
		bumpsPerWrite = 25
		readers       = 3
	)
	done := make(chan struct{})
	var writeWG, readWG sync.WaitGroup
	errCh := make(chan error, writers+readers)

	for r := range readers {
		readWG.Add(1)
		go func(readerID int) {
			defer readWG.Done()
			prev := startRev
			for {
				var cur int64
				if err := pool.QueryRow(ctx, `select coalesce(sum(weight), 0)::bigint from question_document_revisions where artifact_id = $1::uuid`, docID).Scan(&cur); err != nil {
					errCh <- fmt.Errorf("reader %d: %w", readerID, err)
					return
				}
				if cur < prev {
					errCh <- fmt.Errorf("reader %d: revision fell from %d to %d", readerID, prev, cur)
					return
				}
				prev = cur
				select {
				case <-done:
					return
				case <-time.After(time.Millisecond):
				}
			}
		}(r)
	}

	for w := range writers {
		writeWG.Add(1)
		go func(writerID int) {
			defer writeWG.Done()
			for i := range bumpsPerWrite {
				tx, err := pool.Begin(ctx)
				if err != nil {
					errCh <- fmt.Errorf("writer %d begin %d: %w", writerID, i, err)
					return
				}
				blockID := fmt.Sprintf("w%d_%d", writerID, i)
				_, err = tx.Exec(ctx, `
					insert into asks (issue_key, author, question, block_artifact_id, block_id)
					values ('MON-1', '{"kind":"user","id":"alice"}', 'Q?', $1::uuid, $2)
				`, docID, blockID)
				if err != nil {
					_ = tx.Rollback(ctx)
					errCh <- fmt.Errorf("writer %d insert %d: %w", writerID, i, err)
					return
				}
				if err := tx.Commit(ctx); err != nil {
					errCh <- fmt.Errorf("writer %d commit %d: %w", writerID, i, err)
					return
				}
			}
		}(w)
	}

	writeWG.Wait()
	close(done)
	readWG.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	want := startRev + writers*bumpsPerWrite
	if got := docRev(t, ctx, pool, docID); got != want {
		t.Errorf("final rev = %d, want %d", got, want)
	}
}

type bumpPlan struct {
	candidateRows    int64
	candidateBuffers int64
	tidRows          []int64
	deleted          int64
	unbounded        []string
	raw              string
}

func explainBump(t *testing.T, ctx context.Context, tx pgx.Tx, sql string, args ...any) bumpPlan {
	t.Helper()
	var raw string
	if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+sql, args...).Scan(&raw); err != nil {
		t.Fatalf("explain %q: %v", sql, err)
	}
	var root []struct {
		Plan map[string]any `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(raw), &root); err != nil || len(root) == 0 {
		t.Fatalf("decode explain json: %v\n%s", err, raw)
	}
	number := func(node map[string]any, key string) int64 {
		value, _ := node[key].(float64)
		return int64(value)
	}
	plan := bumpPlan{raw: raw}
	var walk func(map[string]any)
	walk = func(node map[string]any) {
		kind, _ := node["Node Type"].(string)
		rows := number(node, "Actual Rows") * max(number(node, "Actual Loops"), 1)
		switch kind {
		case "Index Scan", "Index Only Scan":
			plan.candidateRows += rows
			plan.candidateBuffers += number(node, "Shared Hit Blocks") + number(node, "Shared Read Blocks")
		case "Tid Scan":
			plan.tidRows = append(plan.tidRows, rows)
		case "Seq Scan", "Bitmap Heap Scan":
			plan.unbounded = append(plan.unbounded, kind)
		case "ModifyTable":
			if operation, _ := node["Operation"].(string); operation == "Delete" {
				plan.deleted += rows
			}
		}
		if children, ok := node["Plans"].([]any); ok {
			for _, child := range children {
				if childNode, ok := child.(map[string]any); ok {
					walk(childNode)
				}
			}
		}
	}
	walk(root[0].Plan)
	return plan
}

func applyBumpSettings(t *testing.T, ctx context.Context, tx pgx.Tx, function string) {
	t.Helper()
	rows, err := tx.Query(ctx, `select unnest(proconfig) from pg_proc where proname = $1 and pronamespace = 'public'::regnamespace`, function)
	if err != nil {
		t.Fatalf("read the settings of %s: %v", function, err)
	}
	var settings []string
	for rows.Next() {
		var setting string
		if err := rows.Scan(&setting); err != nil {
			t.Fatalf("read a setting of %s: %v", function, err)
		}
		settings = append(settings, setting)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the settings of %s: %v", function, err)
	}
	if len(settings) == 0 {
		t.Fatalf("%s runs under no setting of its own, so a statement planned in a test is not planned as the function plans it", function)
	}
	for _, setting := range settings {
		name, value, _ := strings.Cut(setting, "=")
		execSQL(t, ctx, tx, "apply "+setting, `select set_config($1, $2, true)`, name, value)
	}
}

func extractMarkedSQL(t *testing.T, prosrc, tag string) string {
	t.Helper()
	re := regexp.MustCompile(`(?s)-- bump:` + regexp.QuoteMeta(tag) + `\s*(.*?)\s*-- end:` + regexp.QuoteMeta(tag))
	m := re.FindStringSubmatch(prosrc)
	if len(m) != 2 {
		t.Fatalf("marker -- bump:%s not found in function source:\n%s", tag, prosrc)
	}
	stmt := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(m[1]), ";"))
	if strings.HasPrefix(strings.ToLower(stmt), "perform ") {
		stmt = "select " + stmt[len("perform "):]
	}
	return stmt
}

func seedUnfoldedDocRows(t *testing.T, ctx context.Context, db *store.Store, docID string, n int) {
	t.Helper()
	cfg := db.Pool.Config().ConnConfig.Copy()
	conns := make([]*pgx.Conn, 0, n)
	txs := make([]pgx.Tx, 0, n)
	defer func() {
		for _, tx := range txs {
			_ = tx.Rollback(ctx)
		}
		for _, c := range conns {
			_ = c.Close(ctx)
		}
	}()
	for i := range n {
		c, err := pgx.ConnectConfig(ctx, cfg)
		if err != nil {
			t.Fatalf("connect %d: %v", i, err)
		}
		conns = append(conns, c)
		tx, err := c.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %d: %v", i, err)
		}
		txs = append(txs, tx)
		if _, err := tx.Exec(ctx, `select question_document_bump($1::uuid)`, docID); err != nil {
			t.Fatalf("concurrent bump %d: %v", i, err)
		}
	}
	for i, tx := range txs {
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit %d: %v", i, err)
		}
	}
}

func docRows(t *testing.T, ctx context.Context, q revQueryer, docID string) int {
	t.Helper()
	var rows int
	if err := q.QueryRow(ctx, `select count(*) from question_document_revisions where artifact_id = $1::uuid`, docID).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s: %v", docID, err)
	}
	return rows
}

func lockRowsOfAKey(t *testing.T, ctx context.Context, tx pgx.Tx, docID, keep string) int {
	t.Helper()
	var locked int
	if err := tx.QueryRow(ctx, `
		with ordered as (
			select r.ctid as tid, row_number() over (order by r.xid) as position
			from question_document_revisions r where r.artifact_id = $1::uuid
		), held as (
			select r.ctid from question_document_revisions r
			where r.ctid = any (array(select o.tid from ordered o where `+keep+`))
			for update
		)
		select count(*) from held`, docID).Scan(&locked); err != nil {
		t.Fatalf("lock rows of %s where %s: %v", docID, keep, err)
	}
	return locked
}

func TestABumpReadsAndWritesABoundedNumberOfRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	wantReloptions := []string{
		"autovacuum_vacuum_cost_delay=0",
		"autovacuum_vacuum_insert_threshold=1000",
		"autovacuum_vacuum_scale_factor=0",
		"autovacuum_vacuum_threshold=1000",
	}
	for _, table := range questionMapRevisionTables {
		var options []string
		if err := pool.QueryRow(ctx, `select coalesce(reloptions, '{}') from pg_class where oid = $1::regclass`, table).Scan(&options); err != nil {
			t.Fatalf("read reloptions of %s: %v", table, err)
		}
		slices.Sort(options)
		if !slices.Equal(options, wantReloptions) {
			t.Errorf("%s reloptions = %v, want %v", table, options, wantReloptions)
		}
	}

	var source string
	if err := pool.QueryRow(ctx, `select prosrc from pg_proc where proname = 'question_document_bump' and pronamespace = 'public'::regnamespace`).Scan(&source); err != nil {
		t.Fatalf("read the source of question_document_bump: %v", err)
	}
	probeSQL := extractMarkedSQL(t, source, "probe")
	foldSQL := extractMarkedSQL(t, source, "fold")
	requireBounded := func(label string, probe, fold bumpPlan) {
		t.Helper()
		if len(fold.unbounded) != 0 || len(probe.unbounded) != 0 {
			t.Errorf("%s: the bump plans %v and %v, which read a key's rows with no limit\n%s", label, probe.unbounded, fold.unbounded, fold.raw)
		}
		if read := probe.candidateRows + fold.candidateRows; read > 17 {
			t.Errorf("%s: the bump read %d rows (probe %d, candidates %d), want at most 17\n%s", label, read, probe.candidateRows, fold.candidateRows, fold.raw)
		}
		for _, rows := range fold.tidRows {
			if rows > 16 {
				t.Errorf("%s: a scan by ctid read %d rows, want at most the 16 candidates\n%s", label, rows, fold.raw)
			}
		}
		if fold.deleted > 16 {
			t.Errorf("%s: the bump deleted %d rows, want at most 16\n%s", label, fold.deleted, fold.raw)
		}
	}

	seedProject(t, ctx, pool, "BOUND")
	seedIssue(t, ctx, pool, "BOUND-1", "BOUND", 1)
	key, _ := seedArtifact(t, ctx, pool, "BOUND-1", "BOUND", "first", true)
	execSQL(t, ctx, pool, "reset the first document's fixture revision", `delete from question_document_revisions where artifact_id = $1::uuid`, key)
	seedUnfoldedDocRows(t, ctx, db, key, 20)
	if rows := docRows(t, ctx, pool, key); rows != 20 {
		t.Fatalf("the burst left %d rows, want 20", rows)
	}
	if sum := docRev(t, ctx, pool, key); sum != 20 {
		t.Fatalf("the burst left revision %d, want 20", sum)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if locked := lockRowsOfAKey(t, ctx, holder, key, "o.position % 2 = 1"); locked != 10 {
		t.Fatalf("locked %d rows, want 10", locked)
	}
	bumper, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bump: %v", err)
	}
	defer func() { _ = bumper.Rollback(ctx) }()
	execSQL(t, ctx, bumper, "bound the wait", `set local lock_timeout = '5s'`)
	applyBumpSettings(t, ctx, bumper, "question_document_bump")
	firstProbe := explainBump(t, ctx, bumper, probeSQL, key)
	fold := explainBump(t, ctx, bumper, foldSQL, key)
	requireBounded("ten of twenty rows locked", firstProbe, fold)
	if fold.deleted != 8 {
		t.Errorf("ten of twenty rows locked: the bump deleted %d rows, want the 8 free ones among the first 16\n%s", fold.deleted, fold.raw)
	}
	if rows := docRows(t, ctx, bumper, key); rows != 20-8+1 {
		t.Errorf("ten of twenty rows locked: %d rows after the bump, want %d", rows, 20-8+1)
	}
	secondProbe := explainBump(t, ctx, bumper, probeSQL, key)
	if secondProbe.candidateRows != 1 {
		t.Errorf("a second bump of the key in the same transaction read %d index entries, want 1\n%s", secondProbe.candidateRows, secondProbe.raw)
	}
	sumInside, rowsInside := docRev(t, ctx, bumper, key), docRows(t, ctx, bumper, key)
	execSQL(t, ctx, bumper, "second bump", `select question_document_bump($1::uuid)`, key)
	if sum, rows := docRev(t, ctx, bumper, key), docRows(t, ctx, bumper, key); sum != sumInside || rows != rowsInside {
		t.Errorf("a second bump of the key in the same transaction moved the sum from %d to %d and the rows from %d to %d, want neither", sumInside, sum, rowsInside, rows)
	}
	if err := bumper.Commit(ctx); err != nil {
		t.Fatalf("commit the bump: %v", err)
	}
	if sum := docRev(t, ctx, pool, key); sum != 21 {
		t.Errorf("ten of twenty rows locked: the key's sum = %d after one bump, want 21", sum)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the lock holder: %v", err)
	}
	sum, rows := int64(21), 0
	for range 5 {
		execSQL(t, ctx, pool, "fold the key", `select question_document_bump($1::uuid)`, key)
		sum++
		if got := docRev(t, ctx, pool, key); got != sum {
			t.Fatalf("a bump of the key moved its sum to %d, want %d", got, sum)
		}
		if rows = docRows(t, ctx, pool, key); rows == 1 {
			break
		}
	}
	if rows != 1 {
		t.Errorf("repeated bumps left the key at %d rows, want 1", rows)
	}

	execSQL(t, ctx, pool, "stop autovacuum for the measure", `alter table question_document_revisions set (autovacuum_enabled = false)`)
	for range 200 {
		execSQL(t, ctx, pool, "bump 200 times", `select question_document_bump($1::uuid)`, key)
	}
	measure := func() (bumpPlan, bumpPlan) {
		measuring, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the measure: %v", err)
		}
		defer func() { _ = measuring.Rollback(ctx) }()
		applyBumpSettings(t, ctx, measuring, "question_document_bump")
		probe := explainBump(t, ctx, measuring, probeSQL, key)
		return probe, explainBump(t, ctx, measuring, foldSQL, key)
	}
	unvacuumedProbe, unvacuumed := measure()
	requireBounded("after 200 bumps with no vacuum", unvacuumedProbe, unvacuumed)
	if err := testdb.ExecSetupMaintenance(ctx, pool, `vacuum question_document_revisions`); err != nil {
		t.Fatalf("vacuum the table: %v", err)
	}
	vacuumedProbe, vacuumed := measure()
	requireBounded("after a vacuum", vacuumedProbe, vacuumed)
	t.Logf("buffers of the candidate scan of a bump: %d after 200 bumps with no vacuum, %d after a vacuum", unvacuumed.candidateBuffers, vacuumed.candidateBuffers)
	for label, buffers := range map[string]int64{"after 200 bumps with no vacuum": unvacuumed.candidateBuffers, "after a vacuum": vacuumed.candidateBuffers} {
		if buffers < 1 || buffers > 16 {
			t.Errorf("the candidate scan of a bump touched %d buffers %s, want from 1 to 16", buffers, label)
		}
	}
	execSQL(t, ctx, pool, "restore autovacuum", `alter table question_document_revisions reset (autovacuum_enabled)`)

	second, _ := seedArtifact(t, ctx, pool, "BOUND-1", "BOUND", "second", false)
	execSQL(t, ctx, pool, "reset the second document's fixture revision", `delete from question_document_revisions where artifact_id = $1::uuid`, second)
	seedUnfoldedDocRows(t, ctx, db, second, 20)
	if sum := docRev(t, ctx, pool, second); sum != 20 {
		t.Fatalf("the second burst left revision %d, want 20", sum)
	}
	firstSixteen, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the first sixteen: %v", err)
	}
	defer func() { _ = firstSixteen.Rollback(ctx) }()
	if locked := lockRowsOfAKey(t, ctx, firstSixteen, second, "o.position <= 16"); locked != 16 {
		t.Fatalf("locked %d rows, want the first 16", locked)
	}
	bumping, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bump: %v", err)
	}
	defer func() { _ = bumping.Rollback(ctx) }()
	execSQL(t, ctx, bumping, "bound the wait", `set local lock_timeout = '5s'`)
	applyBumpSettings(t, ctx, bumping, "question_document_bump")
	probe := explainBump(t, ctx, bumping, probeSQL, second)
	fold = explainBump(t, ctx, bumping, foldSQL, second)
	if err := bumping.Commit(ctx); err != nil {
		t.Fatalf("commit the bump: %v", err)
	}
	requireBounded("the first sixteen rows locked", probe, fold)
	if fold.deleted != 0 {
		t.Errorf("the first sixteen rows locked: the bump deleted %d rows, want none of the four later ones (the limit comes before the lock)\n%s", fold.deleted, fold.raw)
	}
	if rows := docRows(t, ctx, pool, second); rows != 21 {
		t.Errorf("the first sixteen rows locked: %d rows after the bump, want 21 (the twenty, and one new)", rows)
	}
	if sum := docRev(t, ctx, pool, second); sum != 21 {
		t.Errorf("the first sixteen rows locked: the key's sum = %d after one bump, want 21", sum)
	}
	if err := firstSixteen.Rollback(ctx); err != nil {
		t.Fatalf("release the first sixteen: %v", err)
	}

	seedProject(t, ctx, pool, "NINE")
	seedIssue(t, ctx, pool, "NINE-1", "NINE", 1)
	const shared = "NINE-1/shared#b1"
	documents := make([]string, 9)
	for i := range documents {
		documents[i], _ = seedArtifact(t, ctx, pool, "NINE-1", "NINE", fmt.Sprintf("d%d", i), i == 0)
		seedDocumentBlock(t, ctx, pool, documents[i], "b1", "ask", "block", shared)
		seedUnfoldedDocRows(t, ctx, db, documents[i], 20)
	}
	sums, counts := make([]int64, len(documents)), make([]int, len(documents))
	for i, document := range documents {
		sums[i], counts[i] = docRev(t, ctx, pool, document), docRows(t, ctx, pool, document)
	}
	reading, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read of the address: %v", err)
	}
	execSQL(t, ctx, reading, "plan by index", `set local enable_seqscan = off`)
	holders := explainBump(t, ctx, reading, `select b.artifact_id from document_blocks b where b.node_kind = $1 and b.node_address = $2`, "block", shared)
	_ = reading.Rollback(ctx)
	if holders.candidateRows != 9 || len(holders.unbounded) != 0 {
		t.Errorf("the read of document_blocks by the stored address found %d documents, with scans %v of no index, want 9 by one index range\n%s", holders.candidateRows, holders.unbounded, holders.raw)
	}
	seedCopiedFromTuple(t, ctx, pool, "block", shared, graphstore.KindAsk, uuid.NewString(), true)
	for i, document := range documents {
		if sum := docRev(t, ctx, pool, document); sum != sums[i]+1 {
			t.Errorf("document %d of the nine: sum = %d after the tuple, want %d", i, sum, sums[i]+1)
		}
		if rows, want := docRows(t, ctx, pool, document), counts[i]-16+1; rows != want {
			t.Errorf("document %d of the nine: %d rows after the tuple, want %d (its first 16 folded into one)", i, rows, want)
		}
	}
	t.Logf("case 3: the copy tuple moved the %d documents that hold %s, read apart from the 17 rows each bump reads", holders.candidateRows, shared)
}

func TestAManyRowWriteBumpsItsDocumentOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "MANY")
	seedIssue(t, ctx, pool, "MANY-1", "MANY", 1)
	docID, _ := seedArtifact(t, ctx, pool, "MANY-1", "MANY", "spec", true)
	beforeRev, beforeRows := docRev(t, ctx, pool, docID), docRows(t, ctx, pool, docID)

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	execSQL(t, ctx, tx, "write 500 block nodes", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		select 'block', 'MANY-1/spec#q' || g, 'block', 'project', 'live', now(), '{"kind":"user","id":"alice"}'::jsonb, 0
		from generate_series(1, 500) g
	`)
	execSQL(t, ctx, tx, "write 500 block rows", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		select $1::uuid, 'q' || g, $1::text || '/q' || g, 'ask', 'sha', 'ex', 1, now(), 'block', 'MANY-1/spec#q' || g
		from generate_series(1, 500) g
	`, docID)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	if rows := docRows(t, ctx, pool, docID); rows != beforeRows+1 {
		t.Errorf("rows after a write of 500 block rows = %d, want %d: one new row for the document", rows, beforeRows+1)
	}
	if afterRev := docRev(t, ctx, pool, docID); afterRev != beforeRev+1 {
		t.Errorf("revision after a write of 500 block rows = %d, want %d (+1)", afterRev, beforeRev+1)
	}
}

func TestTheRevisionOfADeletedKeyKeepsRising(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	pool := db.Pool

	seedProject(t, ctx, pool, "DEL")
	seedIssue(t, ctx, pool, "DEL-1", "DEL", 1)
	docID, _ := seedArtifact(t, ctx, pool, "DEL-1", "DEL", "spec", true)
	seedVersion(t, ctx, pool, docID, 1, "v1")
	rDocBefore := docRev(t, ctx, pool, docID)
	rOwnerBefore := ownerIssueRev(t, ctx, pool, "DEL-1")

	execSQL(t, ctx, pool, "delete version", `delete from artifact_versions where artifact_id = $1::uuid`, docID)
	execSQL(t, ctx, pool, "delete artifact", `delete from artifacts where id = $1::uuid`, docID)
	execSQL(t, ctx, pool, "delete issue", `delete from issues where key = 'DEL-1'`)

	rDocDeleted := docRev(t, ctx, pool, docID)
	rOwnerDeleted := ownerIssueRev(t, ctx, pool, "DEL-1")
	if rDocDeleted <= rDocBefore {
		t.Errorf("deleted document revision = %d, want > %d", rDocDeleted, rDocBefore)
	}
	if rOwnerDeleted <= rOwnerBefore {
		t.Errorf("deleted primary spec owner revision = %d, want > %d", rOwnerDeleted, rOwnerBefore)
	}

	seedIssue(t, ctx, pool, "DEL-1", "DEL", 1)
	execSQL(t, ctx, pool, "recreate artifact with same id", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'DEL-1', 'DEL', 'spec', 'spec', 'doc', true, '{"kind":"user","id":"alice"}')
	`, docID)
	seedVersion(t, ctx, pool, docID, 1, "reborn")

	rDocReused := docRev(t, ctx, pool, docID)
	rOwnerReused := ownerIssueRev(t, ctx, pool, "DEL-1")
	if rDocReused <= rDocDeleted {
		t.Errorf("reused document revision = %d, want > %d", rDocReused, rDocDeleted)
	}
	if rOwnerReused <= rOwnerDeleted {
		t.Errorf("reused issue owner revision = %d, want > %d", rOwnerReused, rOwnerDeleted)
	}
}
