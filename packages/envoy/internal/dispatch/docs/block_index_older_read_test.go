package docs

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
// block texts, its block references, its mention rows and the version its blocks are indexed at.
type indexHeld struct {
	blocks   map[string]string
	texts    []string
	pairs    []blockPair
	mentions map[refs.Target]storedRefRow
	at       *int
}

func indexHeldOf(t *testing.T, database *store.Store, document string) indexHeld {
	t.Helper()
	return indexHeld{
		blocks:   documentBlockRows(t, database, document),
		texts:    blockTextsOf(t, database, document),
		pairs:    blockPairsOf(t, database, document),
		mentions: readStoredRefs(t, database, document),
		at:       blockIndexAt(t, database, document),
	}
}

// blockTextsOf is each document_block_texts row of the document as text, in key order: the block,
// the version and the block's text there, null where the version deleted the block.
func blockTextsOf(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('%s at version %s: %s', block_id, version, coalesce(quote_literal(text), 'null'))
		from document_block_texts where artifact_id = $1 order by block_id, version
	`, document)
	if err != nil {
		t.Fatalf("read the block texts: %v", err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the block texts: %v", err)
	}
	return texts
}

// shownMentions is each mention row as text, its pointers read through.
func shownMentions(rows map[refs.Target]storedRefRow) map[refs.Target]string {
	shown := make(map[refs.Target]string, len(rows))
	for target, row := range rows {
		shown[target] = fmt.Sprintf("block %v text %v version %v source_seq %v",
			derefOrNil(row.ExcerptBlockID), derefOrNil(row.ExcerptText), derefOrNil(row.ExcerptVersion), derefOrNil(row.SourceSeq))
	}
	return shown
}

// assertSameIndex fails for each of the block rows, block texts, block references and mention rows
// the block index holds of a document (indexHeld) that pass changed from before to after, leaving
// out the version its blocks are indexed at. Each failure names the rows as whose: "the", or a
// document's name with its "'s".
func assertSameIndex(t *testing.T, before, after indexHeld, pass, whose string) {
	t.Helper()
	if !maps.Equal(after.blocks, before.blocks) {
		t.Errorf("%s changed %s block rows from %d rows %v to %d rows %v", pass, whose, len(before.blocks), before.blocks, len(after.blocks), after.blocks)
	}
	if !slices.Equal(after.texts, before.texts) {
		t.Errorf("%s changed %s block texts from %q to %q", pass, whose, before.texts, after.texts)
	}
	if !reflect.DeepEqual(after.pairs, before.pairs) {
		t.Errorf("%s changed %s block references from %+v to %+v", pass, whose, before.pairs, after.pairs)
	}
	if !reflect.DeepEqual(after.mentions, before.mentions) {
		t.Errorf("%s changed %s mention rows from %v to %v", pass, whose, shownMentions(before.mentions), shownMentions(after.mentions))
	}
}

// assertHeldAsBefore fails for each part of what the block index holds of the document that pass
// changed from before.
func (c olderRead) assertHeldAsBefore(t *testing.T, before indexHeld, pass string) {
	t.Helper()
	assertIndexHeldAsBefore(t, c.database, c.document, before, pass, "the")
}

// assertIndexHeldAsBefore fails for each part of what the block index holds of document
// (indexHeld) that pass changed from before, the version its blocks are indexed at included. Each
// failure names the rows as whose: "the", or a document's name with its "'s".
func assertIndexHeldAsBefore(t *testing.T, database *store.Store, document string, before indexHeld, pass, whose string) {
	t.Helper()
	after := indexHeldOf(t, database, document)
	assertSameIndex(t, before, after, pass, whose)
	if !reflect.DeepEqual(after.at, before.at) {
		t.Errorf("%s moved %s block index from version %v to %v", pass, whose, derefOrNil(before.at), derefOrNil(after.at))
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
		t.Fatalf("the block index stands at %v, want 2", derefOrNil(at))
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
		t.Errorf("the mention of CORE-2 stands at version %v, want 2", derefOrNil(row.ExcerptVersion))
	case row.ExcerptText == nil || *row.ExcerptText != cut.Text || row.ExcerptBlockID == nil || *row.ExcerptBlockID != cut.BlockID:
		t.Errorf("the mention of CORE-2, stamped 2, holds block %v text %q, want version 2's cut: block %s text %q",
			derefOrNil(row.ExcerptBlockID), derefOrNil(row.ExcerptText), cut.BlockID, cut.Text)
	}
}

// A block index pass (indexOwedDocument) and a window pass (windowDocument) each read the document
// the server serves (textWithBlocksAndState) with no transaction held, before the owner lock. Each
// case makes the first such read after version 2 answer version 1's stored state, through the real
// cold read of a second document service on the database whose first load answers a load of
// version 1 taken before version 2 existed (staleFirstLoad), as the excerpt reconciliation's same
// read can (TestAnExcerptReadOfAnOlderVersionIsDeferredAndRetriedUntilItCutsTheListedOne). It
// holds each pass to version 2's text: no block row, block reference, excerpt or window of version
// 2 may come from version 1's text. Version 1 is either a paragraph that cites
// CORE-2 in other words, or empty, which renders no text and no blocks, as a document with no
// stored state reads; version 2 cites CORE-2 in a paragraph of its own words and holds a list too
// long to index in its own request, so the block index owes it.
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
			t.Fatalf("after %d ticks of the block index its blocks stand at %v, want 2", ticks, derefOrNil(at))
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

// derefOrNil is what v points at, or nil for a nil v, so a value prints and compares as the value.
func derefOrNil[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

// A retired document is left out of the block index's owed-document pass, which writes nothing for
// it; the window pass windows a retired document that holds block rows or an indexed version, from
// its latest version (windowDocument), and settles the window marker of one with neither, writing
// nothing else for it. A retired document's typing that a save kept, versioning nothing
// (TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion), leaves the document's stored
// state ahead of its latest version with no settlement pending, and no later save writes a version
// of it, so no read of it need ever be that version's text; and an index of a read that is would
// write its block references and mention rows again under this build's reading of the forms. Owed
// a block index all the same - the census's batch mark (graphcensus.BlockBatchMarkStatement) marks
// it as it marks any document, and a version no pass indexed leaves it owed - such a document is
// listed by no pass, counted by no reader of the backlog (owed_documents and oldest_owed_at, which
// the tick reports, and refs.OwedBlockIndexDebts, which the census reports) and indexed by none:
// its block rows, block texts, block references and mention rows stay as they were before its
// retirement, so each block of version 1 still answers its pinned read (`#<block>@v1`,
// refs.BlockTextAt, which api's blockReferenceNode answers with) with its text; and its
// document_block_versions row states no version, keeps its stand and the mark it holds, and may
// take a debt (a null version or a mark), which no reader counts. Its rows of the forms queues
// are settled with no index.
//
// Eight documents are retired, and seven of them cite CORE-2 in a version 1 the block index
// indexed. Two keep typing a save kept at their retirement (retireKeepingTyping), and each holds
// the census's mark and a row of the forms queue (refs_forms_owed): the first, whose windows are
// recorded too, and the second, whose version 2, a list too long to index in its own request
// (deferredItems), is left owed. The other five are retired with no typing, so a read of each is
// its latest version's text: the third holds the census's mark and owes nothing else; the fourth
// holds a version 2 of version 1's text that no pass indexed (nextVersionRow), written as a build
// without the block index writes one, which owes it to the forms queue too; the fifth holds a row
// of the forms queue, as a version an older build indexed without the forms this build reads
// leaves it; the sixth holds a row of the store forms queue (refs_store_forms_owed); and the
// seventh holds a version 2 as the fourth does, and is retired after the tick's listing
// (owedDocuments) lists it and before the pass for it (indexOwedDocument) takes its owner's lock,
// and that pass writes nothing. The eighth holds no block row and no indexed version, as a build
// without the block index leaves a document it wrote (createOwedDocument), and its window marker
// (windows_owed_at) is set: the window listing lists it (refs.DocumentsOwedWindows), and after one
// window pass (windowDocument) the listing does not list it, its marker is settled, no window row
// of it is written or deleted, its embedding_window_states row is as it was, and nothing else of it
// changes - its document_block_versions row apart from the marker, its block rows, block texts,
// block references and mention rows. To the end of the test it stays settled, with no window
// written, its row taking at most a debt, as each retired document's may.
//
// The forms duty's passes (formsDutyPass) settle each row of the forms queues as gone, with the
// row the settle of a forms queue's row relays into the decisions and the store forms queues
// (migrations 20261126040100 and 20261206140100), with no index and without owing the document a
// block index - the document_block_versions row is unchanged. After three ticks of the block index
// and the window pass (windowDocument), no document is listed owed, neither the tick nor the
// census's backlog reader counts a debt, no version was written, no version after version 1 is
// indexed, no row - a block's text, a block row's excerpt, a mention's excerpt or a window - holds
// the typing, and each document is held as above (retiredDocument.assertKept). The forms rows stay
// settled over the ticks, and a later forms pass over rows a write owes again settles them,
// neither owing the block index again - the document_block_versions row is unchanged - nor
// changing what is recorded. The test reads that the census's mark was written, and not that the
// document is listed, since this build leaves a retired document out of its listing.
func TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheBlockIndexBacklog(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const typed = "Typed as the document is retired."
	const first = "First paragraph cites " + olderReadMention + ".\n"
	database, service := blockIndexService(t)

	windowed := writeIndexedDocument(t, database, service, "retired-typing", first)
	settle(t, database, windowed)
	if _, err := service.windowDocument(ctx, windowed); err != nil {
		t.Fatalf("window the first document's version 1: %v", err)
	}
	if windows := windowTextsOf(t, database, refs.DocumentWindowKind, windowed); len(windows) == 0 {
		t.Fatalf("the window pass recorded no window of the first document's version 1: this test proves nothing of its windows")
	}
	unindexed := writeIndexedDocument(t, database, service, "retired-unindexed", first)
	settle(t, database, unindexed)
	uploadDocumentVersion(t, database, service, unindexed,
		"This paragraph cites "+olderReadMention+" "+newerReadWords+".\n\n"+largeListSuffix(deferredItems))
	if at := blockIndexAt(t, database, unindexed); at != nil && *at >= 2 {
		t.Fatalf("the upload of the second document's version 2 indexed its blocks in its request (at %d), want them owed to the block index", *at)
	}
	// readable writes a document whose version 1 the block index indexes and, with versions 2, a
	// version 2 of the same text that no pass indexes, so a read of it is its latest version's text.
	readable := func(slug string, versions int) string {
		t.Helper()
		document := writeIndexedDocument(t, database, service, slug, first)
		settle(t, database, document)
		if versions == 2 {
			live, _, err := service.TextWithBlocks(ctx, document)
			if err != nil {
				t.Fatalf("read %s: %v", slug, err)
			}
			nextVersionRow(t, database, document, live)
		}
		return document
	}
	raced := &retiredDocument{name: "the seventh document", id: readable("retired-raced", 2), versions: 2}
	documents := []*retiredDocument{
		{name: "the first document", id: windowed, versions: 1, typing: true, marked: true, forms: refs.RefsFormsOwed},
		{name: "the second document", id: unindexed, versions: 2, typing: true, marked: true, forms: refs.RefsFormsOwed},
		{name: "the third document", id: readable("retired-marked", 1), versions: 1, marked: true},
		{name: "the fourth document", id: readable("retired-version-unindexed", 2), versions: 2},
		{name: "the fifth document", id: readable("retired-formless", 1), versions: 1, forms: refs.RefsFormsOwed},
		{name: "the sixth document", id: readable("retired-store-forms", 1), versions: 1, forms: refs.RefsStoreFormsOwed},
		raced,
	}
	// oweForms owes each document that names a forms queue a row of it, as a write of the release
	// before leaves it, whose index of the text reads no form of this build's.
	oweForms := func(when string) {
		t.Helper()
		for _, document := range documents {
			if document.forms.Table() == "" {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `insert into `+document.forms.Table()+` (kind, id) values ('artifact', $1::uuid) on conflict (kind, id) do nothing`,
				document.id); err != nil {
				t.Fatalf("owe %s to %s %s: %v", document.name, document.forms.Table(), when, err)
			}
		}
	}
	oweForms("before its retirement")

	for _, document := range documents {
		if at := blockIndexAt(t, database, document.id); document.versions == 1 && (at == nil || *at != 1) {
			t.Fatalf("%s's block index stands at %v, want version 1", document.name, derefOrNil(at))
		}
		document.held = indexHeldOf(t, database, document.id)
		if row := document.held.mentions[olderReadCORE2]; len(document.held.pairs) == 0 || row.ExcerptText == nil {
			t.Fatalf("%s holds block references %+v and the mention %v of CORE-2, want version 1's citation of it recorded: this test proves nothing of them",
				document.name, document.held.pairs, shownMentions(document.held.mentions))
		}
		document.pinned = pinnedReads(t, database, document.id, document.held.blocks)
		for id, read := range document.pinned {
			if !strings.HasPrefix(read, `"`) {
				t.Fatalf("before its retirement the pinned read of %s's block %s at version 1 answers %s, want its text", document.name, id, read)
			}
		}
		if queues := formsQueuesHolding(t, database, document.id); document.forms.Table() != "" && !slices.Contains(queues, document.forms.Table()) {
			t.Fatalf("before its retirement %s is owed in %v, want a row of %s", document.name, queues, document.forms.Table())
		}

		switch {
		case document == raced:
			// Retired below, once the tick's listing has listed it.
		case document.typing:
			live, _, err := service.TextWithBlocks(ctx, document.id)
			if err != nil {
				t.Fatalf("read %s: %v", document.name, err)
			}
			retireKeepingTyping(t, database, service, document.id, document.name, live+"\n"+typed+"\n", typed, document.versions)
		default:
			retireAsItStands(t, database, document.id, document.name)
		}
	}

	// The forced order: the tick's listing lists the seventh document while it stands, the
	// document is retired after that listing, and the pass for it as listed then takes its owner's
	// lock.
	listing, err := service.owedDocuments(ctx, "")
	if err != nil {
		t.Fatalf("list the documents owed a block index: %v", err)
	}
	listedAt := slices.IndexFunc(listing, func(document owedDocument) bool { return document.id == raced.id })
	if listedAt < 0 || listing[listedAt].version != 2 {
		t.Fatalf("the tick's listing lists %+v, want %s at version 2: this test proves nothing of a retirement after the listing", listing, raced.name)
	}
	racedStand := blockStandRow(t, database, raced.id)
	retireAsItStands(t, database, raced.id, raced.name)
	const racedPass = "the pass for the document as the listing before its retirement listed it"
	if indexed, ahead, err := service.indexOwedDocument(ctx, listing[listedAt], nil); err != nil || indexed || ahead {
		t.Errorf("%s answered indexed=%t and live ahead=%t (%v), want neither and no error", racedPass, indexed, ahead, err)
	}
	assertIndexHeldAsBefore(t, database, raced.id, raced.held, racedPass, raced.name+"'s")
	if stand := blockStandRow(t, database, raced.id); stand != racedStand {
		t.Errorf("%s changed %s's document_block_versions row from %s to %s, want it as it was: the pass writes nothing for a retired document",
			racedPass, raced.name, racedStand, stand)
	}

	// The eighth document is retired holding no block row and no indexed version, as a build
	// without the block index leaves a document it wrote, its window marker set.
	blockless := &retiredDocument{name: "the eighth document",
		id: createOwedDocument(t, database, service, "CORE-1", "", "retired-no-block-index", first, "")}
	if err := database.Pool.QueryRow(ctx, `
		update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now())
		where artifact_id = $1 and version is null returning true
	`, blockless.id).Scan(new(bool)); err != nil {
		t.Fatalf("mark %s, owed a block index, owed its windows: %v", blockless.name, err)
	}
	retireAsItStands(t, database, blockless.id, blockless.name)
	// windowHeld is what the window pass may touch of the eighth document: whether the window
	// listing lists it, whether its window marker stands, the rest of its document_block_versions
	// row, its embedding_window_states row (nil: none) and its window rows.
	type windowHeld struct {
		listed, marked bool
		row            string
		stamp          *string
		windows        map[string]string
	}
	windowHeldOf := func() windowHeld {
		t.Helper()
		var held windowHeld
		owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 1000)
		if err != nil {
			t.Fatalf("list the documents owed windows: %v", err)
		}
		held.listed = slices.Contains(owed, blockless.id)
		if err := database.Pool.QueryRow(ctx, `
			select v.windows_owed_at is not null, row(v.version, v.store_version, v.store_owed_at, v.store_owed_rule)::text,
			       (select row(w.*)::text from embedding_window_states w where w.kind = $2::text and w.owner_key = $1::uuid::text)
			from document_block_versions v where v.artifact_id = $1::uuid
		`, blockless.id, refs.DocumentWindowKind).Scan(&held.marked, &held.row, &held.stamp); err != nil {
			t.Fatalf("read the window state of %s: %v", blockless.name, err)
		}
		held.windows = windowTextsOf(t, database, refs.DocumentWindowKind, blockless.id)
		return held
	}
	blocklessWindows := windowHeldOf()
	blockless.held = indexHeldOf(t, database, blockless.id)
	blockless.stand = blockRowOf(t, database, blockless.id)
	if !blocklessWindows.listed || !blocklessWindows.marked || len(blockless.held.blocks) != 0 || blockless.held.at != nil {
		t.Fatalf("before the window pass %s is listed owed windows %t, marked %t, and holds %d block rows at version %v; want it listed and marked, with no block row and no indexed version: this test proves nothing of its marker",
			blockless.name, blocklessWindows.listed, blocklessWindows.marked, len(blockless.held.blocks), derefOrNil(blockless.held.at))
	}
	// assertWindowSettled fails for each way pass left the eighth document other than with its
	// window marker settled and nothing else of it written. With debtTaken, its
	// document_block_versions row may have taken a debt, as any retired document's may, which no
	// reader of the backlog counts (assertStandKept).
	assertWindowSettled := func(pass string, debtTaken bool) {
		t.Helper()
		got := windowHeldOf()
		if got.listed || got.marked {
			t.Errorf("after %s %s is listed owed windows %t and its window marker stands %t, want neither: a retired document with no block index owes no windows",
				pass, blockless.name, got.listed, got.marked)
		}
		if !maps.Equal(got.windows, blocklessWindows.windows) {
			t.Errorf("after %s %s holds the windows %v, want %v, the ones it held: a window row of it was written or deleted",
				pass, blockless.name, got.windows, blocklessWindows.windows)
		}
		if derefOrNil(got.stamp) != derefOrNil(blocklessWindows.stamp) {
			t.Errorf("after %s %s's embedding_window_states row is %v, want %v, as it was",
				pass, blockless.name, derefOrNil(got.stamp), derefOrNil(blocklessWindows.stamp))
		}
		switch {
		case debtTaken:
			assertStandKept(t, blockless.stand, blockRowOf(t, database, blockless.id), pass, blockless.name)
		case got.row != blocklessWindows.row:
			t.Errorf("after %s %s's document_block_versions row, its window marker aside, is %s, want %s, as it was",
				pass, blockless.name, got.row, blocklessWindows.row)
		}
		assertIndexHeldAsBefore(t, database, blockless.id, blockless.held, pass, blockless.name+"'s")
	}
	if windowed, err := service.windowDocument(ctx, blockless.id); err != nil || windowed {
		t.Errorf("the window pass over %s answered windowed=%t (%v), want nothing windowed and no error", blockless.name, windowed, err)
	}
	assertWindowSettled("the window pass", false)
	// formsDocuments is every retired document a forms pass settles a row of: the eighth's version
	// owed it to the forms queue.
	formsDocuments := append(slices.Clone(documents), blockless)

	var marked []string
	for _, document := range documents {
		if document.marked {
			marked = append(marked, document.id)
		}
	}
	if _, err := database.Pool.Exec(ctx, graphcensus.BlockBatchMarkStatement, marked, service.markingRule); err != nil {
		t.Fatalf("mark the documents owed a block index: %v", err)
	}
	for _, document := range documents {
		document.stand = blockRowOf(t, database, document.id)
		if document.marked && !document.stand.marked {
			t.Fatalf("the census's mark left %s with no owed mark: this test proves nothing", document.name)
		}
	}

	// standRows is each document's document_block_versions row as text, which a forms pass that
	// owes no block index leaves as it is.
	standRows := func() map[string]string {
		t.Helper()
		stands := make(map[string]string, len(documents))
		for _, document := range documents {
			stands[document.id] = blockStandRow(t, database, document.id)
		}
		return stands
	}
	stands := standRows()
	gone := formsRowsGone(t, database, formsDocuments)
	assertFormsSettledAsGone(t, formsDutyPass(t, service), gone, "the forms duty's pass")
	for _, document := range documents {
		if queues := formsQueuesHolding(t, database, document.id); len(queues) != 0 {
			t.Errorf("after the forms drain %s is still owed in %v, want its rows settled", document.name, queues)
		}
		if stand := blockStandRow(t, database, document.id); stand != stands[document.id] {
			t.Errorf("the forms drain moved %s's document_block_versions row from %s to %s: it owed the retired document a block index",
				document.name, stands[document.id], stand)
		}
	}

	var tick BlockIndexTick
	for range 3 {
		tick = reconcileBlockIndex(t, service, "")
	}
	var debts int
	if err := database.Pool.QueryRow(ctx, `select count(*) from (`+refs.OwedBlockIndexDebts+`) owed`, service.markingRule).Scan(&debts); err != nil {
		t.Fatalf("read the census's backlog: %v", err)
	}
	for _, document := range documents {
		if listed(t, service, document.id) {
			t.Errorf("after three ticks %s is still listed owed a block index, want a retired document left out of the listing", document.name)
		}
		if queues := formsQueuesHolding(t, database, document.id); len(queues) != 0 {
			t.Errorf("after the block index's ticks %s is owed in %v again, want its forms rows still settled", document.name, queues)
		}
	}
	if tick.OwedDocuments != 0 || !tick.OldestOwedDocumentAt.IsZero() || debts != 0 {
		t.Errorf("after three ticks the backlog counts retired documents (the tick's owed_documents=%d, oldest_owed_at=%s, live_ahead=%d, the census's debts=%d), want none: a retired document is left out of the block index",
			tick.OwedDocuments, refs.OwedTimeText(tick.OldestOwedDocumentAt), tick.LiveAhead, debts)
	}
	for _, document := range documents {
		if _, err := service.windowDocument(ctx, document.id); err != nil {
			t.Fatalf("window %s: %v", document.name, err)
		}
	}
	for _, document := range documents {
		document.assertKept(t, database, "the forms drain, the block index's ticks and the window pass", typed)
	}

	stands = standRows()
	oweForms("after its retirement")
	gone = formsRowsGone(t, database, formsDocuments)
	assertFormsSettledAsGone(t, formsDutyPass(t, service), gone, "the later forms duty's pass")
	for _, document := range documents {
		if queues := formsQueuesHolding(t, database, document.id); len(queues) != 0 {
			t.Errorf("after the later forms pass %s is still owed in %v, want its rows settled", document.name, queues)
		}
		if stand := blockStandRow(t, database, document.id); stand != stands[document.id] {
			t.Errorf("the later forms pass moved %s's document_block_versions row from %s to %s: it owed the retired document a block index again",
				document.name, stands[document.id], stand)
		}
		if listed(t, service, document.id) {
			t.Errorf("after the later forms pass %s is listed owed a block index", document.name)
		}
		document.assertKept(t, database, "the later forms pass", typed)
	}
	assertWindowSettled("the forms drain, the block index's ticks, the window passes and the later forms pass", true)
}

