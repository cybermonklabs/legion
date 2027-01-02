//go:build testhooks

package docs

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	spacedToday  = "First paragraph.\n\n- alpha\n- beta\n\n| Name | Value |\n| --- | --- |\n| one two | 3 |\n"
	spacedBlocks = 5
	spacedOlder  = "First paragraph.\n\n- alpha\n\n- beta\n\n| Name | Value |\n| --- | --- |\n| one  two | 3 |\n"

	versionOfAnOlderRenderer = `update artifact_versions set renderer_version = 10,
			doc_update_version = (select max(version) from doc_updates where artifact_id = $1)
		where artifact_id = $1`
	laterChangeOfContent = `insert into doc_updates (artifact_id, version, update, content_changed)
		select artifact_id, version + 1, update, true from doc_updates where artifact_id = $1 order by version desc limit 1`
)

func storeSpacedOlder(t *testing.T, database *store.Store, document string) {
	t.Helper()
	respellLatestVersion(t, database, document, spacedOlder, 10)
	if _, err := database.Pool.Exec(t.Context(), versionOfAnOlderRenderer, document); err != nil {
		t.Fatal(err)
	}
}

// TestTheWindowsTakeTheLiveBlocksOfADocumentWithNoChangeOfContentSinceItsVersion: an older renderer wrote the version's
// list and table with other blank space, so neither is found by its text.
func TestTheWindowsTakeTheLiveBlocksOfADocumentWithNoChangeOfContentSinceItsVersion(t *testing.T) {
	t.Parallel()
	for name, changed := range map[string]bool{"no change": false, "a later change of content": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database, writer := blockIndexService(t)
			document := writeIndexedDocument(t, database, writer, "spaced", spacedToday)
			settle(t, database, document)
			storeSpacedOlder(t, database, document)
			if changed {
				if _, err := database.Pool.Exec(t.Context(), laterChangeOfContent, document); err != nil {
					t.Fatal(err)
				}
			}
			reader := blockIndexProcess(t, database, "spaced-reader")
			if windowed, err := reader.windowDocument(t.Context(), document); err != nil || !windowed {
				t.Fatalf("the window pass answered %t, %v", windowed, err)
			}
			if !changed {
				requireEveryBlockCovered(t, reader, document, spacedBlocks)
				return
			}
			_, blocks, err := reader.TextWithBlocks(t.Context(), document)
			if err != nil {
				t.Fatal(err)
			}
			covered := coveredBlocks(t, database, document)
			for _, block := range blocks {
				if differs := block.Type == "bullet_list" || block.Type == "table"; slices.Contains(covered, block.ID) == differs {
					t.Errorf("the windows cover %q, and the %s %q holds a text of its version %t", covered, block.Type, block.ID, !differs)
				}
			}
		})
	}
}

// TestTheWindowPassWaitsForTheRoomOfAnUnchangedDocument: the text that an open room gives can hold an edit that is not
// stored yet, so it cannot place the list and the table. Windows written without them, with the marker gone, would stay so.
func TestTheWindowPassWaitsForTheRoomOfAnUnchangedDocument(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	holdRoomsResident(t, service)
	document := writeIndexedDocument(t, database, service, "held", spacedToday)
	settle(t, database, document)
	passWindows(t, service, document, "before the room opens")
	requireEveryBlockCovered(t, service, document, spacedBlocks)
	storeSpacedOlder(t, database, document)
	newRoomPeer(t, service, document, 1, reuseAlice, nil)
	if _, err := database.Pool.Exec(t.Context(), `update document_block_versions set windows_owed_at = now() where artifact_id = $1`, document); err != nil {
		t.Fatal(err)
	}

	windowed, err := service.windowDocument(t.Context(), document)
	if owed := owesWindows(t, database, document); err != nil || windowed || !owed {
		t.Errorf("beside the open room the pass answered %t, %v and left the document owed %t, want it owed and not windowed", windowed, err, owed)
	}
	requireEveryBlockCovered(t, service, document, spacedBlocks)
	if err := service.Evict(t.Context(), document); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	passWindows(t, service, document, "after the room closed")
	requireEveryBlockCovered(t, service, document, spacedBlocks)
}

type beforeTheOwnerLock struct{ act func() }

func (b beforeTheOwnerLock) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, store.OwnerLockStatement) {
		b.act()
	}
	return ctx
}

func (beforeTheOwnerLock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b beforeTheOwnerLock) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		b.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL})
	}
	return ctx
}

