//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
)

func TestAHigherRulesMarkWrittenDuringALowerRulesPassSurvivesItsStand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, lower := blockIndexService(t)
	higher := markingRuleBuild(t, database, nextBuildCommit, lower.markingRule+1)
	v, w := lower.markingRule, higher.markingRule
	for _, between := range []struct {
		name  string
		write func(document string) error
	}{
		{"markVersionedDocuments", func(document string) error {
			_, err := database.Pool.Exec(ctx, markVersionedDocuments, []string{document}, w)
			return err
		}},
		{"oweDocumentIndexStatement", func(document string) error {
			return oweDocumentIndex(ctx, database.Pool, document, w)
		}},
	} {
		slug := "raced-" + strings.ToLower(between.name)
		document := createOwedDocument(t, database, lower, "CORE-1", "", slug, nestedSpec(slug), "")
		settle(t, database, document)
		drainBlockIndex(t, lower, "seed of "+slug)
		version := restateAsThePreviousRelease(t, database, lower, document)
		var marked int64
		if err := database.Pool.QueryRow(ctx, markVersionedDocuments, []string{document}, v).Scan(&marked); err != nil || marked != 1 {
			t.Fatalf("the marking of rule %d marked %d document(s) (%v), want %s", v, marked, err, document)
		}
		markdown, blocks, err := lower.TextWithBlocks(ctx, document)
		if err != nil {
			t.Fatalf("read %s: %v", document, err)
		}

		passConn, err := database.Pool.Dedicated(ctx, "block-index-lower-rule-pass")
		if err != nil {
			t.Fatalf("open the pass's connection: %v", err)
		}
		defer passConn.Close(ctx)
		pass, err := passConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the pass: %v", err)
		}
		defer pass.Rollback(ctx)
		index, err := refs.ReadBlockIndex(ctx, pass, document)
		if err != nil {
			t.Fatal(err)
		}
		record, err := refs.ReadIndexedVersion(ctx, pass, document, version)
		if err != nil {
			t.Fatal(err)
		}
		var versionAt, now time.Time
		if err := pass.QueryRow(ctx, `
			select created_at, now() from artifact_versions where artifact_id = $1 and number = $2
		`, document, version).Scan(&versionAt, &now); err != nil {
			t.Fatalf("read version %d of %s: %v", version, document, err)
		}
		indexing, err := refs.PlanBlocks(ctx, pass, versions.HeadForm, index, v, now, refs.VersionBlocks{
			ArtifactID: document, Record: record, Number: version, At: versionAt, Markdown: markdown, Blocks: blockOffsetsOf(blocks),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !indexing.Won() {
			t.Fatalf("the pass of rule %d at version %d of %s lost the fence in its read phase: this test proves nothing", v, version, document)
		}

		if err := between.write(document); err != nil {
			t.Fatalf("commit %s of rule %d: %v", between.name, w, err)
		}
		if err := store.RunWrite(ctx, pass, func(b *store.WriteBatch) error {
			indexing.Queue(b)
			return nil
		}); err != nil {
			t.Fatalf("run the pass's write phase: %v", err)
		}
		if err := graphstore.Caused(ctx, pass, indexing.Stated(), graphstore.NoEvent); err != nil {
			t.Fatalf("append what the pass stated: %v", err)
		}
		if err := pass.Commit(ctx); err != nil {
			t.Fatalf("commit the pass: %v", err)
		}

		raced := fmt.Sprintf("%s of rule %d committed between the read phase and the stand of a pass of rule %d", between.name, w, v)
		row := blockRowOf(t, database, document)
		if !row.standsAt(version) {
			t.Errorf("%s: the pass left %s at version %s and stand %s, want version %d stated",
				raced, document, standsText(row.version), standsText(row.stand), version)
		}
		if !row.marked || row.rule != w {
			t.Errorf("%s: the stand cleared the mark of rule %d on %s, want it left", raced, w, document)
		}
		if _, written := tickWrites(t, higher); !written[document] || !blockRowOf(t, database, document).clearedAt(version) {
			t.Errorf("%s: a build of rule %d then left the version %d of %s unwritten, want it written", raced, w, version, document)
		}
	}
}