// retireKeepingTyping keeps typing in document as the save of a retired document keeps it
// (TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion): service takes text as a
// browser's edit (browserReplaceText), the document is retired (retireAsItStands), and the
// settlement then stores the edit (settleCurrentGeneration). It fails unless the document then
// holds versions versions, owes no settlement and reads typed. name names the document in each
// failure.
func retireKeepingTyping(t *testing.T, database *store.Store, service *Service, document, name, text, typed string, versions int) {
	t.Helper()
	ctx := context.Background()
	browserReplaceText(t, service, document, text, model.Actor{Kind: "user", ID: "alice"})
	retireAsItStands(t, database, document, name)
	settleCurrentGeneration(t, service, document)
	var stored, pending int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select count(*) from doc_settlements_pending where artifact_id = $1)
	`, document).Scan(&stored, &pending); err != nil {
		t.Fatalf("read %s's versions and pending settlement: %v", name, err)
	}
	live, _, err := service.TextWithBlocks(ctx, document)
	if err != nil || !strings.Contains(live, typed) || stored != versions || pending != 0 {
		t.Fatalf("after the retired save %s holds %d version(s) and %d pending settlement(s) and reads %q (%v); want %d version(s), none pending and the typing kept",
			name, stored, pending, live, err, versions)
	}
}

// retireAsItStands retires document as it stands, in a transaction of its own (RetireDocument):
// no edit comes before the retirement, so the document keeps no typing unless its caller made
// some. name names the document in each failure.
func retireAsItStands(t *testing.T, database *store.Store, document, name string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement of %s: %v", name, err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, document, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire %s: %v", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement of %s: %v", name, err)
	}
}

// retiredDocument is one document of
// TestARetiredDocumentWhoseTypingNoVersionHoldsLeavesTheBlockIndexBacklog: how many versions it
// holds, whether a save keeps typing at its retirement, whether the census's mark is written on
// it, the forms queue it is owed a row of before its retirement (none where the queue's table is
// empty), what the block index held of it before its retirement, what a pinned read of each block
// of version 1 answered then (pinnedReads), and its document_block_versions row once it is retired
// and marked.
type retiredDocument struct {
	name, id       string
	versions       int
	typing, marked bool
	forms          refs.OwedQueue
	held           indexHeld
	pinned         map[string]string
	stand          blockRowState
}

// assertKept fails for each way pass left the retired document other than as it was before its
// retirement: a version written, a version indexed other than version 1, a block row, a block
// text, a block reference or a mention row changed, a pinned read of a block of version 1 that
// answers other than it did, a row holding typed, or its document_block_versions row moved from
// where its retirement and its mark left it (assertStandKept).
func (d *retiredDocument) assertKept(t *testing.T, database *store.Store, pass, typed string) {
	t.Helper()
	var versions int
	var indexed []int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select coalesce(array_agg(version order by version), '{}') from document_indexed_versions where artifact_id = $1)
	`, d.id).Scan(&versions, &indexed); err != nil {
		t.Fatalf("read %s's versions: %v", d.name, err)
	}
	if versions != d.versions {
		t.Errorf("after %s %s holds %d versions, want the %d it held", pass, d.name, versions, d.versions)
	}
	if !slices.Equal(indexed, []int{1}) {
		t.Errorf("after %s %s holds versions %v indexed, want version 1 alone", pass, d.name, indexed)
	}
	assertSameIndex(t, d.held, indexHeldOf(t, database, d.id), pass, d.name+"'s")
	assertStandKept(t, d.stand, blockRowOf(t, database, d.id), pass, d.name)
	if read := pinnedReads(t, database, d.id, d.held.blocks); !maps.Equal(read, d.pinned) {
		t.Errorf("after %s the pinned reads of %s's blocks at version 1 answer %v, want what they answered before its retirement, %v", pass, d.name, read, d.pinned)
	}
	if holding := rowsHolding(t, database, d.id, typed); len(holding) != 0 {
		t.Errorf("after %s these rows of %s hold the typing no version holds: %v", pass, d.name, holding)
	}
}

