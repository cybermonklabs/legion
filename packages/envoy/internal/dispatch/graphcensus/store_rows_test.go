package graphcensus

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type preStoreDocument struct {
	artifactID, refKey string
}

func seedPreStoreDocument(t *testing.T, database *store.Store, blockIDs ...string) preStoreDocument {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue CORE-1: %v", err)
	}
	var document preStoreDocument
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text, ref_key
	`).Scan(&document.artifactID, &document.refKey); err != nil {
		t.Fatalf("create the document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, 'Written before the store existed.', '[{"kind":"user","id":"alice"}]')
	`, document.artifactID); err != nil {
		t.Fatalf("write version 1 of the document: %v", err)
	}
	for _, blockID := range blockIDs {
		if _, err := database.Pool.Exec(ctx, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, 'paragraph', '', $4, 1, now())
		`, document.artifactID, blockID, document.refKey+"#"+blockID, "Block "+blockID+"."); err != nil {
			t.Fatalf("write block %s of the document: %v", blockID, err)
		}
	}
	var owed bool
	if err := database.Pool.QueryRow(ctx, `
		select exists (select 1 from document_block_versions where artifact_id = $1)
	`, document.artifactID).Scan(&owed); err != nil || !owed {
		t.Fatalf("the document has no document_block_versions row to hold (err %v), so this test would hold nothing", err)
	}
	return document
}

func seedIssueDocument(t *testing.T, database *store.Store, project, id, markdown string) preStoreDocument {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice')
	`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'One', '{"kind":"user","id":"alice"}', 'U')
	`, issue, project); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	document := preStoreDocument{artifactID: id}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, $2, $3, 'spec', 'spec.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning ref_key
	`, id, issue, project).Scan(&document.refKey); err != nil {
		t.Fatalf("create %s's document: %v", issue, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, id, markdown); err != nil {
		t.Fatalf("write version 1 of %s: %v", document.refKey, err)
	}
	return document
}

func writeBlockNodes(t *testing.T, database *store.Store, document preStoreDocument) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			select node_id, created_at from document_blocks where artifact_id = $1::uuid and node_kind is null order by node_id
		`, document.artifactID)
		if err != nil {
			return err
		}
		var nodes []graphstore.Node
		var tuples []graphstore.Tuple
		for rows.Next() {
			node := graphstore.Node{
				Type: graphstore.TypeBlock, Visibility: graphstore.VisibilityProject,
				State: graphstore.StateLive, Project: "CORE", MadeBy: alice, SourceEvent: graphstore.NoEvent,
			}
			if err := rows.Scan(&node.ID, &node.MadeAt); err != nil {
				rows.Close()
				return err
			}
			nodes = append(nodes, node)
			tuples = append(tuples, graphstore.Tuple{
				FromKind: refs.BlockNodeKind, FromID: node.ID, Kind: graphstore.LinkInDocument,
				ToKind: graphstore.KindArtifact, ToID: document.refKey,
				At: node.MadeAt, Who: alice, SourceEvent: graphstore.NoEvent, Asserted: true,
			})
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := graphstore.Write(ctx, tx, nodes, tuples); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			update document_blocks set node_kind = $2, node_address = node_id where artifact_id = $1::uuid and node_kind is null
		`, document.artifactID, refs.BlockNodeKind)
		return err
	}); err != nil {
		t.Fatalf("write the nodes of the blocks of %s: %v", document.refKey, err)
	}
}

func writeCommentNodes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		var ids []string
		if err := tx.QueryRow(ctx, `select array_agg(id::text) from comments where node_kind is null`).Scan(&ids); err != nil {
			return err
		}
		if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
			return err
		}
		comments, err := refs.CommentsNamingNoNode(ctx, tx, ids, make([]int64, len(ids)))
		if err != nil {
			return err
		}
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			comments.Queue(b)
			return nil
		})
	}); err != nil {
		t.Fatalf("write the nodes of the comments that name none: %v", err)
	}
}
