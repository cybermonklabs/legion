//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestTheBlockIndexTakesADocumentWithNoChangeOfContentSinceItsVersion(t *testing.T) {
	t.Parallel()
	const (
		today = ":::callout{#way kind=\"note\" title=\"The way&#xA;C:\\temp\"}\nTake it.\n:::\n\nAnother paragraph.\n"
		older = ":::callout{#way kind=\"note\" title=\"The way\\nC:\\\\temp\"}\nTake it.\n:::\n\nAnother paragraph.\n"
		again = `insert into doc_updates (artifact_id, version, update, content_changed)
			select artifact_id, version + 1, update, `
		newest = ` from doc_updates where artifact_id = $1 order by version desc limit 1`
	)
	for _, c := range []struct {
		name     string
		stored   string
		renderer int
		change   string
		opened   bool
		indexed  bool
	}{
		{name: "a field that an older build wrote in another way", stored: older, renderer: 10, indexed: true},
		{name: "a text of this build that reads back in another way", stored: older, renderer: pmdoc.RendererVersion},
		{name: "a later update that changed no content", stored: older, renderer: 10, change: again + `false` + newest, indexed: true},
		{name: "a later update that changed the content", stored: older, renderer: 10, change: again + `true` + newest},
		{name: "a document cut back to before its version", stored: older, renderer: 10,
			change: `update artifact_versions set doc_update_version = doc_update_version + 1 where artifact_id = $1`},
		{name: "a document that an open room answers", stored: older, renderer: 10, opened: true,
			change: `with unchanged as (update doc_updates set content_changed = false where artifact_id = $1)
				update artifact_versions set doc_update_version = 0 where artifact_id = $1`},
		{name: "a text of a newer build that reads back in another way", stored: older, renderer: pmdoc.RendererVersion + 1},
		{name: "a text that this build cannot read, with no schema declared", stored: older + "\n:::future_block{#later}\nBody.\n:::\n", renderer: 10},
		{name: "a version of a newer build whose schema this build does not read", stored: older, renderer: 10,
			change: fmt.Sprintf(`insert into artifact_version_forms (version_id, schema_version)
				select id, %d from artifact_versions where artifact_id = $1 order by number desc limit 1
				on conflict (version_id) do update set schema_version = excluded.schema_version`, pmdoc.SchemaVersion()+1)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			service := newTestServiceOn(t, database)
			service.settle = time.Hour
			document := createIssueDocument(t, database, 1, "# First")
			seedSettledDocument(t, service, document, today)
			if !c.opened {
				if err := service.Evict(ctx, document); err != nil {
					t.Fatalf("close the document's room: %v", err)
				}
			}
			var version int
			if err := database.Pool.QueryRow(ctx, `
				update artifact_versions set markdown = $2, renderer_version = $3
				where artifact_id = $1 and number = (select max(number) from artifact_versions where artifact_id = $1)
				returning number
			`, document, c.stored, c.renderer).Scan(&version); err != nil {
				t.Fatalf("store the version's text as another build wrote it: %v", err)
			}
			for _, statement := range []string{
				`update document_block_versions set version = null where artifact_id = $1`,
				`update document_blocks set position = null where artifact_id = $1`,
				c.change,
			} {
				if statement == "" {
					continue
				}
				if _, err := database.Pool.Exec(ctx, statement, document); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}

			indexed, liveAhead, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: version}, nil)
			if err != nil || liveAhead || indexed != c.indexed {
				t.Fatalf("the block index answers indexed=%v liveAhead=%v (%v), want indexed=%v", indexed, liveAhead, err, c.indexed)
			}
			if at := blockIndexAt(t, database, document); (at != nil && *at == version) != c.indexed {
				t.Errorf("the block index stands at version %v, want version %d to be indexed: %v", derefOrNil(at), version, c.indexed)
			}
			rendered, _, err := service.indexedDocument(ctx, document)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			want := excerptReadMismatch
			if c.indexed {
				want = excerptRecorded
			}
			if recorded, err := service.recordReconciledExcerpts(ctx, refs.ExcerptDrift{FromID: document, Version: version}, nil,
				&rendered.markdown, rendered.loaded, pmdoc.ServedSchema()); err != nil || recorded != want {
				t.Errorf("the record of the document's excerpts answers %v (%v), want %v", recorded, err, want)
			}
			var blocks, placed, newest int
			var stored string
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from document_blocks where artifact_id = $1),
				       (select count(position) from document_blocks where artifact_id = $1),
				       (select max(number) from artifact_versions where artifact_id = $1),
				       (select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1)
			`, document).Scan(&blocks, &placed, &newest, &stored); err != nil {
				t.Fatalf("read the document's blocks: %v", err)
			}
			if blocks < 3 || placed != map[bool]int{true: blocks}[c.indexed] {
				t.Errorf("%d of the document's %d blocks have a position, want all of them: %v", placed, blocks, c.indexed)
			}
			if newest != version || stored != c.stored {
				t.Errorf("the newest version is %d with %q, want version %d with the stored text", newest, stored, version)
			}
		})
	}
}

func TestAPassEndsBeforeTheBatchAfterAnEditOfADocumentThatAnOlderBuildWrote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, service := batchService(t)
	d := newBatchedDocument(t, database, service, "older-text", ":::callout{#way kind=\"note\" title=\"The way&#xA;C:\\temp\"}\nTake it.\n:::\n\nAnother paragraph.\n")
	service.blockBatchSize = 1
	if err := service.Evict(ctx, d.id); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update artifact_versions set markdown = $2, renderer_version = 10,
			doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
		where artifact_id = $1`,
		d.id, ":::callout{#way kind=\"note\" title=\"The way\\nC:\\\\temp\"}\nTake it.\n:::\n\nAnother paragraph.\n"); err != nil {
		t.Fatalf("store the version's text as an older build wrote it: %v", err)
	}
	indexed := func() []indexedBlock {
		blocks, err := indexedBlocks(ctx, database.Pool, d.id)
		if err != nil {
			t.Fatalf("read the indexed blocks: %v", err)
		}
		slices.SortFunc(blocks, func(a, b indexedBlock) int { return strings.Compare(a.id, b.id) })
		return blocks
	}
	var before []indexedBlock
	d.between = func() error {
		before = indexed()
		_, err := database.Pool.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed)
			select artifact_id, version + 1, update, true from doc_updates where artifact_id = $1 order by version desc limit 1
		`, d.id)
		return err
	}
	if ended, err := d.run(ctx, time.Minute); err != nil || ended || d.batches != 1 {
		t.Fatalf("the pass answered indexed=%t (%v) after %d batches, want it to end after the first, since an edit changed the document", ended, err, d.batches)
	}
	if len(before) == 0 {
		t.Fatal("the first batch wrote no block: this test proves nothing")
	}
	if after := indexed(); !slices.Equal(after, before) {
		t.Errorf("the pass left the blocks %v, want those of its first batch, %v", after, before)
	}
	if at := blockIndexAt(t, database, d.id); at != nil && *at == d.newest().number {
		t.Errorf("the index stands at version %d, want the document still owed", *at)
	}
}

func TestAnOlderVersionsTextIsParsedOnce(t *testing.T) {
	t.Parallel()
	const unreadable = ":::future_block{#later}\nBody.\n:::\n"
	renderer := 10
	reading := &versionReading{Stored: versions.Stored{Text: "First.\n", RendererVersion: &renderer}}
	if reading.holds("Second.\n") {
		t.Fatal("the text holds another document's rendering")
	}
	reading.Text = unreadable
	if !reading.parses() {
		t.Error("the text was parsed again after the comparison had parsed it")
	}
	if (&versionReading{Stored: versions.Stored{Text: unreadable, RendererVersion: &renderer}}).parses() {
		t.Error("a text that this build cannot read parses, where no comparison has parsed it")
	}
}