// assertStandKept fails where pass moved a retired document's document_block_versions row from
// before to after other than by a debt: a version stated other than the one it held, a stand
// (store_version) moved, or a mark (store_owed_at) it held cleared, which a pass that indexed the
// document or stated its blocks writes. A debt taken - a null version, or a mark - is no failure:
// a retired document's row may take one, which no reader of the backlog counts. name names the
// document.
func assertStandKept(t *testing.T, before, after blockRowState, pass, name string) {
	t.Helper()
	if after.version != nil && standsText(after.version) != standsText(before.version) ||
		standsText(after.stand) != standsText(before.stand) || before.marked && !after.marked {
		t.Errorf("after %s %s's document_block_versions row is %s, want %s or that row with a debt taken, its stand and the mark it held kept",
			pass, name, after, before)
	}
}

// formsRowsGone is, by table, how many rows of each queue of the forms duty its pass
// (formsDutyPass) settles as gone where each of documents is retired: each row the queue holds of
// them now, and, in the decisions and the store forms queues, each row the settle of a document's
// row of the forms queue relays there (migrations 20261126040100 and 20261206140100).
func formsRowsGone(t *testing.T, database *store.Store, documents []*retiredDocument) map[string]int {
	t.Helper()
	held := map[string]map[string]struct{}{}
	hold := func(table, document string) {
		if held[table] == nil {
			held[table] = map[string]struct{}{}
		}
		held[table][document] = struct{}{}
	}
	for _, drain := range newFormsDrains() {
		table := drain.queue.Table()
		owed := owedRowsOf(t, database, table)
		for _, document := range documents {
			if _, owes := owed["artifact "+document.id]; !owes {
				continue
			}
			hold(table, document.id)
			if table == refs.RefsFormsOwed.Table() {
				hold(refs.RefsDecisionsFormsOwed.Table(), document.id)
				hold(refs.RefsStoreFormsOwed.Table(), document.id)
			}
		}
	}
	gone := make(map[string]int, len(held))
	for table, ids := range held {
		gone[table] = len(ids)
	}
	return gone
}

