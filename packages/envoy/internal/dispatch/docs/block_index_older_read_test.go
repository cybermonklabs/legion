package docs

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

	uploadDocumentVersion(t, database, writer, document, deferredVersionText())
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

// deferredVersionText is the version 2 these tests upload: a paragraph that cites CORE-2 in
// version 2's own words, then a list too long to index in its own request (deferredItems), so the
// block index owes it.
func deferredVersionText() string {
	return "This paragraph cites " + olderReadMention + " " + newerReadWords + ".\n\n" + largeListSuffix(deferredItems)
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

func artifactBlockIDs(blocks []model.ArtifactBlock) []string {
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
	if want := artifactBlockIDs(c.blocks); !slices.Equal(heldIDs, want) {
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
// the server serves (textWithBlocksAndState) with no transaction held, before the owner lock its
// write takes. Each case makes the first such read after version 2 answer version 1's stored
// state, through the real cold read of a second document service on the database whose first
// load answers a load of version 1 taken before version 2 existed (staleFirstLoad), as the
// excerpt reconciliation's same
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

// answeredReads is a document store that answers each read of a document of answers as its
// readAnswer says, every other read as the store does, and counts each call a read of a document
// makes on it (DocumentStamp, LoadDocument): the calls of every read a service holding no room of
// the document makes (coldRead), so a document's count stays where it was over a pass that read
// nothing of it.
type answeredReads struct {
	VersionedStore
	answers map[string]readAnswer

	mu    sync.Mutex
	reads map[string]int
}

// readAnswer is what answeredReads answers a read of one document with: with noState, the stamp of
// a document that has no stored state; with err, err for each load; with from, the load of that
// document's stored state; with none of them, the document's own.
type readAnswer struct {
	noState bool
	err     error
	from    string
}

func (s *answeredReads) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	if s.read(room).noState {
		return DocumentStamp{}, nil
	}
	return s.VersionedStore.DocumentStamp(ctx, room)
}

func (s *answeredReads) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	answer := s.read(room)
	switch {
	case answer.err != nil:
		return LoadedDocument{}, answer.err
	case answer.from != "":
		return s.VersionedStore.LoadDocument(ctx, answer.from)
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

// read counts one call of a read of room and answers room's answer.
func (s *answeredReads) read(room string) readAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads[room]++
	return s.answers[room]
}

// readsOf is how many calls reads of document have made on the store.
func (s *answeredReads) readsOf(document string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[document]
}

// windowHeld is what a window pass may touch of a document: whether the window listing lists it,
// whether its window marker stands, the rest of its document_block_versions row, its
// embedding_window_states row (nil: none) and the block state that row stamps, and each of its
// window rows whole, by id.
type windowHeld struct {
	listed, marked bool
	row            string
	stamp, stamped *string
	windows        map[string]string
}

func (h windowHeld) String() string {
	return fmt.Sprintf("listed %t, marked %t, row %s, stamp %v, window rows %v", h.listed, h.marked, h.row, derefOrNil(h.stamp), h.windows)
}

// windowHeldOf reads what a window pass may touch of document (windowHeld).
func windowHeldOf(t *testing.T, database *store.Store, document string) windowHeld {
	t.Helper()
	ctx := context.Background()
	var held windowHeld
	owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 1000)
	if err != nil {
		t.Fatalf("list the documents owed windows: %v", err)
	}
	held.listed = slices.Contains(owed, document)
	if err := database.Pool.QueryRow(ctx, `
		select v.windows_owed_at is not null, row(v.version, v.store_version, v.store_owed_at, v.store_owed_rule)::text,
		       (select row(w.*)::text from embedding_window_states w where w.kind = $2::text and w.owner_key = $1::uuid::text),
		       (select w.block_state from embedding_window_states w where w.kind = $2::text and w.owner_key = $1::uuid::text),
		       (select coalesce(jsonb_object_agg(e.id, row(e.*)::text), '{}') from embeddings e
		        where e.kind = $2::text and split_part(e.id, '#', 1) = $1::uuid::text)
		from document_block_versions v where v.artifact_id = $1::uuid
	`, document, refs.DocumentWindowKind).Scan(&held.marked, &held.row, &held.stamp, &held.stamped, &held.windows); err != nil {
		t.Fatalf("read the window state of %s: %v", document, err)
	}
	return held
}

// oweWindows marks document owed its windows (windows_owed_at), as a version write that moves its
// blocks and a route that removes one of its window rows mark it. name names it in a failure.
func oweWindows(t *testing.T, database *store.Store, document, name string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now())
		where artifact_id = $1 returning true
	`, document).Scan(new(bool)); err != nil {
		t.Fatalf("mark %s owed its windows: %v", name, err)
	}
}

// retireOwingWindows marks d owed its windows (oweWindows), retires it as it stands
// (retireAsItStands) and keeps what the block index holds of it (d.held) and its
// document_block_versions row (d.stand). It answers what a window pass may touch of it then
// (windowHeldOf), and fails unless the window listing lists it, its marker stands and it holds
// window rows and an embedding_window_states row.
func retireOwingWindows(t *testing.T, database *store.Store, d *retiredDocument) windowHeld {
	t.Helper()
	oweWindows(t, database, d.id, d.name)
	retireAsItStands(t, database, d.id, d.name)
	d.held = indexHeldOf(t, database, d.id)
	d.stand = blockRowOf(t, database, d.id)
	held := windowHeldOf(t, database, d.id)
	if !held.listed || !held.marked || len(held.windows) == 0 || held.stamp == nil {
		t.Fatalf("once retired %s holds %s; want it listed and marked, with window rows and an embedding_window_states row: this test proves nothing of its windows",
			d.name, held)
	}
	return held
}

// assertWindowSettled fails for each way pass left the retired document d other than with its
// window marker settled and nothing else of it written, from before (windowHeldOf): each window
// row and its embedding_window_states row as they were, whole, and what the block index holds of
// it (d.held). With debtTaken, its document_block_versions row may have taken a debt, as any
// retired document's may, which no reader of the backlog counts (assertStandKept, from d.stand).
func (d *retiredDocument) assertWindowSettled(t *testing.T, database *store.Store, before windowHeld, pass string, debtTaken bool) {
	t.Helper()
	got := windowHeldOf(t, database, d.id)
	if got.listed || got.marked {
		t.Errorf("after %s %s is listed owed windows %t and its window marker stands %t, want neither: a retired document with no block index owes no windows",
			pass, d.name, got.listed, got.marked)
	}
	if !maps.Equal(got.windows, before.windows) {
		t.Errorf("after %s %s holds the windows %v, want %v, the ones it held: a window row of it was written or deleted",
			pass, d.name, got.windows, before.windows)
	}
	if derefOrNil(got.stamp) != derefOrNil(before.stamp) {
		t.Errorf("after %s %s's embedding_window_states row is %v, want %v, as it was",
			pass, d.name, derefOrNil(got.stamp), derefOrNil(before.stamp))
	}
	switch {
	case debtTaken:
		assertStandKept(t, d.stand, blockRowOf(t, database, d.id), pass, d.name)
	case got.row != before.row:
		t.Errorf("after %s %s's document_block_versions row, its window marker aside, is %s, want %s, as it was",
			pass, d.name, got.row, before.row)
	}
	assertIndexHeldAsBefore(t, database, d.id, d.held, pass, d.name+"'s")
}

// assertWindowsKept fails unless pass left all that a window pass may touch of the retired
// document d as it was before (windowHeldOf), its window marker included, and what the block index
// holds of it (d.held).
func (d *retiredDocument) assertWindowsKept(t *testing.T, database *store.Store, before windowHeld, pass string) {
	t.Helper()
	if got := windowHeldOf(t, database, d.id); !reflect.DeepEqual(got, before) {
		t.Errorf("after %s %s holds %s, want %s, as it was: a pass whose read fails writes nothing", pass, d.name, got, before)
	}
	assertIndexHeldAsBefore(t, database, d.id, d.held, pass, d.name+"'s")
}

// assertWindowedByTheRule fails for each way pass, which windowed the retired document d by the
// rule every document is windowed by, left it other than so from before (windowHeldOf): listed or
// marked still, its embedding_window_states row not written again or stamping other than stamped,
// the version its blocks are indexed at ("" for none), the rest of its document_block_versions row
// moved, or a block row, block text, block reference or mention row of it changed (d.held).
func (d *retiredDocument) assertWindowedByTheRule(t *testing.T, database *store.Store, before windowHeld, pass, stamped string) {
	t.Helper()
	got := windowHeldOf(t, database, d.id)
	if got.listed || got.marked {
		t.Errorf("after %s %s is listed owed windows %t and its window marker stands %t, want neither: its windows are written",
			pass, d.name, got.listed, got.marked)
	}
	if got.stamp == nil || derefOrNil(got.stamp) == derefOrNil(before.stamp) || got.stamped == nil || *got.stamped != stamped {
		t.Errorf("after %s %s's embedding_window_states row is %v (it was %v), want it written again, stamping %q",
			pass, d.name, derefOrNil(got.stamp), derefOrNil(before.stamp), stamped)
	}
	if got.row != before.row {
		t.Errorf("after %s %s's document_block_versions row, its window marker aside, is %s, want %s, as it was",
			pass, d.name, got.row, before.row)
	}
	assertIndexHeldAsBefore(t, database, d.id, d.held, pass, d.name+"'s")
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
// them now, and, in the decisions, store and result forms queues, each row the settle of a
// document's row of the forms queue relays there.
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
				hold(refs.RefsResultFormsOwed.Table(), document.id)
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
