package docs

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	olderReadWords   = "in the words version one wrote"
	newerReadWords   = "in the words version two wrote"
	olderReadMention = "dispatch://CORE-2"
)

var olderReadCORE2 = refs.Target{Kind: "issue", ID: "CORE-2"}

// olderRead is one case's document: written as version 1 holding the older text, its stored
// state captured, then version 2 uploaded by writer, whose resident room reads version 2. reader
// is a second process on the same database whose first load of the document is the captured one
// (staleFirstLoad).
type olderRead struct {
	database *store.Store
	writer   *Service
	reader   *Service
	loads    *staleFirstLoad
	document string
	// markdown and blocks are version 2 as writer serves it.
	markdown string
	blocks   []model.ArtifactBlock
}

// newOlderRead builds one case. With control, the captured load is taken after the upload, so the
// reader's first load is version 2's own state: the control that the assertions hold for a pass
// that reads the version it indexes.
func newOlderRead(t *testing.T, slug, olderText string, control bool) olderRead {
	t.Helper()
	ctx := context.Background()
	database, writer := blockIndexService(t)
	document := writeIndexedDocument(t, database, writer, slug, olderText)
	settle(t, database, document)
	persisted := NewPgVersioned(database)
	captured := func(want string) LoadedDocument {
		t.Helper()
		loaded, err := persisted.LoadDocument(ctx, document)
		if err != nil {
			t.Fatalf("load the document: %v", err)
		}
		again, err := persisted.LoadDocument(ctx, document)
		if err != nil {
			t.Fatalf("load the document again: %v", err)
		}
		rendered, err := foldLoaded(document, again)
		if err != nil || rendered.read == nil {
			t.Fatalf("the captured load renders as %+v (%v)", rendered.read, err)
		}
		if want == "" && (rendered.read.markdown != "" || len(rendered.read.blocks) != 0) ||
			want != "" && !strings.Contains(rendered.read.markdown, want) {
			t.Fatalf("the captured load renders %q with %d blocks, want %q", rendered.read.markdown, len(rendered.read.blocks), want)
		}
		return loaded
	}
	var older LoadedDocument
	if !control {
		want := ""
		if olderText != "" {
			want = olderReadWords
		}
		older = captured(want)
	}

	uploadDocumentVersion(t, database, writer, document,
		"This paragraph cites "+olderReadMention+" "+newerReadWords+".\n\n"+largeListSuffix(deferredItems))
	if at := blockIndexAt(t, database, document); at != nil && *at >= 2 {
		t.Fatalf("the upload of version 2 indexed its blocks in its request (at %d), want them owed to the block index", *at)
	}
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending where artifact_id = $1`, document).Scan(&pending); err != nil || pending != 0 {
		t.Fatalf("the document has %d pending settlements (%v), want none", pending, err)
	}
	markdown, blocks, err := writer.TextWithBlocks(ctx, document)
	if err != nil || !strings.Contains(markdown, newerReadWords) || strings.Contains(markdown, olderReadWords) {
		t.Fatalf("the writer reads %q (%v), want version 2's text", markdown, err)
	}
	if control {
		older = captured(newerReadWords)
	}

	loads := &staleFirstLoad{VersionedStore: persisted, document: document, stale: older}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = loads, time.Hour
	return olderRead{
		database: database, writer: writer, reader: newSeamService(t, deps), loads: loads,
		document: document, markdown: markdown, blocks: blocks,
	}
}

// documentBlockRows is each document_blocks row of the document: its block id and its excerpt.
func documentBlockRows(t *testing.T, database *store.Store, document string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select block_id, excerpt from document_blocks where artifact_id = $1`, document)
	if err != nil {
		t.Fatalf("read the block rows: %v", err)
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var id, excerpt string
		if err := rows.Scan(&id, &excerpt); err != nil {
			t.Fatalf("scan a block row: %v", err)
		}
		held[id] = excerpt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block rows: %v", err)
	}
	return held
}

func blockIDs(blocks []model.ArtifactBlock) []string {
	ids := make([]string, 0, len(blocks))
	for _, block := range blocks {
		ids = append(ids, block.ID)
	}
	slices.Sort(ids)
	return ids
}

// indexHeld is what the block index holds of a document: its block rows with their excerpts, its
// block references, its mention rows and the version its blocks are indexed at.
type indexHeld struct {
	blocks   map[string]string
	pairs    []blockPair
	mentions map[refs.Target]storedRefRow
	at       *int
}