// assertFormsSettledAsGone fails unless each of passes, one for each queue of the forms duty in the
// order formsDutyPass runs them, settled as gone the rows gone counts of its queue (formsRowsGone),
// indexed no document and left none owed. what names the passes.
func assertFormsSettledAsGone(t *testing.T, passes []RefsFormsTick, gone map[string]int, what string) {
	t.Helper()
	for index, drain := range newFormsDrains() {
		table := drain.queue.Table()
		if pass := passes[index]; pass.Gone != gone[table] || pass.Documents != 0 || pass.Unindexed != 0 || pass.LiveAhead != 0 {
			t.Errorf("%s over %s was %+v, want %d row(s) settled as gone, each retired document's with no index", what, table, pass, gone[table])
		}
	}
}

// pinnedReads is what a read of each of blocks pinned to version 1 (`#<block>@v1`) answers, by
// block id, read as api's blockReferenceNode reads it (refs.BlockTextAt): the block's text, quoted,
// or the 404 that read answers instead.
func pinnedReads(t *testing.T, database *store.Store, document string, blocks map[string]string) map[string]string {
	t.Helper()
	reads := make(map[string]string, len(blocks))
	for id := range blocks {
		at, err := refs.BlockTextAt(context.Background(), database.Pool, document, id, 1)
		switch {
		case err != nil:
			t.Fatalf("read block %s of %s at version 1: %v", id, document, err)
		case !at.Exists || !at.Indexed:
			reads[id] = fmt.Sprintf("404, version 1 exists=%v and is indexed=%v", at.Exists, at.Indexed)
		case at.Text == nil:
			reads[id] = "404, no block at version 1"
		default:
			reads[id] = strconv.Quote(*at.Text)
		}
	}
	return reads
}

