package refs

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The storage guard's line is written by the store, for every statement it refuses whichever
// writer sent it, so a writer of this package, which no document service runs, writes it too:
// through a store opened at the release before this one's schema version, the rebuild of every
// source (refs/rebuild.go) and the index of a version's blocks (refs/blocks.go) each meet a
// document whose read floor is this release's, are refused once, and the store writes one line
// naming the guarded table. Package docs samples its passes in its row of this name.
//
// Negative control: a line written by the document service's passes alone, and not by the store,
// misses both.
func TestEveryGuardRefusalWritesOneLineWhateverItsWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Rollback(ctx)
	createReferenceProject(t, seed, "GUARD")
	createReferenceIssue(t, seed, "GUARD-1", "GUARD")
	createReferenceProject(t, seed, "ACME")
	createReferenceIssue(t, seed, "ACME-2", "ACME")
	artifact, _ := createReferenceArtifact(t, seed, "GUARD-1", "GUARD", "spec-md")
	markdown, blocks := documentOf([]part{{"b1", "paragraph", "ACME-2 is the issue this document names."}})
	at := writeStoredVersion(t, seed, artifact, 1, markdown)
	if _, err := seed.Exec(ctx, `insert into document_read_floors (artifact_id, read_version) values ($1, $2)`, artifact, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("give the document its read floor: %v", err)
	}
	if err := seed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	guarded, lines := docstest.GuardedStore(t, database, pmdoc.SchemaVersion()-1)

	for _, writer := range []struct {
		name, table string
		write       func() error
	}{
		{name: "the rebuild of every source", table: "refs", write: func() error {
			_, err := RebuildAll(ctx, guarded.Pool, testOrigins)
			return err
		}},
		{name: "the index of a version's blocks", table: "document_block_versions", write: func() error {
			tx, err := guarded.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			_, _, _, err = IndexBlocks(ctx, tx, versions.HeadForm, artifact, 1, at, markdown, blocks, nil, nil, testOrigins, TypedFacts{})
			return err
		}},
	} {
		tables, err := lines.During(writer.write)
		if err == nil {
			t.Errorf("%s was not refused", writer.name)
		}
		if !slices.Equal(tables, []string{writer.table}) {
			t.Errorf("%s wrote storage guard lines naming %v, want one naming %s (it answered %v)", writer.name, tables, writer.table, err)
		}
	}
}