func indexHeldOf(t *testing.T, database *store.Store, document string) indexHeld {
	t.Helper()
	return indexHeld{
		blocks:   documentBlockRows(t, database, document),
		pairs:    blockPairsOf(t, database, document),
		mentions: readStoredRefs(t, database, document),
		at:       blockIndexAt(t, database, document),
	}
}

// shownMentions is each mention row as text, its pointers read through.
func shownMentions(rows map[refs.Target]storedRefRow) map[refs.Target]string {
	shown := make(map[refs.Target]string, len(rows))
	for target, row := range rows {
		shown[target] = fmt.Sprintf("block %v text %v version %v source_seq %v",
			derefString(row.ExcerptBlockID), derefString(row.ExcerptText), derefInt(row.ExcerptVersion), derefInt64(row.SourceSeq))
	}
	return shown
}

// assertHeldAsBefore fails for each part of what the block index holds of the document that pass
// changed from before.
func (c olderRead) assertHeldAsBefore(t *testing.T, before indexHeld, pass string) {
	t.Helper()
	after := indexHeldOf(t, c.database, c.document)
	if !maps.Equal(after.blocks, before.blocks) {
		t.Errorf("%s changed the block rows from %d rows %v to %d rows %v", pass, len(before.blocks), before.blocks, len(after.blocks), after.blocks)
	}
	if !reflect.DeepEqual(after.pairs, before.pairs) {
		t.Errorf("%s changed the block references from %+v to %+v", pass, before.pairs, after.pairs)
	}
	if !reflect.DeepEqual(after.mentions, before.mentions) {
		t.Errorf("%s changed the mention rows from %v to %v", pass, shownMentions(before.mentions), shownMentions(after.mentions))
	}
	if !reflect.DeepEqual(after.at, before.at) {
		t.Errorf("%s moved the block index from version %v to %v", pass, derefInt(before.at), derefInt(after.at))
	}
}

// assertStillOwed fails unless the block index still lists the document owed at version 2.
func (c olderRead) assertStillOwed(t *testing.T, pass string) {
	t.Helper()
	if at := blockIndexAt(t, c.database, c.document); at != nil && *at >= 2 {
		t.Errorf("after %s the block index stands at %d, want version 2 still owed", pass, *at)
	}
	owed, err := c.reader.owedDocuments(context.Background(), "")
	if err != nil {
		t.Fatalf("list the owed documents: %v", err)
	}
	if !slices.ContainsFunc(owed, func(document owedDocument) bool {
		return document.id == c.document && document.version == 2
	}) {
		t.Errorf("after %s the block index lists %+v owed, want the document at version 2 among them", pass, owed)
	}
}

// assertIndexesVersion2 fails unless the block index holds version 2's state of the document:
// version 2's blocks, none of whose excerpts holds version 1's words, version 2's one block
// reference, and the mention of CORE-2 stamped 2 holding version 2's cut of it.
func (c olderRead) assertIndexesVersion2(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if at := blockIndexAt(t, c.database, c.document); at == nil || *at != 2 {
		t.Fatalf("the block index stands at %v, want 2", derefInt(at))
	}
	held := documentBlockRows(t, c.database, c.document)
	heldIDs := slices.Sorted(maps.Keys(held))
	if want := blockIDs(c.blocks); !slices.Equal(heldIDs, want) {
		t.Errorf("the block index holds version 2 with %d block rows %v, want version 2's %d blocks %v", len(heldIDs), heldIDs, len(want), want)
	}
	for id, excerpt := range held {
		if strings.Contains(excerpt, olderReadWords) {
			t.Errorf("block row %s holds version 1's text %q at version 2", id, excerpt)
		}
	}

	holder := holderOf(t, c.writer, c.document, olderReadMention)
	var pairs []string
	for _, pair := range blockPairsOf(t, c.database, c.document) {
		pairs = append(pairs, pair.BlockID+" "+pair.ToKind+" "+pair.ToID)
	}
	if want := []string{holder + " issue CORE-2"}; !slices.Equal(pairs, want) {
		t.Errorf("the block index holds block references %v, want version 2's %v", pairs, want)
	}

	record, err := refs.ReadIndexedVersion(ctx, c.database.Pool, c.document, 2)
	if err != nil {
		t.Fatalf("read version 2's writer: %v", err)
	}
	mentions := refs.NewReader(ctx, c.database.Pool, record.Writer, "artifact", c.document, c.writer.origins)
	cut := refs.MentionExcerpts(c.markdown, c.blocks, mentions.Mentions(c.markdown), c.writer.origins)[olderReadCORE2]
	if cut.Text == "" || !strings.Contains(cut.Text, newerReadWords) {
		t.Fatalf("version 2 cuts %+v for the mention of CORE-2, want its paragraph", cut)
	}
	row, ok := readStoredRefs(t, c.database, c.document)[olderReadCORE2]
	switch {
	case !ok:
		t.Errorf("the block index left no mention row of CORE-2")
	case row.ExcerptVersion == nil || *row.ExcerptVersion != 2:
		t.Errorf("the mention of CORE-2 stands at version %v, want 2", derefInt(row.ExcerptVersion))
	case row.ExcerptText == nil || *row.ExcerptText != cut.Text || row.ExcerptBlockID == nil || *row.ExcerptBlockID != cut.BlockID:
		t.Errorf("the mention of CORE-2, stamped 2, holds block %v text %q, want version 2's cut: block %s text %q",
			derefString(row.ExcerptBlockID), derefString(row.ExcerptText), cut.BlockID, cut.Text)
	}
}

