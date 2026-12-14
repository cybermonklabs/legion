package refs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/blockaddr"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// part is one block of a test document: its id, its node type and its text.
type part struct{ id, nodeType, text string }

// documentOf renders parts as one markdown document, a blank line between each, with the blocks
// as a renderer hands them to IndexBlocks: in document order, each with its offsets into the
// markdown.
func documentOf(parts []part) (string, []model.ArtifactBlock) {
	var markdown strings.Builder
	blocks := make([]model.ArtifactBlock, len(parts))
	for i, p := range parts {
		if i > 0 {
			markdown.WriteString("\n\n")
		}
		from := markdown.Len()
		markdown.WriteString(p.text)
		blocks[i] = model.ArtifactBlock{ID: p.id, Type: p.nodeType, From: from, To: markdown.Len()}
	}
	return markdown.String(), blocks
}

// windowRow is one embeddings window row as its owner's indexer wrote it: the blocks it covers,
// the text it embeds, the hash of that text and xmin, which any write of the row moves, so an
// unchanged xmin proves the row was not rewritten.
type windowRow struct {
	covers []string
	text   string
	hash   string
	xmin   string
}

// untouched reports whether two readings of a window row are the same row, with no write
// between them: equal values and the same xmin.
func (row windowRow) untouched(other windowRow) bool {
	return slices.Equal(row.covers, other.covers) && row.text == other.text && row.hash == other.hash && row.xmin == other.xmin
}

// windowRowsOf is every window row of owner ownerKey of kind kind, by the id suffix after the
// owner key.
func windowRowsOf(t *testing.T, tx pgx.Tx, kind, ownerKey string) map[string]windowRow {
	t.Helper()
	rows, err := tx.Query(context.Background(), `
		select id, covers, text_snapshot, content_hash, xmin::text from embeddings
		where kind = $1 and split_part(id, '#', 1) = $2
	`, kind, ownerKey)
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	defer rows.Close()
	windows := map[string]windowRow{}
	for rows.Next() {
		var id string
		var row windowRow
		if err := rows.Scan(&id, &row.covers, &row.text, &row.hash, &row.xmin); err != nil {
			t.Fatalf("scan a window of %s %s: %v", kind, ownerKey, err)
		}
		windows[strings.TrimPrefix(id, ownerKey+"#")] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	return windows
}

// windowFixture opens a database, begins the transaction the test reads, rolled back when it
// ends, and creates the project and the issue its items hang on.
func windowFixture(t *testing.T) pgx.Tx {
	t.Helper()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the fixture transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	createReferenceProject(t, tx, "WIND")
	createReferenceIssue(t, tx, "WIND-1", "WIND")
	return tx
}

// indexVersionAndWindow indexes one version of a document's blocks and writes the windows
// those blocks stand in. A version write records the blocks alone: the block-index tick's
// window arm writes a document's windows, in a transaction of its own over the markdown that
// version holds (IndexBlocks, docs.windowDocument). This is that arm's write, run here in the
// fixture's transaction.
func indexVersionAndWindow(t *testing.T, tx pgx.Tx, artifact string, version int, markdown string, blocks []model.ArtifactBlock, what string) {
	t.Helper()
	ctx := context.Background()
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, version, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index %s: %v", what, err)
	}
	if err := WriteDocumentWindows(ctx, tx, artifact, markdown, blocks); err != nil {
		t.Fatalf("window %s: %v", what, err)
	}
}

// A window's id is its owner's key and the first block it covers, its covers are the blocks
// whose text it holds in order, and its text is the context and then those blocks: the
// document's title and the heading above for a document, under the artifact id; the issue's
// title for a comment, under comment/<uuid>; the question for an ask's parts, under
// ask/<uuid>.
func TestAWindowRecordsTheBlocksItCovers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	markdown, blocks := documentOf([]part{
		{"b1", "heading", "# Windows"},
		{"b2", "paragraph", "A window holds neighbouring blocks."},
		{"b3", "heading", "# Pieces"},
		{"b4", "paragraph", "A long block becomes pieces."},
	})
	indexVersionAndWindow(t, tx, artifact, 1, markdown, blocks, "the document")
	document := windowRowsOf(t, tx, DocumentWindowKind, artifact)
	if got := slices.Sorted(maps.Keys(document)); !slices.Equal(got, []string{"b1", "b3"}) {
		t.Fatalf("the document's windows are %v, want one for each heading section", got)
	}
	if got := document["b1"].covers; !slices.Equal(got, []string{"b1", "b2"}) {
		t.Errorf("window b1 covers %v, want the heading and the paragraph under it", got)
	}
	if want := "notes-md\n\n# Windows\n\n# Windows\n\nA window holds neighbouring blocks."; document["b1"].text != want {
		t.Errorf("window b1 embeds %q, want %q: the title and the heading above it, then its blocks", document["b1"].text, want)
	}
	if got := document["b3"].covers; !slices.Equal(got, []string{"b3", "b4"}) {
		t.Errorf("window b3 covers %v, want the second section's blocks", got)
	}

	var comment string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('WIND-1', '{"kind":"user","id":"alice"}', $1) returning id::text
	`, "The first paragraph.\n\nThe second paragraph.").Scan(&comment); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	if _, err := IndexItem(ctx, tx, ItemComment, comment, "The first paragraph.\n\nThe second paragraph.", text.Origins{}, time.Now(), nil, nil); err != nil {
		t.Fatalf("index the comment: %v", err)
	}
	// An item's index writes no window (IndexItem): the block-index tick's window arm writes
	// them in a transaction of its own (docs.windowItem, WriteItemWindows). This is that arm's
	// write, run here in the fixture's transaction, and what it writes is read below.
	if written, err := WriteItemWindows(ctx, tx, ItemComment, comment); err != nil || !written {
		t.Fatalf("window the comment = %v, %v; want the window arm to write them", written, err)
	}
	comments := windowRowsOf(t, tx, "comment_block", "comment/"+comment)
	if got := slices.Sorted(maps.Keys(comments)); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("the comment's windows are %v, want one covering both its blocks", got)
	}
	if got := comments["b1"]; !slices.Equal(got.covers, []string{"b1", "b2"}) ||
		got.text != "Reference issue\n\nThe first paragraph.\n\nThe second paragraph." {
		t.Errorf("the comment's window is %+v, want both blocks under the issue's title", got)
	}

	ask := insertAsk(t, tx, "WIND-1", "Which region?", model.AskOption{Label: "eu", Description: "for latency"})
	indexAskPartsAt(t, tx, ask, 1)
	if written, err := WriteItemWindows(ctx, tx, ItemAsk, ask.ID); err != nil || !written {
		t.Fatalf("window the ask = %v, %v; want the window arm to write them", written, err)
	}
	parts := windowRowsOf(t, tx, "ask_part", "ask/"+ask.ID)
	if got := slices.Sorted(maps.Keys(parts)); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("the ask's windows are %v, want one covering its question and its option", got)
	}
	if got := parts["b1"]; !slices.Equal(got.covers, []string{"b1", "b2"}) ||
		got.text != "Which region?\n\nWhich region?\n\neu — for latency" {
		t.Errorf("the ask's window is %+v, want its parts under the question that gives them meaning", got)
	}
}

// An item gone since the window arm listed it is no one's to window: WriteItemWindows answers
// (false, nil) for it rather than an error. A comment's and a message's lock and window text
// are one statement now (itemWindowText), so no row from that statement is the whole of what
// says the item is gone, where it used to be no row from the lock; an ask still takes its lock
// on its own and reads its parts after it.
func TestWindowingAnItemThatIsGoneWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	body := "The comment deleted below."
	var comment string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('WIND-1', '{"kind":"user","id":"alice"}', $1) returning id::text
	`, body).Scan(&comment); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	if _, err := IndexItem(ctx, tx, ItemComment, comment, body, text.Origins{}, time.Now(), nil, nil); err != nil {
		t.Fatalf("index the comment: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from comments where id = $1::uuid`, comment); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	// A uuid no row of any of the three tables holds, which is the same case for a kind this
	// test writes no row of.
	never := "00000000-0000-0000-0000-0000000000ff"
	for _, item := range []struct {
		kind ItemKind
		id   string
		what string
	}{
		{ItemComment, comment, "a comment deleted after it was indexed"},
		{ItemComment, never, "a comment that never existed"},
		{ItemMessage, never, "a message that never existed"},
		{ItemAsk, never, "an ask that never existed"},
	} {
		written, err := WriteItemWindows(ctx, tx, item.kind, item.id)
		if written || err != nil {
			t.Errorf("window %s = %v, %v; want (false, nil)", item.what, written, err)
		}
	}
}

// An edit rewrites the windows the edited block is in and leaves every other row untouched: a
// reworded paragraph moves the hash of its own window alone, and an edited heading moves the
// hash of every window of its section, since the heading is the context they embed.
func TestOneParagraphEditReEmbedsOnlyItsWindows(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	parts := []part{
		{"b1", "heading", "# Windows"},
		{"b2", "paragraph", "A window holds neighbouring blocks."},
		{"b3", "heading", "# Pieces"},
		{"b4", "paragraph", "A long block becomes pieces."},
	}
	markdown, blocks := documentOf(parts)
	indexVersionAndWindow(t, tx, artifact, 1, markdown, blocks, "version 1")
	before := windowRowsOf(t, tx, DocumentWindowKind, artifact)

	edited := slices.Clone(parts)
	edited[1].text = "A window holds the blocks beside each other."
	markdown, blocks = documentOf(edited)
	indexVersionAndWindow(t, tx, artifact, 2, markdown, blocks, "the edited paragraph")
	after := windowRowsOf(t, tx, DocumentWindowKind, artifact)
	if before["b1"].hash == after["b1"].hash {
		t.Errorf("window b1 still embeds %q after its paragraph was reworded", after["b1"].text)
	}
	if !before["b3"].untouched(after["b3"]) {
		t.Errorf("window b3 was rewritten (%+v, was %+v); an edit under another heading must not touch it", after["b3"], before["b3"])
	}

	edited = slices.Clone(edited)
	edited[0].text = "# What a window is"
	markdown, blocks = documentOf(edited)
	indexVersionAndWindow(t, tx, artifact, 3, markdown, blocks, "the edited heading")
	headed := windowRowsOf(t, tx, DocumentWindowKind, artifact)
	if headed["b1"].hash == after["b1"].hash {
		t.Errorf("window b1 still embeds %q after its heading was edited", headed["b1"].text)
	}
	if !strings.HasPrefix(headed["b1"].text, "notes-md\n\n# What a window is\n\n") {
		t.Errorf("window b1 embeds %q, want the edited heading as its context", headed["b1"].text)
	}
	if !headed["b3"].untouched(after["b3"]) {
		t.Errorf("window b3 was rewritten (%+v, was %+v); an edited heading moves its own section's windows and no other", headed["b3"], after["b3"])
	}
}

// A version that no longer holds a block leaves no window of it: the rows the new set does not
// name are deleted, so a deleted section's window goes with it.
func TestADeletedBlockTakesItsWindowRow(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	parts := []part{
		{"b1", "heading", "# Windows"},
		{"b2", "paragraph", "A window holds neighbouring blocks."},
		{"b3", "heading", "# Pieces"},
		{"b4", "paragraph", "A long block becomes pieces."},
	}
	markdown, blocks := documentOf(parts)
	indexVersionAndWindow(t, tx, artifact, 1, markdown, blocks, "version 1")
	markdown, blocks = documentOf(parts[:2])
	indexVersionAndWindow(t, tx, artifact, 2, markdown, blocks, "the version without the second section")
	if got := slices.Sorted(maps.Keys(windowRowsOf(t, tx, DocumentWindowKind, artifact))); !slices.Equal(got, []string{"b1"}) {
		t.Fatalf("the document's windows are %v, want the first section's alone", got)
	}
	markdown, blocks = documentOf(nil)
	indexVersionAndWindow(t, tx, artifact, 3, markdown, blocks, "the empty version")
	if got := windowRowsOf(t, tx, DocumentWindowKind, artifact); len(got) != 0 {
		t.Fatalf("the emptied document holds %d windows, want none", len(got))
	}
}

// respelledDocument is version 1 of a document as another renderer version stored it, in a
// spelling no build writes that reads as the tree this build writes otherwise: a top-level loose
// list and a quote holding one, each with a blank line between its last two items alone, where
// a build writes the same blank line between every two. respelledDocumentBlocks is each of its
// blocks in document order, with its type and its slice of the document as that renderer's build
// indexed it.
const respelledDocument = "Opening paragraph.\n\n- first\n- second\n\n- third\n\n> - alpha\n> - bravo\n>\n> - charlie\n\nClosing paragraph.\n"

var respelledDocumentBlocks = []struct{ nodeType, text string }{
	{"paragraph", "Opening paragraph."},
	{"bullet_list", "- first\n- second\n\n- third"},
	{"paragraph", "first"},
	{"paragraph", "second"},
	{"paragraph", "third"},
	{"blockquote", "> - alpha\n> - bravo\n>\n> - charlie"},
	{"bullet_list", "- alpha\n> - bravo\n>\n> - charlie"},
	{"paragraph", "alpha"},
	{"paragraph", "bravo"},
	{"paragraph", "charlie"},
	{"paragraph", "Closing paragraph."},
}

// respelledVersionBlocks is the blocks of markdown, which reads as tree, as another renderer's
// build handed them to IndexBlocks: tree's blocks in document order, each with its id and type
// from tree and its offsets from its slice of markdown in cuts.
func respelledVersionBlocks(t *testing.T, tree *pmdoc.Node, markdown string, cuts []struct{ nodeType, text string }) []model.ArtifactBlock {
	t.Helper()
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render the tree of %q: %v", markdown, err)
	}
	if len(offsets) != len(cuts) {
		t.Fatalf("the tree of %q holds %d blocks (%+v), want %d", markdown, len(offsets), offsets, len(cuts))
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	from := 0
	for index, offset := range offsets {
		want := cuts[index]
		at := strings.Index(markdown[from:], want.text)
		if offset.Type != want.nodeType || at < 0 {
			t.Fatalf("block %d of the tree of %q is a %s, want a %s whose text %q follows offset %d", index, markdown, offset.Type, want.nodeType, want.text, from)
		}
		from += at
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: from, To: from + len(want.text)}
	}
	return blocks
}

