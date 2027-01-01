package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	beforeBlockGraph = 120
	blockIndexSeed   = 121
)

func documentBlockVersion(t *testing.T, store *Store, artifactID string) (*int, bool) {
	t.Helper()
	var version *int
	err := store.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1`, artifactID).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read document_block_versions(%s): %v", artifactID, err)
	}
	return version, true
}

func seedBlockIndexIssue(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(context.Background(), `
		insert into projects (key, name)
		select 'CORE', 'Core' where not exists (select 1 from projects where key = 'CORE');
		insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed issue: %v", err)
	}
}

func TestTheBlockIndexTriggersOweWhatAnyBuildWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LetRowsDiffer(t, store.Pool)
	seedCoreWithADefaultAssignee(t, store)
	seedBlockIndexIssue(t, store)
	doc := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`)
	image := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'photo-png', 'photo.png', 'image', '{"kind":"user","id":"alice"}')
		returning id::text`)

	insertVersion := func(number int) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown) values ($1, $2, '# Spec')
		`, doc, number); err != nil {
			t.Fatalf("insert version %d: %v", number, err)
		}
	}
	insertVersion(1)
	if version, ok := documentBlockVersion(t, store, doc); !ok || version != nil {
		t.Fatalf("after version 1: row %v (found %v), want the document owed", version, ok)
	}
	if _, err := store.Pool.Exec(ctx, `update document_block_versions set version = 1 where artifact_id = $1`, doc); err != nil {
		t.Fatalf("index version 1: %v", err)
	}
	insertVersion(2)
	if version, ok := documentBlockVersion(t, store, doc); !ok || version != nil {
		t.Fatalf("after an older build's version 2 over indexed version 1: row %v (found %v), want the document owed again", version, ok)
	}

	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 3, '# Spec')`, doc); err != nil {
		t.Fatalf("insert version 3: %v", err)
	}
	if _, err := tx.Exec(ctx, `update document_block_versions set version = 3 where artifact_id = $1`, doc); err != nil {
		t.Fatalf("index version 3: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit version 3: %v", err)
	}
	if version, ok := documentBlockVersion(t, store, doc); !ok || version == nil || *version != 3 {
		t.Fatalf("after a block-aware build's version 3: row %v (found %v), want indexed at 3", version, ok)
	}

	if _, err := store.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime) values ($1, 1, '\x89504e47', 'image/png')
	`, image); err != nil {
		t.Fatalf("insert image version: %v", err)
	}
	if version, ok := documentBlockVersion(t, store, image); ok {
		t.Fatalf("an image version wrote row %v, want none", version)
	}

	owed := `select artifact_id from document_block_versions where version is null and artifact_id > '00000000-0000-0000-0000-000000000000' order by artifact_id limit 20`
	if plan := explainWithoutSeqScan(t, store, owed); !strings.Contains(plan, "document_block_versions_owed") {
		t.Errorf("the read of the owed documents does not go through document_block_versions_owed:\n%s", plan)
	}
}

func TestTheBlockIndexSeedOwesOlderDocuments(t *testing.T) {
	t.Parallel()
	store := openMigratedTestStore(t, beforeBlockGraph)
	seedBlockIndexIssue(t, store)
	doc := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('CORE-1', 'CORE', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text`)
	image := insertReturningID(t, store, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('CORE-1', 'CORE', 'photo-png', 'photo.png', 'image', '{"kind":"user","id":"alice"}')
		returning id::text`)

	migrateThrough(t, store, blockIndexSeed)

	if version, ok := documentBlockVersion(t, store, doc); !ok || version != nil {
		t.Fatalf("an older document: row %v (found %v), want it owed", version, ok)
	}
	if version, ok := documentBlockVersion(t, store, image); ok {
		t.Fatalf("an image has row %v, want none", version)
	}
}