// A block index pass (indexOwedDocument) and a window pass (windowDocument) each read the document
// the server serves (liveTextWithBlocks) with no transaction held, before the owner lock. Each case
// makes the first such read after version 2 answer version 1's stored state, through the real cold
// read of a second document service on the database whose first load answers a load of version 1
// taken before version 2 existed (staleFirstLoad), as the excerpt reconciliation's same read can
// (TestAnExcerptReadOfAnOlderVersionIsDeferredAndRetriedUntilItCutsTheListedOne). It holds each
// pass to version 2's text: no block row, block reference, excerpt or window of version 2 may come
// from version 1's text (R5, c-block-index). Version 1 is either a paragraph that cites CORE-2 in
// other words, or empty, which renders no text and no blocks, as a document with no stored state
// reads; version 2 cites CORE-2 in a paragraph of its own words and holds a list too long to index
// in its own request, so the block index owes it.
//
// With no settlement pending, the owed-document pass on that read writes nothing and answers
// neither indexed nor live ahead, so its caller remembers nothing and the document stays owed; a
// later tick of the block index, whose read is version 2's, then indexes version 2's state with no
// new version written. With a settlement pending, the read is live ahead, as a document ahead of
// its version is, and nothing is written. The window pass writes the windows version 2's own read
// writes, from the version's stored rendering. A control case of each pass captures the load after
// the upload instead, so its first read is version 2's own state: the owed-document pass indexes it
// in that pass, under the same assertions.
func TestABlockIndexPassWhoseFirstReadIsAnOlderVersionIndexesOnlyTheListedVersionsText(t *testing.T) {
	t.Parallel()
	olders := []struct{ name, text string }{
		{"older text", "This paragraph cites " + olderReadMention + " " + olderReadWords + ".\n"},
		{"empty older version", ""},
	}
	for _, older := range olders {
		t.Run("indexOwedDocument/"+older.name, func(t *testing.T) {
			t.Parallel()
			indexAfterAnOlderRead(t, older.text)
		})
		t.Run("indexOwedDocument with a settlement pending/"+older.name, func(t *testing.T) {
			t.Parallel()
			leaveLiveAheadAfterAnOlderRead(t, older.text)
		})
		t.Run("windowDocument/"+older.name, func(t *testing.T) {
			t.Parallel()
			windowAfterARead(t, older.text, false)
		})
	}
	t.Run("indexOwedDocument/control, first read is version 2", func(t *testing.T) {
		t.Parallel()
		indexFromTheListedVersionsRead(t, olders[0].text)
	})
	t.Run("windowDocument/control, first read is version 2", func(t *testing.T) {
		t.Parallel()
		windowAfterARead(t, olders[0].text, true)
	})
}

// indexAfterAnOlderRead is the owed-document pass with no settlement pending whose first read is
// version 1's: it writes nothing and leaves the document owed, and a later tick indexes version 2.
func indexAfterAnOlderRead(t *testing.T, olderText string) {
	ctx := context.Background()
	c := newOlderRead(t, "older-read-index", olderText, false)
	before := indexHeldOf(t, c.database, c.document)
	indexed, liveAhead, err := c.reader.indexOwedDocument(ctx, owedDocument{id: c.document, version: 2}, nil)
	if err != nil {
		t.Fatalf("index the owed document: %v", err)
	}
	if reads := c.loads.documentLoads(); reads != 1 {
		t.Fatalf("the pass loaded the document %d times, want once, through the captured load of version 1", reads)
	}
	if indexed || liveAhead {
		t.Fatalf("the pass on a read of version 1 with no settlement pending answered indexed=%v liveAhead=%v, want neither", indexed, liveAhead)
	}
	c.assertHeldAsBefore(t, before, "the pass on a read of version 1")
	c.assertStillOwed(t, "the pass on a read of version 1")

	ticks := 0
	for at := blockIndexAt(t, c.database, c.document); at == nil || *at != 2; at = blockIndexAt(t, c.database, c.document) {
		if ticks == 3 {
			t.Fatalf("after %d ticks of the block index its blocks stand at %v, want 2", ticks, derefInt(at))
		}
		reconcileBlockIndex(t, c.reader, "")
		ticks++
	}
	var latest int
	if err := c.database.Pool.QueryRow(ctx,
		`select max(number) from artifact_versions where artifact_id = $1`, c.document).Scan(&latest); err != nil || latest != 2 {
		t.Fatalf("after the block index's ticks the latest version is %d (%v), want 2: no new version written", latest, err)
	}
	c.assertIndexesVersion2(t)
}