func (beforeTheOwnerLock) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (beforeTheOwnerLock) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// TestTheWindowPassReadsAnUnchangedDocumentAgainThatAnEditReachesBeforeItsLock: the pass judges the document before it
// takes the lock of its owner, so only the stamp under the lock shows an edit that came in between.
func TestTheWindowPassReadsAnUnchangedDocumentAgainThatAnEditReachesBeforeItsLock(t *testing.T) {
	t.Parallel()
	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, "edited-before-the-lock", spacedToday)
	settle(t, database, document)
	passWindows(t, writer, document, "before the older version")
	storeSpacedOlder(t, database, document)
	if _, err := database.Pool.Exec(t.Context(), `update document_block_versions set windows_owed_at = now() where artifact_id = $1`, document); err != nil {
		t.Fatal(err)
	}
	var edits int
	edit := beforeTheOwnerLock{act: func() {
		if edits++; edits > 1 {
			return
		}
		if _, err := database.Pool.Exec(t.Context(), laterChangeOfContent, document); err != nil {
			t.Errorf("store the edit: %v", err)
		}
	}}
	reader := blockIndexProcess(t, storetest.Reopened(t, database, func(config *pgxpool.Config) { config.ConnConfig.Tracer = edit }), "edited-reader")
	windowed, err := reader.windowDocument(t.Context(), document)
	if owed := owesWindows(t, database, document); edits != 1 || err != nil || windowed || !owed {
		t.Errorf("after %d edits before its lock the pass answered %t, %v and left the document owed %t, want one edit and the document owed", edits, windowed, err, owed)
	}
	requireEveryBlockCovered(t, writer, document, spacedBlocks)
}

func TestTheBlockIndexTakesADocumentWithNoChangeOfContentSinceItsVersion(t *testing.T) {
	t.Parallel()
	const (
		today            = ":::callout{#way kind=\"note\" title=\"The way&#xA;C:\\temp\"}\nTake it.\n:::\n\nAnother paragraph.\n"
		older            = ":::callout{#way kind=\"note\" title=\"The way\\nC:\\\\temp\"}\nTake it.\n:::\n\nAnother paragraph.\n"
		bare             = "First [one] paragraph.\n\nSecond [two] paragraph.\n\nThird paragraph.\n"
		bothSpellings    = "First \\[one] paragraph.\n\nSecond [two] paragraph.\n\nThird paragraph.\n"
		laterUpdateAlone = `insert into doc_updates (artifact_id, version, update, content_changed)
			select artifact_id, version + 1, update, false from doc_updates where artifact_id = $1 order by version desc limit 1`
	)
	for _, c := range []struct {
		name     string
		codec    doctext.Codec
		today    string
		stored   string
		renderer int
		change   string
		opened   bool
		indexed  bool
	}{
		{name: "a field that an older build wrote in another way", stored: older, renderer: 10, indexed: true},
		{name: "a text of this build that reads back in another way", stored: older, renderer: pmdoc.RendererVersion},
		{name: "a later update that changed no content", stored: older, renderer: 10, change: laterUpdateAlone, indexed: true},
		{name: "a later update that changed the content", stored: older, renderer: 10, change: laterChangeOfContent},
		{name: "a document cut back to before its version", stored: older, renderer: 10,
			change: `update artifact_versions set doc_update_version = doc_update_version + 1 where artifact_id = $1`},
		{name: "a document that an open room answers", stored: older, renderer: 10, opened: true,
			change: `with unchanged as (update doc_updates set content_changed = false where artifact_id = $1)
				update artifact_versions set doc_update_version = 0 where artifact_id = $1`},
		{name: "a text of the editor that reads back in another way", stored: older, renderer: doctext.EditorWriter, indexed: true},
		{name: "a text of the Go code that the editor reads back in another way", codec: doctexttest.Respelled(), stored: older, renderer: pmdoc.RendererVersion, indexed: true},
		{name: "a text of the editor that the editor reads back in another way", codec: doctexttest.Respelled(), stored: older, renderer: doctext.EditorWriter},
		{name: "a document in both spellings that the editor wrote last", today: bare, stored: bothSpellings, renderer: doctext.EditorWriter, indexed: true},
		{name: "a document in both spellings that the Go code wrote last", today: bare, stored: bothSpellings, renderer: pmdoc.RendererVersion, indexed: true},
		{name: "a document in both spellings that the editor wrote last, read by it", codec: doctexttest.Respelled(), today: bare, stored: bothSpellings, renderer: doctext.EditorWriter, indexed: true},
		{name: "a document in both spellings that the Go code wrote last, read by the editor", codec: doctexttest.Respelled(), today: bare, stored: bothSpellings, renderer: pmdoc.RendererVersion, indexed: true},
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
			if c.codec != nil {
				service.codec = c.codec
			}
			document := createIssueDocument(t, database, 1, "# First")
			seedSettledDocument(t, service, document, cmp.Or(c.today, today))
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
			var blocks, placed, versions int
			var stored string
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from document_blocks where artifact_id = $1),
				       (select count(position) from document_blocks where artifact_id = $1),
				       (select max(number) from artifact_versions where artifact_id = $1),
				       (select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1)
			`, document).Scan(&blocks, &placed, &versions, &stored); err != nil {
				t.Fatalf("read the document's blocks: %v", err)
			}
			if blocks < 3 || placed != map[bool]int{true: blocks}[c.indexed] {
				t.Errorf("%d of the document's %d blocks have a position, want all of them: %v", placed, blocks, c.indexed)
			}
			if versions != version || stored != c.stored {
				t.Errorf("the newest version is %d with %q, want version %d with the stored text", versions, stored, version)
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