// rowsHolding names each row of document's index that holds text: a block's text at a version, a
// block row's excerpt, a mention's excerpt and a window.
func rowsHolding(t *testing.T, database *store.Store, document, text string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'block text ' || block_id || ' at version ' || version from document_block_texts
		where artifact_id = $1::uuid and strpos(text, $2) > 0
		union all
		select 'block row ' || block_id from document_blocks
		where artifact_id = $1::uuid and strpos(excerpt, $2) > 0
		union all
		select 'mention of ' || to_kind || ' ' || to_id from refs
		where from_kind = 'artifact' and from_id = $1::text and strpos(excerpt_text, $2) > 0
		union all
		select 'window ' || id from embeddings
		where kind = $3 and split_part(id, '#', 1) = $1::text and strpos(text_snapshot, $2) > 0
	`, document, text, refs.DocumentWindowKind)
	if err != nil {
		t.Fatalf("read the rows of %s holding %q: %v", document, text, err)
	}
	holding, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s holding %q: %v", document, text, err)
	}
	return holding
}

// formsDutyPass runs one pass of each queue of the forms duty, from its start, in the order the
// duty's tick runs them (newFormsDrains), and answers each pass.
func formsDutyPass(t *testing.T, service *Service) []RefsFormsTick {
	t.Helper()
	var passes []RefsFormsTick
	for _, drain := range newFormsDrains() {
		pass, err := service.ReconcileRefsForms(context.Background(), drain.queue, refs.Owed{}, newFormsLiveAhead())
		if err != nil {
			t.Fatalf("forms drain pass over %s: %v", drain.queue.Table(), err)
		}
		passes = append(passes, pass)
	}
	return passes
}

// formsQueuesHolding names each queue of the forms duty that holds a row of document.
func formsQueuesHolding(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	var holding []string
	for _, drain := range newFormsDrains() {
		if _, owed := owedRowsOf(t, database, drain.queue.Table())["artifact "+document]; owed {
			holding = append(holding, drain.queue.Table())
		}
	}
	return holding
}

// blockStandRow is document's row of document_block_versions as text: the version its blocks
// stand at, the version the store states, this build's mark and its rule, and the windows' mark.
func blockStandRow(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select row(version, store_version, store_owed_at, store_owed_rule, windows_owed_at)::text
		from document_block_versions where artifact_id = $1
	`, document).Scan(&row); err != nil {
		t.Fatalf("read the block index row of %s: %v", document, err)
	}
	return row
}