// leaveLiveAheadAfterAnOlderRead is the owed-document pass with a settlement pending whose first
// read is version 1's: it answers live ahead and writes nothing.
func leaveLiveAheadAfterAnOlderRead(t *testing.T, olderText string) {
	ctx := context.Background()
	c := newOlderRead(t, "older-read-pending", olderText, false)
	document := owedDocument{id: c.document, version: 2}
	if err := c.database.Pool.QueryRow(ctx,
		`insert into doc_settlements_pending (artifact_id) values ($1) returning marked_at`, c.document).Scan(&document.markedAt); err != nil {
		t.Fatalf("mark the document's settlement pending: %v", err)
	}
	before := indexHeldOf(t, c.database, c.document)
	indexed, liveAhead, err := c.reader.indexOwedDocument(ctx, document, nil)
	if err != nil {
		t.Fatalf("index the owed document: %v", err)
	}
	if reads := c.loads.documentLoads(); reads != 1 {
		t.Fatalf("the pass loaded the document %d times, want once, through the captured load of version 1", reads)
	}
	if indexed || !liveAhead {
		t.Fatalf("the pass on a read of version 1 with a settlement pending answered indexed=%v liveAhead=%v, want live ahead alone", indexed, liveAhead)
	}
	c.assertHeldAsBefore(t, before, "the pass on a read of version 1")
	c.assertStillOwed(t, "the pass on a read of version 1")
}

// indexFromTheListedVersionsRead is the control of indexAfterAnOlderRead: the first read is
// version 2's own state, and the first pass indexes it.
func indexFromTheListedVersionsRead(t *testing.T, olderText string) {
	ctx := context.Background()
	c := newOlderRead(t, "older-read-index", olderText, true)
	indexed, liveAhead, err := c.reader.indexOwedDocument(ctx, owedDocument{id: c.document, version: 2}, nil)
	if err != nil {
		t.Fatalf("index the owed document: %v", err)
	}
	if reads := c.loads.documentLoads(); reads != 1 {
		t.Fatalf("the pass loaded the document %d times, want once, through the captured load of version 2", reads)
	}
	if !indexed || liveAhead {
		t.Fatalf("the pass on a read of version 2 answered indexed=%v liveAhead=%v, want indexed alone", indexed, liveAhead)
	}
	c.assertIndexesVersion2(t)
}

// windowAfterARead is the window pass whose first read is version 1's, or with control version
// 2's own, after the writer indexed version 2: its windows are the ones version 2's own read writes.
func windowAfterARead(t *testing.T, olderText string, control bool) {
	ctx := context.Background()
	c := newOlderRead(t, "older-read-windows", olderText, control)
	// The writer indexes version 2 first, from its own read of version 2, so the block index the
	// windows take their ids from stands for version 2.
	if indexed, _, err := c.writer.indexOwedDocument(ctx, owedDocument{id: c.document, version: 2}, nil); err != nil || !indexed {
		t.Fatalf("the writer's index of version 2: indexed=%v (%v), want indexed", indexed, err)
	}
	if _, err := c.reader.windowDocument(ctx, c.document); err != nil {
		t.Fatalf("window the document from the captured read: %v", err)
	}
	if reads := c.loads.documentLoads(); reads != 1 {
		t.Fatalf("the window pass loaded the document %d times, want once, through the captured load", reads)
	}
	gotCovers := windowsOf(t, c.database, refs.DocumentWindowKind, c.document)
	gotTexts := windowTextsOf(t, c.database, refs.DocumentWindowKind, c.document)
	// The windows version 2 holds: the writer's own pass, from its read of version 2.
	if _, err := c.writer.windowDocument(ctx, c.document); err != nil {
		t.Fatalf("window the document from version 2: %v", err)
	}
	wantCovers := windowsOf(t, c.database, refs.DocumentWindowKind, c.document)
	wantTexts := windowTextsOf(t, c.database, refs.DocumentWindowKind, c.document)
	if !reflect.DeepEqual(gotCovers, wantCovers) {
		t.Errorf("the window pass on the captured read wrote windows covering %v, want version 2's %v", gotCovers, wantCovers)
	}
	if !reflect.DeepEqual(gotTexts, wantTexts) {
		t.Errorf("the window pass on the captured read wrote window texts %q, want version 2's %q", gotTexts, wantTexts)
	}
	for id, text := range gotTexts {
		if strings.Contains(text, olderReadWords) {
			t.Errorf("window %s holds version 1's text %q", id, text)
		}
	}
}

func derefInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func derefInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func derefString(v *string) any {
	if v == nil {
		return nil
	}
	return *v
}

// A retired document's typing that a save kept, versioning nothing
// (TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion), leaves the document's stored
// state ahead of its latest version with no settlement pending, and no later save writes a version
// of it. Owed a block index then - the census's batch mark (graphcensus.BlockBatchMarkStatement)
// marks it as it marks any document - the block index must not index the typing, which no version
// holds, as the latest version's text, and must not hold the document owed for ever either: no read
// of it will ever be that version's text, so a pass that waits for one keeps it in the backlog that
// every tick and the census report (owed_documents, oldest_owed_at) and reads it again on every
// tick. After three ticks the document is no longer listed owed, neither the tick nor the census's
// backlog reader (refs.OwedBlockIndexDebts) counts a debt, no new version was written, and no block
// row holds the typing. The test reads that the census's mark was written, and not that the
// document is listed, since a build may leave a retired document out of its listing.
func TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheBlockIndexBacklog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const typed = "Typed as the document is retired."
	database, service := blockIndexService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	document := writeIndexedDocument(t, database, service, "retired-typing", "First paragraph cites "+olderReadMention+".\n")
	settle(t, database, document)
	if at := blockIndexAt(t, database, document); at == nil || *at != 1 {
		t.Fatalf("version 1's block index stands at %v, want 1", at)
	}

	browserReplaceText(t, service, document, "First paragraph cites "+olderReadMention+".\n\n"+typed+"\n", alice)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, document, alice, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	settleCurrentGeneration(t, service, document)
	versions := func() (count int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, document).Scan(&count); err != nil {
			t.Fatalf("count the versions: %v", err)
		}
		return count
	}
	var pending int
	if err := database.Pool.QueryRow(ctx, `select count(*) from doc_settlements_pending where artifact_id = $1`, document).Scan(&pending); err != nil {
		t.Fatalf("read the pending settlement: %v", err)
	}
	live, _, err := service.TextWithBlocks(ctx, document)
	if err != nil || !strings.Contains(live, typed) || versions() != 1 || pending != 0 {
		t.Fatalf("after the retired save: %d version(s), %d pending settlement(s), live text %q (%v); want 1 version, none pending and the typing kept",
			versions(), pending, live, err)
	}

	if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, []string{document}, service.markingRule); err != nil {
		t.Fatalf("mark the document owed a block index: %v", err)
	}
	var marked bool
	if err := database.Pool.QueryRow(ctx, `select store_owed_at is not null from document_block_versions where artifact_id = $1`, document).Scan(&marked); err != nil || !marked {
		t.Fatalf("the census's mark left %s with no owed mark (%v): this test proves nothing", document, err)
	}
	var tick BlockIndexTick
	for range 3 {
		tick = reconcileBlockIndex(t, service, "")
	}
	var debts int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (`+refs.OwedBlockIndexDebts+`) owed`, service.markingRule).Scan(&debts); err != nil {
		t.Fatalf("read the census's backlog: %v", err)
	}
	if listed(t, service, document) || tick.OwedDocuments != 0 || debts != 0 {
		t.Errorf("after three ticks the retired document is still owed a block index (listed: %v, the tick's owed_documents=%d, live_ahead=%d, the census's debts=%d): no read of it is its latest version's text, so it stays in the backlog for ever",
			listed(t, service, document), tick.OwedDocuments, tick.LiveAhead, debts)
	}
	if got := versions(); got != 1 {
		t.Errorf("the block index left %d versions, want the 1 the document held", got)
	}
	for id, excerpt := range documentBlockRows(t, database, document) {
		if strings.Contains(excerpt, typed) {
			t.Errorf("block row %s holds the typing no version holds, indexed as version 1's: %q", id, excerpt)
		}
	}
}