// insertRenderedVersion stores version number of document artifact, written at at, holding
// markdown, as a build of renderer version stamp writes it.
func insertRenderedVersion(t *testing.T, tx pgx.Tx, artifact string, number int, markdown string, stamp int, at time.Time) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version, created_at)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]', $4, $5)
	`, artifact, number, markdown, stamp, at); err != nil {
		t.Fatalf("store version %d of %s: %v", number, artifact, err)
	}
}

// versionOneAt is when version 1 of a test document is written (indexOtherRendererVersionOne),
// and version 2 is written an hour later (indexVersionTwo).
var versionOneAt = time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)

// indexOtherRendererVersionOne stores markdown as version 1 of document artifact, written at
// versionOneAt by a build of the renderer version before this build's, and indexes its blocks as
// that build handed them to IndexBlocks (respelledVersionBlocks, cut by cuts). It answers the tree
// markdown reads as and those blocks.
func indexOtherRendererVersionOne(t *testing.T, tx pgx.Tx, artifact, markdown string, cuts []struct{ nodeType, text string }) (*pmdoc.Node, []model.ArtifactBlock) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read %q: %v", markdown, err)
	}
	stored := respelledVersionBlocks(t, tree, markdown, cuts)
	indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion-1, versionOneAt, markdown, stored)
	return tree, stored
}

// indexVersionTwo stores markdown as version 2 of document artifact, as this build writes it, an
// hour after versionOneAt, and indexes blocks for it. It answers when version 2 was written and
// the targets IndexBlocks answers for it.
func indexVersionTwo(t *testing.T, tx pgx.Tx, artifact, markdown string, blocks []model.ArtifactBlock) (time.Time, []Target) {
	t.Helper()
	versionTwoAt := versionOneAt.Add(time.Hour)
	_, moved := indexVersionWithTargets(t, tx, artifact, 2, pmdoc.RendererVersion, versionTwoAt, markdown, blocks)
	return versionTwoAt, moved
}

// checkKeptAcrossRenderers stores document as version 1 of a document artifact named slug, as
// another renderer version stored it, its blocks cut by cuts (indexOtherRendererVersionOne), and
// its tree with the closing paragraph reworded as version 2, as this build writes it
// (indexVersionTwo). The test needs this build to write every block but a paragraph otherwise
// than version 1 recorded it, and each block markers names with its marker at its start. It
// checks that each block takesVersionTwo names takes changed version 2 and its time, with its
// text recorded at version 2, and every other block keeps changed version 1 and its time with no
// text recorded at version 2, each with the sum of its text now, and that no block's reading is
// unknown or ambiguous. markers and takesVersionTwo name blocks by their index in version 1's
// blocks.
func checkKeptAcrossRenderers(t *testing.T, slug, document string, cuts []struct{ nodeType, text string }, markers map[int]string, takesVersionTwo ...int) {
	t.Helper()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", slug)
	tree, stored := indexOtherRendererVersionOne(t, tx, artifact, document, cuts)
	recorded := make(map[string]string, len(stored))
	for _, block := range stored {
		recorded[block.ID] = document[block.From:block.To]
	}
	markerOf := make(map[string]string, len(markers))
	for index, marker := range markers {
		markerOf[stored[index].ID] = marker
	}
	versionTwo := make(map[string]bool, len(takesVersionTwo))
	for _, index := range takesVersionTwo {
		versionTwo[stored[index].ID] = true
	}

	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && node.Text == "Closing paragraph." {
			node.Text = "Closing paragraph, reworded."
		}
		return true
	})
	markdown, blocks := renderedBlocks(t, tree)
	for _, block := range blocks {
		body := markdown[block.From:block.To]
		if block.Type != "paragraph" && body == recorded[block.ID] {
			t.Fatalf("this build writes %s %s as version 1 recorded it, %q; the test needs another spelling", block.Type, block.ID, body)
		}
		if marker, named := markerOf[block.ID]; named && !strings.HasPrefix(body, marker) {
			t.Fatalf("this build writes %s %s as %q; the test needs it written with %q", block.Type, block.ID, body, marker)
		}
	}
	versionTwoAt := versionOneAt.Add(time.Hour)
	if counts, _ := indexVersionWithTargets(t, tx, artifact, 2, pmdoc.RendererVersion, versionTwoAt, markdown, blocks); counts.Unknown != 0 || counts.Ambiguous != 0 {
		t.Errorf("version 2 counts the readings %+v, want no unknown or ambiguous", counts)
	}

	for _, block := range blocks {
		body := markdown[block.From:block.To]
		wantVersion, wantAt, wantTexts := 1, versionOneAt, []string{}
		if versionTwo[block.ID] {
			wantVersion, wantAt, wantTexts = 2, versionTwoAt, []string{body}
		}
		changedVersion, changedAt, sum, texts := indexedChange(t, tx, artifact, block.ID, 2)
		if changedVersion != wantVersion || !changedAt.Equal(wantAt) || sum != BlockTextSum(body) {
			t.Errorf("block %s, a %s written %q and recorded at version 1 as %q, changed at version %d (%s) with the sum %s, want version %d (%s) with the sum of its text",
				block.ID, block.Type, body, recorded[block.ID], changedVersion, changedAt.UTC(), sum, wantVersion, wantAt)
		}
		if !slices.Equal(texts, wantTexts) {
			t.Errorf("version 2 records block %s as %q, want %q", block.ID, texts, wantTexts)
		}
	}
}

// A version another renderer version stored spells its tree otherwise than this build does, so
// the next version moves the sum of a block whose tree did not change. That version, which
// rewords the closing paragraph, keeps the changed version and time of each block that reads in
// its place as it read in its place at version 1 - the top-level list, the quote, and the list
// inside the quote, whose text read alone loses the quote's prefix and which is compared by its
// reading in place - and gives each the new text's sum and excerpt with no text recorded at
// version 2. A respelled block that reads as the same tree keeps its version, or a citation of
// it would count as moved and its unchanged result would go stale. The reworded paragraph takes
// version 2, and only its text is recorded at version 2.
func TestABlockKeepsItsChangedVersionAcrossAnotherRenderersSpelling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, refKey := createReferenceArtifact(t, tx, "WIND-1", "WIND", "respelled-md")
	tree, stored := indexOtherRendererVersionOne(t, tx, artifact, respelledDocument, respelledDocumentBlocks)
	recorded := make(map[string]string, len(stored))
	for _, block := range stored {
		recorded[block.ID] = respelledDocument[block.From:block.To]
	}
	list, quote, quotedList, closing := stored[1].ID, stored[5].ID, stored[6].ID, stored[10].ID
	citing := createReferenceComment(t, tx, "WIND-1")
	insertReference(t, tx, "comment", citing, "block", refKey+"#"+list)
	insertReference(t, tx, "comment", citing, "block", refKey+"#"+quotedList)

	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && node.Text == "Closing paragraph." {
			node.Text = "Closing paragraph, reworded."
		}
		return true
	})
	markdown, blocks := renderedBlocks(t, tree)
	versionTwoAt, moved := indexVersionTwo(t, tx, artifact, markdown, blocks)

	type indexedBlock struct {
		changedVersion int
		changedAt      time.Time
		sum, excerpt   string
	}
	rows, err := tx.Query(ctx, `
		select block_id, changed_version, changed_at, text_sha256, excerpt from document_blocks where artifact_id = $1
	`, artifact)
	if err != nil {
		t.Fatalf("read the blocks of version 2: %v", err)
	}
	indexed := map[string]indexedBlock{}
	for rows.Next() {
		var id string
		var block indexedBlock
		if err := rows.Scan(&id, &block.changedVersion, &block.changedAt, &block.sum, &block.excerpt); err != nil {
			t.Fatalf("scan a block of version 2: %v", err)
		}
		indexed[id] = block
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of version 2: %v", err)
	}
	// The reworded paragraph takes version 2. Every other block keeps version 1: the top-level
	// list, the quote and the list inside it, each of which reads in its place as the tree it
	// held, and the blocks whose texts did not move.
	for _, block := range blocks {
		body := markdown[block.From:block.To]
		if (block.ID == list || block.ID == quote || block.ID == quotedList) && body == recorded[block.ID] {
			t.Fatalf("this build writes block %s as version 1 recorded it, %q; the test needs a spelling no build writes", block.ID, body)
		}
		wantVersion, wantAt := 1, versionOneAt
		if block.ID == closing {
			wantVersion, wantAt = 2, versionTwoAt
		}
		got := indexed[block.ID]
		if got.changedVersion != wantVersion || !got.changedAt.Equal(wantAt) {
			t.Errorf("block %s, a %s written %q and recorded at version 1 as %q, changed at version %d (%s), want version %d (%s)",
				block.ID, block.Type, body, recorded[block.ID], got.changedVersion, got.changedAt.UTC(), wantVersion, wantAt)
		}
		if got.sum != BlockTextSum(body) || got.excerpt != text.HeadRunes(body, BlockExcerptRunes) {
			t.Errorf("block %s holds the sum %s and the excerpt %q, want the sum and excerpt of %q", block.ID, got.sum, got.excerpt, body)
		}
	}
	var textsAtTwo []string
	if err := tx.QueryRow(ctx, `
		select coalesce(array_agg(block_id), '{}') from document_block_texts where artifact_id = $1 and version = 2
	`, artifact).Scan(&textsAtTwo); err != nil {
		t.Fatalf("read the block texts of version 2: %v", err)
	}
	slices.Sort(textsAtTwo)
	want := []string{closing}
	if !slices.Equal(textsAtTwo, want) {
		t.Errorf("version 2 records the texts of blocks %v, want that of the reworded paragraph alone (%v)", textsAtTwo, want)
	}
	if slices.Contains(moved, Target{Kind: "block", ID: refKey + "#" + list}) {
		t.Errorf("version 2 counts the cited top-level list as moved (%v); its text holds the tree it held", moved)
	}
	if slices.Contains(moved, Target{Kind: "block", ID: refKey + "#" + quotedList}) {
		t.Errorf("version 2 counts the cited list inside the quote as moved (%v); it reads in its place as the tree it held", moved)
	}
}

// otherMarkerDocument is version 1 of a document as another renderer version stored it: a bullet
// list and a second one written with the other marker, `*`, an ordered list and a second one
// written with `N)`, so each pair reads back as two lists, and a closing paragraph. Each list is
// loose in renderer version 1's spelling, two blank lines between its items, where this build
// writes one. otherMarkerDocumentBlocks is each of its blocks in document order, with its type
// and its slice of the document as that renderer's build indexed it.
const otherMarkerDocument = "- first\n\n\n- second\n\n* third\n\n\n* fourth\n\n1. fifth\n\n\n2. sixth\n\n1) seventh\n\n\n2) eighth\n\nClosing paragraph.\n"

var otherMarkerDocumentBlocks = []struct{ nodeType, text string }{
	{"bullet_list", "- first\n\n\n- second"},
	{"paragraph", "first"},
	{"paragraph", "second"},
	{"bullet_list", "* third\n\n\n* fourth"},
	{"paragraph", "third"},
	{"paragraph", "fourth"},
	{"ordered_list", "1. fifth\n\n\n2. sixth"},
	{"paragraph", "fifth"},
	{"paragraph", "sixth"},
	{"ordered_list", "1) seventh\n\n\n2) eighth"},
	{"paragraph", "seventh"},
	{"paragraph", "eighth"},
	{"paragraph", "Closing paragraph."},
}

// The renderer writes a list that follows a list of its kind with that kind's other marker (`-`
// after `*`, `N)` after `N.`), so the two read back as two lists, and the same list read alone
// renders with `*` or `N.`. Version 1, which another renderer version stored, holds two such pairs
// of top-level lists in that renderer's spelling (otherMarkerDocument); version 2 rewords the
// closing paragraph. Every list keeps changed version 1 and its time, and takes the new text's
// sum with no text recorded at version 2: the second list of each pair as well, whose recorded
// text read alone renders with `*` or `N.` while its text now keeps the other marker, since its
// text now read alone renders so too. The reworded paragraph takes version 2.
func TestAListWrittenWithTheOtherMarkerKeepsItsChangedVersion(t *testing.T) {
	t.Parallel()
	// Blocks 3 and 9 are the second list of each pair, with the marker this build writes each
	// with; block 12 is the reworded paragraph.
	checkKeptAcrossRenderers(t, "other-marker-md", otherMarkerDocument, otherMarkerDocumentBlocks, map[int]string{3: "* ", 9: "1) "}, 12)
}

// typedDocument is version 1 of a document as another renderer version stored it, the text
// renderer version 1 writes for its tree exactly: a bullet list; a callout holding a bullet list
// and a second one that the renderer writes with the other marker, `*`; a callout holding a bullet
// list whose item holds a bullet list; a bullet list whose item holds a callout holding a bullet
// list; a quote holding a bullet list and a callout holding a bullet list; and a closing
// paragraph. Each list of two items is loose, and version 1 wrote the blank line between its items
// as two lines: first the list's prefix as it stands (`> ` in the quote, two spaces in each list a
// list item holds, nothing elsewhere), then that prefix with its trailing spaces trimmed, the one
// line this build writes there. So this build spells every block but a paragraph otherwise.
// typedDocumentBlocks is each of its blocks in document order, with its type and its slice of the
// document as that renderer's build indexed it.
const typedDocument = "- top\n\n\n- level\n\n" +
	":::callout{#t1 kind=\"note\" title=\"T\"}\n- one\n\n\n- two\n\n* three\n\n\n* four\n:::\n\n" +
	":::callout{#t2 kind=\"note\" title=\"T\"}\n- outer\n\n  - five\n  \n\n  - six\n:::\n\n" +
	"- item\n\n  :::callout{#t3 kind=\"note\" title=\"T\"}\n  - seven\n  \n\n  - eight\n  :::\n\n" +
	"> - alpha\n> \n>\n> - bravo\n>\n> :::callout{#t4 kind=\"note\" title=\"T\"}\n> - charlie\n> \n>\n> - delta\n> :::\n\n" +
	"Closing paragraph.\n"

var typedDocumentBlocks = []struct{ nodeType, text string }{
	{"bullet_list", "- top\n\n\n- level"},
	{"paragraph", "top"},
	{"paragraph", "level"},
	{"callout", ":::callout{#t1 kind=\"note\" title=\"T\"}\n- one\n\n\n- two\n\n* three\n\n\n* four\n:::"},
	{"bullet_list", "- one\n\n\n- two"},
	{"paragraph", "one"},
	{"paragraph", "two"},
	{"bullet_list", "* three\n\n\n* four"},
	{"paragraph", "three"},
	{"paragraph", "four"},
	{"callout", ":::callout{#t2 kind=\"note\" title=\"T\"}\n- outer\n\n  - five\n  \n\n  - six\n:::"},
	{"bullet_list", "- outer\n\n  - five\n  \n\n  - six"},
	{"paragraph", "outer"},
	{"bullet_list", "- five\n  \n\n  - six"},
	{"paragraph", "five"},
	{"paragraph", "six"},
	{"bullet_list", "- item\n\n  :::callout{#t3 kind=\"note\" title=\"T\"}\n  - seven\n  \n\n  - eight\n  :::"},
	{"paragraph", "item"},
	{"callout", ":::callout{#t3 kind=\"note\" title=\"T\"}\n  - seven\n  \n\n  - eight\n  :::"},
	{"bullet_list", "- seven\n  \n\n  - eight"},
	{"paragraph", "seven"},
	{"paragraph", "eight"},
	{"blockquote", "> - alpha\n> \n>\n> - bravo\n>\n> :::callout{#t4 kind=\"note\" title=\"T\"}\n> - charlie\n> \n>\n> - delta\n> :::"},
	{"bullet_list", "- alpha\n> \n>\n> - bravo"},
	{"paragraph", "alpha"},
	{"paragraph", "bravo"},
	{"callout", ":::callout{#t4 kind=\"note\" title=\"T\"}\n> - charlie\n> \n>\n> - delta\n> :::"},
	{"bullet_list", "- charlie\n> \n>\n> - delta"},
	{"paragraph", "charlie"},
	{"paragraph", "delta"},
	{"paragraph", "Closing paragraph."},
}

// A typed block writes the blocks it holds from a line's start with no prefix, and a list item or
// a quote writes its prefix on the lines of each block it holds, a typed block and the blocks in
// it included. Version 1, which another renderer version stored, holds in that renderer's
// spelling (typedDocument) a top-level list, a callout holding two lists, a callout holding a list
// whose item holds a list, a list whose item holds a callout holding a list, and a quote holding a
// list and a callout holding a list; version 2 rewords the closing paragraph, and this build
// spells every block but a paragraph otherwise. Each block is compared by its reading in its
// place, wherever it stands, and each that reads as it read at version 1 keeps changed version 1
// and its time, and takes the new text's sum with no text recorded at version 2: every block but
// the reworded paragraph, the lists and callouts a list item or a quote encloses among them,
// whose texts read alone lose their container's prefix. A respelled block that reads as the same
// tree keeps its version, or a citation of it would count as moved and its unchanged result would
// go stale. The reworded paragraph takes version 2, and its text is recorded at version 2.
func TestABlockInsideATypedBlockKeepsItsChangedVersion(t *testing.T) {
	t.Parallel()
	// Block 30 is the reworded paragraph. Blocks 13, 18, 19, 23, 26 and 27, the lists and
	// callouts a list item or a quote encloses, keep version 1 with the rest.
	checkKeptAcrossRenderers(t, "typed-md", typedDocument, typedDocumentBlocks, nil, 30)
}

// footnotedDocument is version 1 of a document that defines the footnote 1, as another renderer
// version stored it: its opening paragraph holds text shaped like a reference to that footnote,
// which a renderer escapes because the document defines the label. footnotedDocumentBlocks is
// each of its blocks in document order, with its type and its slice of the document.
const footnotedDocument = "Opening paragraph, see \\[^1] here.\n\n[^1]: A note.\n"

var footnotedDocumentBlocks = []struct{ nodeType, text string }{
	{"paragraph", "Opening paragraph, see \\[^1] here."},
	{"footnote_definition", "[^1]: A note."},
	{"paragraph", "A note."},
}

// A block's text read alone holds none of its document's footnote definitions. The opening
// paragraph's text recorded at version 1, which another renderer version stored, is the literal
// text `\[^1]`, escaped because the document defines 1; version 2 makes that text a reference
// to the footnote, `[^1]`. Read alone, the two read as one, though the paragraph holds another
// tree, so the paragraph is compared by its text's sum (pmdoc.FragmentReadsAs): it takes version
// 2, and its text is recorded at version 2.
func TestABlockWhoseFootnoteShapedTextBecomesAReferenceTakesTheNewVersion(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "footnoted-md")
	tree, stored := indexOtherRendererVersionOne(t, tx, artifact, footnotedDocument, footnotedDocumentBlocks)
	paragraph, recorded := stored[0].ID, footnotedDocument[stored[0].From:stored[0].To]

	tree.Children[0].Children = []*pmdoc.Node{
		{Type: "text", Text: "Opening paragraph, see "},
		{Type: "footnote_reference", Attrs: pmdoc.Attrs{Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some("1")}}},
		{Type: "text", Text: " here."},
	}
	markdown, blocks := renderedBlocks(t, tree)
	body := markdown[blocks[0].From:blocks[0].To]
	// The reference and the recorded literal read alone as one
	// (TestAStoredTextReadsAsAnotherSpellingOfTheSameTree), which is the case FragmentReadsAs refuses.
	if blocks[0].ID != paragraph || body != "Opening paragraph, see [^1] here." {
		t.Fatalf("version 2's first block is %s written %q; the test needs paragraph %s written as a reference", blocks[0].ID, body, paragraph)
	}
	versionTwoAt, _ := indexVersionTwo(t, tx, artifact, markdown, blocks)

	changedVersion, changedAt, sum, textsAtTwo := indexedChange(t, tx, artifact, paragraph, 2)
	if changedVersion != 2 || !changedAt.Equal(versionTwoAt) || sum != BlockTextSum(body) {
		t.Errorf("paragraph %s, recorded at version 1 as %q and written %q, changed at version %d (%s) with the sum %s, want version 2 (%s) with the sum of its text",
			paragraph, recorded, body, changedVersion, changedAt.UTC(), sum, versionTwoAt)
	}
	if !slices.Equal(textsAtTwo, []string{body}) {
		t.Errorf("version 2 records paragraph %s as %q, want one text, %q", paragraph, textsAtTwo, body)
	}
}

// indexedChange is the changed version, time and sum the index holds for block blockID of
// document artifact, and every text document_block_texts records for it at version.
func indexedChange(t *testing.T, tx pgx.Tx, artifact, blockID string, version int) (int, time.Time, string, []string) {
	t.Helper()
	ctx := context.Background()
	var changedVersion int
	var changedAt time.Time
	var sum string
	if err := tx.QueryRow(ctx, `
		select changed_version, changed_at, text_sha256 from document_blocks where artifact_id = $1 and block_id = $2
	`, artifact, blockID).Scan(&changedVersion, &changedAt, &sum); err != nil {
		t.Fatalf("read block %s: %v", blockID, err)
	}
	var texts []string
	if err := tx.QueryRow(ctx, `
		select coalesce(array_agg(text), '{}') from document_block_texts where artifact_id = $1 and block_id = $2 and version = $3
	`, artifact, blockID, version).Scan(&texts); err != nil {
		t.Fatalf("read the texts version %d records for block %s: %v", version, blockID, err)
	}
	return changedVersion, changedAt, sum, texts
}

// renderedBlocks is tree rendered as this build renders it, with its blocks as the version
// writer hands them to IndexBlocks.
func renderedBlocks(t *testing.T, tree *pmdoc.Node) (string, []model.ArtifactBlock) {
	t.Helper()
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render %+v: %v", tree, err)
	}
	blocks := make([]model.ArtifactBlock, len(offsets))
	for index, offset := range offsets {
		blocks[index] = model.ArtifactBlock{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	return markdown, blocks
}

// A block nested in a container, read alone, loses the container's prefix. Version 1,
// `- a\n  - b\n    - c\n`, which another renderer version stored, holds c under b; version 2,
// `- a\n  - b\n  - c\n`, lifts c beside b. The inner list's slices, `- b\n    - c` and
// `- b\n  - c`, read alone as one tree, c under b, though the two documents hold two trees: in
// version 2 the prefix of c's line is also the content indent of b's `- ` item. So the inner list,
// a block inside a list item, takes version 2, and its text is recorded at version 2.
func TestAListInsideAListItemTakesTheNewVersionThoughItsTextReadsAloneAsBefore(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "nested-md")
	const versionOne, versionTwo = "- a\n  - b\n    - c\n", "- a\n  - b\n  - c\n"
	tree, stored := indexOtherRendererVersionOne(t, tx, artifact, versionOne, []struct{ nodeType, text string }{
		{"bullet_list", "- a\n  - b\n    - c"},
		{"paragraph", "a"},
		{"bullet_list", "- b\n    - c"},
		{"paragraph", "b"},
		{"bullet_list", "- c"},
		{"paragraph", "c"},
	})
	inner, recorded := stored[2].ID, versionOne[stored[2].From:stored[2].To]

	// c's item leaves the list under b and stands beside b in the inner list.
	innerList := tree.Children[0].Children[0].Children[1]
	itemB := innerList.Children[0]
	itemC := itemB.Children[1].Children[0]
	itemB.Children = itemB.Children[:1]
	innerList.Children = append(innerList.Children, itemC)
	markdown, blocks := renderedBlocks(t, tree)
	// The two slices read alone as one tree, which is why a block inside a list item is no
	// candidate (aloneCandidates).
	if markdown != versionTwo || len(blocks) < 3 || blocks[2].ID != inner || markdown[blocks[2].From:blocks[2].To] != "- b\n  - c" {
		t.Fatalf("version 2 = %q with blocks %+v; the test needs %q with list %s written %q", markdown, blocks, versionTwo, inner, "- b\n  - c")
	}
	body := markdown[blocks[2].From:blocks[2].To]
	versionTwoAt, _ := indexVersionTwo(t, tx, artifact, markdown, blocks)

	changedVersion, changedAt, sum, texts := indexedChange(t, tx, artifact, inner, 2)
	if changedVersion != 2 || !changedAt.Equal(versionTwoAt) || sum != BlockTextSum(body) {
		t.Errorf("list %s inside item a, recorded at version 1 as %q and written %q, changed at version %d (%s) with the sum %s, want version 2 (%s) with the sum of its text",
			inner, recorded, body, changedVersion, changedAt.UTC(), sum, versionTwoAt)
	}
	if !slices.Equal(texts, []string{body}) {
		t.Errorf("version 2 records list %s as %q, want one text, %q", inner, texts, body)
	}
}

// A block that stands at the top level now but stood inside a container at its changed version
// was recorded with that container's prefix on its later lines. Version 1, which another renderer
// version stored, holds the list X inside item a, its items b and c beside each other, recorded
// as `- b\n  - c`; version 2 holds X alone at the top level with the same bytes, `- b\n  - c`, c
// under b. The bytes did not change and the tree did, as each version's parse reads it in place,
// so X takes version 2, and its text is recorded at version 2.
func TestABlockThatStoodInsideAListItemTakesTheNewVersionAtTheTopLevel(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "lifted-md")
	const versionOne, versionTwo = "- a\n  - b\n  - c\n", "- b\n  - c\n"
	tree, stored := indexOtherRendererVersionOne(t, tx, artifact, versionOne, []struct{ nodeType, text string }{
		{"bullet_list", "- a\n  - b\n  - c"},
		{"paragraph", "a"},
		{"bullet_list", "- b\n  - c"},
		{"paragraph", "b"},
		{"paragraph", "c"},
	})
	list, recorded := stored[2].ID, versionOne[stored[2].From:stored[2].To]

	// X keeps its id and stands alone at the top level, c's item in a new list under b.
	x := tree.Children[0].Children[0].Children[1]
	itemB, itemC := x.Children[0], x.Children[1]
	itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
	x.Children = []*pmdoc.Node{itemB}
	tree.Children = []*pmdoc.Node{x}
	pmdoc.EnsureBlockIDs(tree)
	markdown, blocks := renderedBlocks(t, tree)
	// The recorded bytes are X's bytes now; only the container around them moved.
	if markdown != versionTwo || len(blocks) == 0 || blocks[0].ID != list || markdown[blocks[0].From:blocks[0].To] != recorded {
		t.Fatalf("version 2 = %q with blocks %+v; the test needs %q with list %s written %q", markdown, blocks, versionTwo, list, recorded)
	}
	body := markdown[blocks[0].From:blocks[0].To]
	versionTwoAt, _ := indexVersionTwo(t, tx, artifact, markdown, blocks)

	changedVersion, changedAt, sum, texts := indexedChange(t, tx, artifact, list, 2)
	if changedVersion != 2 || !changedAt.Equal(versionTwoAt) || sum != BlockTextSum(body) {
		t.Errorf("list %s, recorded inside item a at version 1 as %q and written %q at the top level, changed at version %d (%s) with the sum %s, want version 2 (%s) with the sum of its text",
			list, recorded, body, changedVersion, changedAt.UTC(), sum, versionTwoAt)
	}
	if !slices.Equal(texts, []string{body}) {
		t.Errorf("version 2 records list %s as %q, want one text, %q", list, texts, body)
	}
}

// Equal slices can read differently inside their containers. A repeated slice is placed by the
// parents its row names, and a container move above a child's unchanged parent still changes its
// context. A move that reads the same and a row with no placement retain the byte rule's version.
// A list lifted out of its item, or a top-level list another renderer indented, whose items now
// nest otherwise, reads otherwise and takes the new version, as this build writes it.
func TestEqualBlockBytesAreComparedInTheirDocumentContext(t *testing.T) {
	t.Parallel()
	type cut = struct{ nodeType, text string }
	liftAndNest := func(tree *pmdoc.Node) *pmdoc.Node {
		list := tree.Children[0].Children[0].Children[1]
		itemB, itemC := list.Children[0], list.Children[1]
		itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
		list.Children = []*pmdoc.Node{itemB}
		tree.Children = []*pmdoc.Node{list}
		return list
	}
	for _, row := range []struct {
		name, before, after string
		cuts, afterCuts     []cut
		block               int
		move                func(*pmdoc.Node) *pmdoc.Node
		changed, unnamed    bool
	}{
		{
			name:   "main's dash spelling has the same container ambiguity",
			before: "- a\n  - b\n  - c\n", after: "- b\n  - c\n",
			cuts:      []cut{{"bullet_list", "- a\n  - b\n  - c"}, {"paragraph", "a"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"}},
			afterCuts: []cut{{"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"bullet_list", "- c"}, {"paragraph", "c"}},
			block:     2, move: liftAndNest, changed: true,
		},
		{
			name:   "a moved paragraph reads the same",
			before: "- a\n\n  b\n  c\n", after: "b\n  c\n",
			cuts:      []cut{{"bullet_list", "- a\n\n  b\n  c"}, {"paragraph", "a"}, {"paragraph", "b\n  c"}},
			afterCuts: []cut{{"paragraph", "b\n  c"}}, block: 2,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				paragraph := tree.Children[0].Children[0].Children[1]
				tree.Children = []*pmdoc.Node{paragraph}
				return paragraph
			},
		},
		{
			name:   "repeated slices in different containers are told apart by their parents",
			before: "- a\n  - b\n  - c\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\n- b\n  - c\n:::\n",
			cuts: []cut{
				{"bullet_list", "- a\n  - b\n  - c"}, {"paragraph", "a"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"},
				{"callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\n- b\n  - c\n:::"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"bullet_list", "- c"}, {"paragraph", "c"},
			},
			block: 6,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				list := tree.Children[1].Children[0]
				tree.Children = []*pmdoc.Node{list}
				return list
			},
		},
		{
			name:   "a row without a node keeps the byte rule",
			before: "- a\n  - b\n  - c\n",
			cuts:   []cut{{"bullet_list", "- a\n  - b\n  - c"}, {"paragraph", "a"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"}},
			block:  2, move: liftAndNest, unnamed: true,
		},
		{
			name:   "the child's parent keeps its id while its own container changes",
			before: "- a\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  - b\n  - c\n  :::\n",
			cuts: []cut{{"bullet_list", "- a\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  - b\n  - c\n  :::"}, {"paragraph", "a"},
				{"callout", ":::callout{#c1 kind=\"note\" title=\"T\"}\n  - b\n  - c\n  :::"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"}},
			block: 3, changed: true,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				callout := tree.Children[0].Children[0].Children[1]
				list := callout.Children[0]
				itemB, itemC := list.Children[0], list.Children[1]
				itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
				list.Children = []*pmdoc.Node{itemB}
				tree.Children = []*pmdoc.Node{callout}
				return list
			},
		},
		{
			name:   "a list lifted out of its item nests what it held beside",
			before: "- a\n  - b\n  - c\n",
			cuts:   []cut{{"bullet_list", "- a\n  - b\n  - c"}, {"paragraph", "a"}, {"bullet_list", "- b\n  - c"}, {"paragraph", "b"}, {"paragraph", "c"}},
			block:  2, move: liftAndNest, changed: true,
		},
		{
			name:   "a top-level list whose first line another renderer indented",
			before: "  - a\n  - b\n",
			cuts:   []cut{{"bullet_list", "- a\n  - b"}, {"paragraph", "a"}, {"paragraph", "b"}},
			block:  0, changed: true,
			move: func(tree *pmdoc.Node) *pmdoc.Node {
				list := tree.Children[0]
				nestNextItem(list)
				return list
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "moved-md")
			tree, recorded := indexOtherRendererVersionOne(t, tx, artifact, row.before, row.cuts)
			block := recorded[row.block]
			if row.unnamed {
				if _, err := tx.Exec(ctx, `update document_blocks set node_kind = null, node_address = null, parent_block_id = null
					where artifact_id = $1 and block_id = $2`, artifact, block.ID); err != nil {
					t.Fatal(err)
				}
			}
			moved := row.move(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks := renderedBlocks(t, tree)
			if row.after != "" {
				markdown, blocks = row.after, respelledVersionBlocks(t, tree, row.after, row.afterCuts)
			}
			var body string
			for _, now := range blocks {
				if now.ID == block.ID {
					body = markdown[now.From:now.To]
				}
			}
			if moved.ID() != block.ID || body != row.before[block.From:block.To] {
				t.Fatalf("the moved block is %s written %q, want %s with its recorded bytes %q",
					moved.ID(), body, block.ID, row.before[block.From:block.To])
			}
			versionTwoAt, _ := indexVersionTwo(t, tx, artifact, markdown, blocks)
			wantVersion, wantAt := 1, versionOneAt
			if row.changed {
				wantVersion, wantAt = 2, versionTwoAt
			}
			version, at, sum, texts := indexedChange(t, tx, artifact, block.ID, 2)
			if version != wantVersion || !at.Equal(wantAt) || sum != BlockTextSum(body) || (len(texts) == 1) != row.changed {
				t.Errorf("the moved block stands at version %d (%s), sum %s, recorded texts %q; want version %d (%s), the same bytes, changed %t",
					version, at, sum, texts, wantVersion, wantAt, row.changed)
			}
			insertRenderedVersion(t, tx, artifact, 3, markdown, pmdoc.RendererVersion, versionTwoAt.Add(time.Hour))
			if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, versionTwoAt.Add(time.Hour), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index the unchanged version 3: won %t, %v", won, err)
			}
			if version, _, _, texts := indexedChange(t, tx, artifact, block.ID, 3); version != wantVersion || len(texts) != 0 {
				t.Errorf("the unchanged version 3 leaves the block at version %d with texts %q, want version %d and no text at version 3", version, texts, wantVersion)
			}
		})
	}
}

// The earlier build writes a link's bracketed words, a table's cells, a bullet marker and a rule
// in its own spelling. A version it writes after this build's, which rewords a separate paragraph,
// changes the bytes of those blocks and not their trees in place: each keeps its version. The
// reworded paragraph reads otherwise and takes the new version.
func TestABlockRespelledByAnotherWriterKeepsItsVersion(t *testing.T) {
	t.Parallel()
	const thisBuild = "See [**RFC** \\[7231\\]](https://x.test) for details.\n\n| header |\n| ------ |\n| cell   |\n\n- a\n- b\n\nfirst\n\n***\n\nClosing paragraph.\n"
	earlierSpelling := strings.NewReplacer("\\[7231\\]", "[7231]", "| ------ |", "| --- |", "| cell   |", "| cell |",
		"- a\n- b", "* a\n* b", "***", "---", "Closing paragraph.", "Closing paragraph, reworded.")
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "respelled-later-md")
	tree, err := pmdoc.ParseRendering(thisBuild)
	if err != nil {
		t.Fatal(err)
	}
	markdown, blocks := renderedBlocks(t, tree)
	if markdown != thisBuild {
		t.Fatalf("this build writes %q, want %q", markdown, thisBuild)
	}
	insertRenderedVersion(t, tx, artifact, 1, markdown, pmdoc.RendererVersion, versionOneAt)
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 1, versionOneAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 1: won %t, %v", won, err)
	}

	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "text" && node.Text == "Closing paragraph." {
			node.Text = "Closing paragraph, reworded."
		}
		return true
	})
	cuts := make([]struct{ nodeType, text string }, len(blocks))
	reworded := ""
	for index, block := range blocks {
		cuts[index] = struct{ nodeType, text string }{block.Type, earlierSpelling.Replace(markdown[block.From:block.To])}
		if markdown[block.From:block.To] == "Closing paragraph." {
			reworded = block.ID
		}
	}
	later := earlierSpelling.Replace(markdown)
	laterBlocks := respelledVersionBlocks(t, tree, later, cuts)
	at := versionOneAt.Add(time.Hour)
	insertRenderedVersion(t, tx, artifact, 2, later, pmdoc.RendererVersion-1, at)
	if _, won, _, err := IndexBlocks(ctx, tx, artifact, 2, at, later, laterBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 2: won %t, %v", won, err)
	}
	for _, block := range laterBlocks {
		body := later[block.From:block.To]
		wantVersion, wantAt, wantTexts := 1, versionOneAt, []string{}
		if block.ID == reworded {
			wantVersion, wantAt, wantTexts = 2, at, []string{body}
		}
		version, changedAt, sum, texts := indexedChange(t, tx, artifact, block.ID, 2)
		if version != wantVersion || !changedAt.Equal(wantAt) || sum != BlockTextSum(body) || !slices.Equal(texts, wantTexts) {
			t.Errorf("%s written %q stands at version %d (%s), sum %s, texts %q; want version %d (%s), its sum, texts %q",
				block.Type, body, version, changedAt, sum, texts, wantVersion, wantAt, wantTexts)
		}
	}
}

// A pass over a version that no pass indexed reads no block's earlier reading: version 2 changed
// item b and version 3 restores it in another writer's spelling, an earlier renderer's or a later
// one's, so the list keeps no version a reading of versions 1 and 3 alone would give it, and takes
// version 3, where its text stands; the later renderer's pass counts the list unknown.
func TestAPassOverAnUnindexedVersionKeepsNoVersionByReading(t *testing.T) {
	t.Parallel()
	t.Run("restored by an earlier renderer", func(t *testing.T) {
		ctx := context.Background()
		tx := windowFixture(t)
		artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "skipped-md")
		tree, err := pmdoc.ParseRendering("* a\n* b\n\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		markdown, blocks := renderedBlocks(t, tree)
		insertRenderedVersion(t, tx, artifact, 1, markdown, pmdoc.RendererVersion, versionOneAt)
		if _, won, _, err := IndexBlocks(ctx, tx, artifact, 1, versionOneAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
			t.Fatalf("index version 1: won %t, %v", won, err)
		}
		itemB := tree.Children[0].Children[1].Children[0].Children[0]
		itemB.Text = "c"
		changed, _ := renderedBlocks(t, tree)
		insertRenderedVersion(t, tx, artifact, 2, changed, pmdoc.RendererVersion, versionOneAt.Add(time.Hour))
		itemB.Text = "b"
		cuts := make([]struct{ nodeType, text string }, len(blocks))
		for index, block := range blocks {
			cuts[index] = struct{ nodeType, text string }{block.Type, strings.ReplaceAll(markdown[block.From:block.To], "- ", "* ")}
		}
		restored := strings.ReplaceAll(markdown, "- ", "* ")
		restoredBlocks := respelledVersionBlocks(t, tree, restored, cuts)
		at := versionOneAt.Add(2 * time.Hour)
		insertRenderedVersion(t, tx, artifact, 3, restored, pmdoc.RendererVersion-1, at)
		if _, won, _, err := IndexBlocks(ctx, tx, artifact, 3, at, restored, restoredBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
			t.Fatalf("index version 3: won %t, %v", won, err)
		}
		list := restoredBlocks[0]
		body := restored[list.From:list.To]
		if version, changedAt, sum, texts := indexedChange(t, tx, artifact, list.ID, 3); version != 3 || !changedAt.Equal(at) ||
			sum != BlockTextSum(body) || !slices.Equal(texts, []string{body}) {
			t.Errorf("the list written %q stands at version %d (%s), sum %s, texts %q; want version 3 (%s), its sum and its text",
				body, version, changedAt, sum, texts, at)
		}
	})
	t.Run("restored by a later renderer", func(t *testing.T) {
		tx := windowFixture(t)
		artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "skipped-md")
		tree, err := pmdoc.ParseRendering("- a\n- b\n\nClosing paragraph.\n")
		if err != nil {
			t.Fatal(err)
		}
		markdown, blocks := renderedBlocks(t, tree)
		indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion, versionOneAt, markdown, blocks)
		itemB := tree.Children[0].Children[1].Children[0].Children[0]
		itemB.Text = "c"
		changed, _ := renderedBlocks(t, tree)
		insertRenderedVersion(t, tx, artifact, 2, changed, pmdoc.RendererVersion, versionOneAt.Add(time.Hour))
		itemB.Text = "b"
		const restored = "* a\n* b\n\nClosing paragraph.\n"
		restoredBlocks, placed := pmdoc.PlacedIn(restored, markdown, blocks)
		if !placed {
			t.Fatalf("%q is not placed as %q", restored, markdown)
		}
		at := versionOneAt.Add(2 * time.Hour)
		if counts := indexVersion(t, tx, artifact, 3, pmdoc.RendererVersion+1, at, restored, restoredBlocks); counts != (ReadingCounts{Unknown: 1}) {
			t.Errorf("version 3 counts the readings %+v, want the list unknown", counts)
		}
		list := restoredBlocks[0]
		body := restored[list.From:list.To]
		if version, changedAt, sum, texts := indexedChange(t, tx, artifact, list.ID, 3); version != 3 || !changedAt.Equal(at) ||
			sum != BlockTextSum(body) || !slices.Equal(texts, []string{body}) {
			t.Errorf("the list written %q stands at version %d (%s), sum %s, texts %q; want version 3 (%s), its sum and its text",
				body, version, changedAt, sum, texts, at)
		}
	})
}

// The block-index reconciliation takes each version a write left to it in its own step, in order:
// a version whose write listed its blocks is planned against the version before it, and over one
// with no listing the index's rows are carried first (CarryRows) and the next version is planned
// against where they stand. Each row runs those steps through the calls docs' planBlockIndex
// makes, on a quoted list that a comment cites. A version that only respells the list, then an
// edit of another block, keep the list's changed version, its time and its citation, and record no
// text of it. A change and then its restore take the restoring version, with its time, its text
// recorded there and the citation moved, whether this build or an older renderer wrote version 1.
// A version 2 that is missing, that the parser refuses, or that holds the list twice shows no
// continuity: every row it does not carry reads as different, none as the same, so the list takes
// the version its text stands since and its citation moves.
func TestEachOrderedStepDecidesAQuotedListsVersionAndCitation(t *testing.T) {
	t.Parallel()
	const unreadable = ":::unknown{#b1}\nBody.\n:::\n"
	if _, err := pmdoc.ReadVersion(unreadable); err == nil {
		t.Fatalf("the parser reads %q whole; the test needs a version it refuses", unreadable)
	}
	if _, err := pmdoc.ParseRendering(unreadable); err == nil {
		t.Fatalf("the renderer reads %q back; the test needs a version it refuses", unreadable)
	}
	type history int
	const (
		respelled history = iota
		changed
		missing
		refused
		listedTwice
	)
	for _, row := range []struct {
		name string
		// legacy has an older renderer write version 1 in the other bullet's spelling.
		legacy  bool
		history history
		// want is the version the list ends at: 1 keeps it, and its citation.
		want int
	}{
		{name: "a respelling and then an unrelated edit keep the list's version", legacy: true, history: respelled, want: 1},
		{name: "a change and then its restore take the restoring version", history: changed, want: 3},
		{name: "an older renderer's list changed and then restored takes the restoring version", legacy: true, history: changed, want: 3},
		{name: "a missing version 2 shows no continuity", legacy: true, history: missing, want: 3},
		{name: "a version 2 the parser refuses shows no continuity", legacy: true, history: refused, want: 3},
		{name: "a version 2 holding the list twice shows no continuity", legacy: true, history: listedTwice, want: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			tx := windowFixture(t)
			artifact, refKey := createReferenceArtifact(t, tx, "WIND-1", "WIND", "ordered-steps-md")
			spell := bulletSpeller(t)
			var tree *pmdoc.Node
			if row.legacy {
				tree, _ = indexOtherRendererVersionOne(t, tx, artifact, spell("> {o} alpha\n> {o} bravo\n\nClosing paragraph.\n"),
					[]struct{ nodeType, text string }{
						{"blockquote", spell("> {o} alpha\n> {o} bravo")}, {"bullet_list", spell("{o} alpha\n> {o} bravo")},
						{"paragraph", "alpha"}, {"paragraph", "bravo"}, {"paragraph", "Closing paragraph."},
					})
			} else {
				var err error
				if tree, err = pmdoc.ParseRendering(spell("> {w} alpha\n> {w} bravo\n\nClosing paragraph.\n")); err != nil {
					t.Fatal(err)
				}
				markdown, blocks := renderedBlocks(t, tree)
				indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion, versionOneAt, markdown, blocks)
			}
			_, first := renderedBlocks(t, tree)
			if len(first) != 5 || first[1].Type != "bullet_list" {
				t.Fatalf("version 1 holds the blocks %+v, want a quote, its list, two items' paragraphs and a closing paragraph", first)
			}
			list := first[1].ID
			citation := Target{Kind: "block", ID: refKey + "#" + list}
			insertReference(t, tx, "comment", createReferenceComment(t, tx, "WIND-1"), citation.Kind, citation.ID)

			item := tree.Children[0].Children[0].Children[1].Children[0].Children[0]
			closing := tree.Children[1].Children[0]
			atTwo, atThree := versionOneAt.Add(time.Hour), versionOneAt.Add(2*time.Hour)
			var carried *CarriedRows
			var secondCounts ReadingCounts
			var secondCited []Target
			switch row.history {
			case respelled, changed:
				if row.history == changed {
					item.Text = "brava"
				}
				markdown, blocks := renderedBlocks(t, tree)
				secondCounts, secondCited = orderedStep(t, tx, artifact, 2, atTwo, markdown, blocks, nil)
				item.Text = "bravo"
			case missing:
				carried = carryStep(t, tx, artifact, 2, "")
			case refused:
				insertRenderedVersion(t, tx, artifact, 2, unreadable, pmdoc.RendererVersion, atTwo)
				carried = carryStep(t, tx, artifact, 2, unreadable)
			case listedTwice:
				markdown, _ := renderedBlocks(t, tree)
				twice := markdown[:strings.Index(markdown, "\n\nClosing paragraph.")] + "\n\n" + markdown
				insertRenderedVersion(t, tx, artifact, 2, twice, pmdoc.RendererVersion, atTwo)
				carried = carryStep(t, tx, artifact, 2, twice)
			}
			if row.history != changed {
				closing.Text = "Closing paragraph, reworded."
			}
			markdown, blocks := renderedBlocks(t, tree)
			thirdCounts, thirdCited := orderedStep(t, tx, artifact, 3, atThree, markdown, blocks, carried)

			body := markdown[blocks[1].From:blocks[1].To]
			switch row.history {
			case respelled:
				if secondCounts != (ReadingCounts{Same: 2}) || thirdCounts != (ReadingCounts{Different: 1}) {
					t.Errorf("the steps count %+v and %+v, want the quote and its list the same, then the closing paragraph different",
						secondCounts, thirdCounts)
				}
			case changed:
				if secondCounts != (ReadingCounts{Different: 3}) || thirdCounts != (ReadingCounts{Different: 3}) {
					t.Errorf("the steps count %+v and %+v, want the quote, its list and the item's paragraph different at each",
						secondCounts, thirdCounts)
				}
				if !slices.Contains(secondCited, citation) {
					t.Errorf("the change at version 2 left the list's citation unmoved: %+v", secondCited)
				}
			default:
				if thirdCounts != (ReadingCounts{Different: 5}) {
					t.Errorf("version 3 counts %+v, want each of its five blocks different and none the same", thirdCounts)
				}
			}
			if row.want == 1 {
				if slices.Contains(secondCited, citation) || slices.Contains(thirdCited, citation) {
					t.Errorf("the respelled list's citation moved: %+v at version 2, %+v at version 3", secondCited, thirdCited)
				}
				var later int
				if err := tx.QueryRow(ctx, `
					select count(*) from document_block_texts where artifact_id = $1 and block_id = $2 and version > 1
				`, artifact, list).Scan(&later); err != nil {
					t.Fatal(err)
				}
				if version, at, sum, _ := indexedChange(t, tx, artifact, list, 3); version != 1 || !at.Equal(versionOneAt) ||
					sum != BlockTextSum(body) || later != 0 {
					t.Errorf("the respelled list stands at version %d (%s), sum %s, with %d later texts; want version 1 (%s), its sum now and no later text",
						version, at, sum, later, versionOneAt)
				}
				return
			}
			if !slices.Contains(thirdCited, citation) {
				t.Errorf("version 3 left the list's citation unmoved: %+v", thirdCited)
			}
			wantAt := atThree
			if row.want == 2 {
				wantAt = atTwo
			}
			if version, at, sum, texts := indexedChange(t, tx, artifact, list, row.want); version != row.want || !at.Equal(wantAt) ||
				sum != BlockTextSum(body) || !slices.Equal(texts, []string{body}) {
				t.Errorf("the list stands at version %d (%s), sum %s, texts at version %d %q; want version %d (%s), its sum and its text %q",
					version, at, sum, row.want, texts, row.want, wantAt, body)
			}
		})
	}
}

// orderedStep stores markdown as version number of document artifact, as this build writes it at
// at, and indexes blocks for it as the reconciliation's step does (docs' planBlockIndex): planned
// against carried where the index does not hold the version before it, kept across another
// renderer's spelling where that applies (KeepRespelled), and written. It answers the readings the
// plan counted and the cited blocks it moved.
func orderedStep(t *testing.T, tx pgx.Tx, artifact string, number int, at time.Time, markdown string, blocks []model.ArtifactBlock, carried *CarriedRows) (ReadingCounts, []Target) {
	t.Helper()
	ctx := context.Background()
	insertRenderedVersion(t, tx, artifact, number, markdown, pmdoc.RendererVersion, at)
	index, err := ReadBlockIndex(ctx, tx, artifact)
	if err != nil {
		t.Fatal(err)
	}
	record, err := ReadIndexedVersion(ctx, tx, artifact, number)
	if err != nil {
		t.Fatal(err)
	}
	version := VersionBlocks{ArtifactID: artifact, Record: record, Number: number, At: at, Markdown: markdown, Blocks: blocks}
	if !index.IndexedThrough(number) {
		version.Carried = carried
	}
	indexing, err := PlanBlocks(ctx, tx, index, BlockIndexMarkingRule, at, version)
	if err != nil || !indexing.Won() {
		t.Fatalf("plan version %d: won %t, %v", number, indexing.Won(), err)
	}
	if err := indexing.KeepRespelled(ctx, tx); err != nil {
		t.Fatal(err)
	}
	cited, err := indexing.Cited(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		indexing.Queue(batch)
		return nil
	}); err != nil {
		t.Fatalf("write version %d: %v", number, err)
	}
	return indexing.Readings(), cited
}

// carryStep carries the index's rows of document artifact through version number, whose stored
// text is markdown, "" where the version holds none, as the reconciliation does over a version
// whose write listed no blocks (docs' advanceIndexTo).
func carryStep(t *testing.T, tx pgx.Tx, artifact string, number int, markdown string) *CarriedRows {
	t.Helper()
	ctx := context.Background()
	index, err := ReadBlockIndex(ctx, tx, artifact)
	if err != nil {
		t.Fatal(err)
	}
	carried, err := CarryRows(ctx, tx, index, artifact, number, markdown, nil)
	if err != nil {
		t.Fatalf("carry the rows through version %d: %v", number, err)
	}
	return &carried
}

// A version that changes a block's text, a mark, an attribute, the id of a typed block it holds,
// or its nesting changes the block's reading in place, and the block takes that version, whether
// an earlier or a later renderer wrote it; a later renderer's pass counts the change different and
// none unknown or ambiguous. So does a block a quote or a list item encloses, whose text holds its
// container's prefix on its later lines and which a reading in place compares as it compares a
// top-level block: block names it by its index in version 1's blocks.
func TestAGenuineChangeTakesTheNewVersion(t *testing.T) {
	t.Parallel()
	inQuote := func(change func(*pmdoc.Node)) func(*pmdoc.Node) {
		return func(tree *pmdoc.Node) { change(tree.Children[0]) }
	}
	for _, row := range []struct {
		name, markdown string
		block          int
		change         func(tree *pmdoc.Node)
	}{
		{"text", "Alpha beta.\n", 0, func(tree *pmdoc.Node) {
			tree.Children[0].Children[0].Text = "Alpha gamma."
		}},
		{"mark", "Alpha beta.\n", 0, func(tree *pmdoc.Node) {
			tree.Children[0].Children = []*pmdoc.Node{
				{Type: "text", Text: "Alpha "}, {Type: "text", Text: "beta", Marks: []pmdoc.Mark{{Type: "strong"}}}, {Type: "text", Text: "."},
			}
		}},
		{"attribute", "# Title\n", 0, func(tree *pmdoc.Node) {
			tree.Children[0].Attrs.Core = pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}
		}},
		{"id of a typed block it holds", "> :::callout{#c1 kind=\"note\" title=\"T\"}\n> Body.\n> :::\n", 0, func(tree *pmdoc.Node) {
			tree.Children[0].Children[0].Attrs.BlockID = pmdoc.Some("c2")
		}},
		{"nesting", "* a\n* b\n", 0, func(tree *pmdoc.Node) {
			list := tree.Children[0]
			itemA, itemB := list.Children[0], list.Children[1]
			itemA.Children = append(itemA.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemB}})
			list.Children = []*pmdoc.Node{itemA}
		}},
		{"text of a list in a quote", "> - a\n> - b\n", 1, inQuote(func(quote *pmdoc.Node) {
			quote.Children[0].Children[1].Children[0].Children[0].Text = "c"
		})},
		{"text of a list in a quote that a paragraph follows", "> - a\n> - b\n>\n> Para.\n", 1, inQuote(func(quote *pmdoc.Node) {
			quote.Children[0].Children[1].Children[0].Children[0].Text = "c"
		})},
		{"mark of a list in a quote", "> - alpha beta\n> - gamma\n", 1, inQuote(func(quote *pmdoc.Node) {
			quote.Children[0].Children[0].Children[0].Children = []*pmdoc.Node{
				{Type: "text", Text: "alpha "}, {Type: "text", Text: "beta", Marks: []pmdoc.Mark{{Type: "strong"}}},
			}
		})},
		{"attribute of a heading in a quote", "> # Title\n>\n> Body.\n", 1, inQuote(func(quote *pmdoc.Node) {
			quote.Children[0].Attrs.Core = pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}
		})},
		{"id of a typed block a quote in a list item holds", "- item\n\n  > :::callout{#c1 kind=\"note\" title=\"T\"}\n  > Body.\n  > :::\n", 2, func(tree *pmdoc.Node) {
			tree.Children[0].Children[0].Children[1].Children[0].Attrs.BlockID = pmdoc.Some("c2")
		}},
		{"nesting of a list in a quote", "> - a\n> - b\n", 1, inQuote(func(quote *pmdoc.Node) {
			list := quote.Children[0]
			itemA, itemB := list.Children[0], list.Children[1]
			itemA.Children = append(itemA.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemB}})
			list.Children = []*pmdoc.Node{itemA}
		})},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "genuine-md")
			tree, err := pmdoc.ParseRendering(row.markdown)
			if err != nil {
				t.Fatal(err)
			}
			markdown, blocks := renderedBlocks(t, tree)
			insertRenderedVersion(t, tx, artifact, 1, markdown, pmdoc.RendererVersion, versionOneAt)
			if _, won, _, err := IndexBlocks(ctx, tx, artifact, 1, versionOneAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index version 1: won %t, %v", won, err)
			}
			block := blocks[row.block]
			row.change(tree)
			pmdoc.EnsureBlockIDs(tree)
			later, laterBlocks := renderedBlocks(t, tree)
			var body string
			for _, now := range laterBlocks {
				if now.ID == block.ID {
					body = later[now.From:now.To]
				}
			}
			if body == "" {
				t.Fatalf("version 2 %q holds no block %s", later, block.ID)
			}
			at := versionOneAt.Add(time.Hour)
			insertRenderedVersion(t, tx, artifact, 2, later, pmdoc.RendererVersion-1, at)
			if _, won, _, err := IndexBlocks(ctx, tx, artifact, 2, at, later, laterBlocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
				t.Fatalf("index version 2: won %t, %v", won, err)
			}
			if version, changedAt, _, texts := indexedChange(t, tx, artifact, block.ID, 2); version != 2 || !changedAt.Equal(at) ||
				!slices.Equal(texts, []string{body}) {
				t.Errorf("%s written %q at version 1 and %q at version 2 stands at version %d (%s), texts %q; want version 2 with its text",
					block.Type, markdown[block.From:block.To], body, version, changedAt, texts)
			}
		})
	}
	t.Run("a later renderer's version", func(t *testing.T) {
		for _, row := range []struct {
			name, markdown string
			change         func(tree *pmdoc.Node)
		}{
			{"text", "- Alpha beta.\n", func(tree *pmdoc.Node) {
				tree.Children[0].Children[0].Children[0].Children[0].Text = "Alpha gamma."
			}},
			{"mark", "Alpha beta.\n", func(tree *pmdoc.Node) {
				tree.Children[0].Children = []*pmdoc.Node{
					{Type: "text", Text: "Alpha "}, {Type: "text", Text: "beta", Marks: []pmdoc.Mark{{Type: "strong"}}}, {Type: "text", Text: "."},
				}
			}},
			{"attribute", "# Title\n", func(tree *pmdoc.Node) {
				tree.Children[0].Attrs.Core = pmdoc.HeadingAttrs{Level: pmdoc.Some(2.0)}
			}},
			{"id of a typed block it holds", "> :::callout{#c1 kind=\"note\" title=\"T\"}\n> Body.\n> :::\n", func(tree *pmdoc.Node) {
				tree.Children[0].Children[0].Attrs.BlockID = pmdoc.Some("c2")
			}},
			{"nesting", "- a\n- b\n", func(tree *pmdoc.Node) {
				nestNextItem(tree.Children[0])
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				tx := windowFixture(t)
				artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "genuine-md")
				tree, err := pmdoc.ParseRendering(row.markdown)
				if err != nil {
					t.Fatal(err)
				}
				markdown, blocks := renderedBlocks(t, tree)
				indexVersion(t, tx, artifact, 1, pmdoc.RendererVersion, versionOneAt, markdown, blocks)
				block := blocks[0]
				row.change(tree)
				pmdoc.EnsureBlockIDs(tree)
				later, laterBlocks := renderedBlocks(t, tree)
				var body string
				for _, now := range laterBlocks {
					if now.ID == block.ID {
						body = later[now.From:now.To]
					}
				}
				if body == "" {
					t.Fatalf("version 2 %q holds no block %s", later, block.ID)
				}
				at := versionOneAt.Add(time.Hour)
				if counts := indexVersion(t, tx, artifact, 2, pmdoc.RendererVersion+1, at, later, laterBlocks); counts.Different == 0 || counts.Unknown != 0 || counts.Ambiguous != 0 {
					t.Errorf("version 2 %q counts the readings %+v, want the changed block different", later, counts)
				}
				if version, changedAt, _, texts := indexedChange(t, tx, artifact, block.ID, 2); version != 2 || !changedAt.Equal(at) ||
					!slices.Equal(texts, []string{body}) {
					t.Errorf("%s written %q at version 1 and %q at version 2 stands at version %d (%s), texts %q; want version 2 with its text",
						block.Type, markdown[block.From:block.To], body, version, changedAt, texts)
				}
			})
		}
	})
}

// A mention starts at the tightest block whose [From, To) holds its start: a child inside its
// parent, the parent between its children, and no block at all between top-level blocks or past
// the last one. A block ending where a mention starts does not hold it.
func TestInnermostBlocksPicksTheTightestRangeHoldingEachStart(t *testing.T) {
	t.Parallel()
	blocks := []model.ArtifactBlock{{ID: "a", From: 0, To: 100}, {ID: "b", From: 10, To: 20}, {ID: "c", From: 30, To: 40}, {ID: "d", From: 120, To: 130}}
	got := innermostBlocks(blocks, []int{5, 15, 20, 25, 35, 50, 110, 125, 200})
	want := []int{0, 1, 0, 0, 2, 0, -1, 3, -1}
	if !slices.Equal(got, want) {
		t.Fatalf("innermostBlocks = %v, want %v", got, want)
	}
}

// A candidate is kept when no block encloses it or only typed blocks do: a block encloses each
// block that starts after it and at or before its end, so an empty block at the end of its
// container is inside it. A block a quote, a list or a footnote definition encloses is dropped,
// however deep, a typed block inside one and the blocks that typed block holds included. Each case
// makes every block a candidate, and then its last block alone.
func TestAloneCandidatesKeepsTheBlocksOnlyTypedBlocksEnclose(t *testing.T) {
	t.Parallel()
	block := func(id, nodeType string, from, to int) model.ArtifactBlock {
		return model.ArtifactBlock{ID: id, Type: nodeType, From: from, To: to}
	}
	for _, test := range []struct {
		name   string
		blocks []model.ArtifactBlock
		kept   []string
	}{
		{"a top-level block", []model.ArtifactBlock{block("p", "paragraph", 0, 10)}, []string{"p"}},
		{"a block inside a callout",
			[]model.ArtifactBlock{block("c", "callout", 0, 40), block("p", "paragraph", 30, 36)}, []string{"c", "p"}},
		{"a block inside a callout inside a callout",
			[]model.ArtifactBlock{block("c1", "callout", 0, 90), block("c2", "callout", 30, 80), block("p", "paragraph", 60, 66)},
			[]string{"c1", "c2", "p"}},
		{"a block inside a callout inside a blockquote",
			[]model.ArtifactBlock{block("q", "blockquote", 0, 70), block("c", "callout", 2, 70), block("p", "paragraph", 34, 40)},
			[]string{"q"}},
		{"a block inside a bullet_list inside a callout",
			[]model.ArtifactBlock{block("c", "callout", 0, 60), block("l", "bullet_list", 30, 50), block("p", "paragraph", 32, 50)},
			[]string{"c", "l"}},
		{"an empty block whose From is its callout's To",
			[]model.ArtifactBlock{block("c", "callout", 0, 40), block("p", "paragraph", 40, 40)}, []string{"c", "p"}},
		{"an empty block whose From is its bullet_list's To",
			[]model.ArtifactBlock{block("l", "bullet_list", 0, 10), block("p", "paragraph", 10, 10)}, []string{"l"}},
		{"a top-level block after a callout's end",
			[]model.ArtifactBlock{block("c", "callout", 0, 40), block("p1", "paragraph", 30, 36), block("p2", "paragraph", 42, 50)},
			[]string{"c", "p1", "p2"}},
		{"a top-level block after a blockquote's end",
			[]model.ArtifactBlock{block("q", "blockquote", 0, 20), block("p1", "paragraph", 2, 20), block("p2", "paragraph", 22, 30)},
			[]string{"q", "p2"}},
		{"a block inside a footnote_definition",
			[]model.ArtifactBlock{block("f", "footnote_definition", 0, 20), block("p", "paragraph", 6, 20)}, []string{"f"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			every := make([]respellCandidate, len(test.blocks))
			for index, block := range test.blocks {
				every[index] = respellCandidate{block: block}
			}
			var kept []string
			for _, candidate := range aloneCandidates(test.blocks, every) {
				kept = append(kept, candidate.block.ID)
			}
			if !slices.Equal(kept, test.kept) {
				t.Errorf("aloneCandidates of every block of %+v keeps %v, want %v", test.blocks, kept, test.kept)
			}
			last := test.blocks[len(test.blocks)-1]
			alone := aloneCandidates(test.blocks, []respellCandidate{{block: last}})
			if want := slices.Contains(test.kept, last.ID); (len(alone) == 1) != want {
				t.Errorf("aloneCandidates of block %s alone of %+v keeps %d candidates, want it kept: %t", last.ID, test.blocks, len(alone), want)
			}
		})
	}
}

// A rendered version can repeat an id, and document_blocks holds one row per id: the first holder
// is the node. An id Postgres cannot store in a text[] (empty, holding a NUL, or not UTF-8) is
// no node, nor is one longer than blockaddr.MaxBlockIDBytes, which no key of the index can hold; those
// are counted, with the longest one's bytes. An id at the bound is a node.
func TestUniqueBlocksKeepsTheFirstHolderOfEachID(t *testing.T) {
	t.Parallel()
	atBound := strings.Repeat("é", blockaddr.MaxBlockIDBytes/2)
	got, long, longest := uniqueBlocks([]model.ArtifactBlock{
		{ID: "a", From: 0, To: 10},
		{ID: "a", From: 20, To: 30},
		{ID: "", From: 40, To: 50},
		{ID: "x\x00", From: 60, To: 70},
		{ID: "\xff", From: 70, To: 75},
		{ID: atBound + "x", From: 75, To: 78},
		{ID: atBound, From: 78, To: 79},
		{ID: strings.Repeat("f", 3200), From: 79, To: 80},
		{ID: "b", From: 80, To: 90},
	})
	type node struct {
		ID       string
		From, To int
	}
	nodes := make([]node, len(got))
	for i, block := range got {
		nodes[i] = node{block.ID, block.From, block.To}
	}
	want := []node{{"a", 0, 10}, {atBound, 78, 79}, {"b", 80, 90}}
	if !slices.Equal(nodes, want) || long != 2 || longest != 3200 {
		t.Fatalf("uniqueBlocks = %#v, %d long, longest %d; want %#v, 2 long, longest 3200", nodes, long, longest, want)
	}
}
