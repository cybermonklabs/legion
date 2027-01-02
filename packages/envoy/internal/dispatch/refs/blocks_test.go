package refs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

type part struct{ id, nodeType, text string }

func documentOf(parts []part) (string, []pmdoc.BlockOffset) {
	var markdown strings.Builder
	blocks := make([]pmdoc.BlockOffset, len(parts))
	for i, p := range parts {
		if i > 0 {
			markdown.WriteString("\n\n")
		}
		from := markdown.Len()
		markdown.WriteString(p.text)
		blocks[i] = pmdoc.BlockOffset{ID: p.id, Type: p.nodeType, From: from, To: markdown.Len()}
	}
	return markdown.String(), blocks
}

type windowRow struct {
	covers []string
	text   string
	hash   string
	xmin   string
}

func (row windowRow) untouched(other windowRow) bool {
	return slices.Equal(row.covers, other.covers) && row.text == other.text && row.hash == other.hash && row.xmin == other.xmin
}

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

func indexVersionAndWindow(t *testing.T, tx pgx.Tx, artifact string, version int, markdown string, blocks []pmdoc.BlockOffset, what string) {
	t.Helper()
	ctx := context.Background()
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, version, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index %s: %v", what, err)
	}
	if err := WriteDocumentWindows(ctx, tx, artifact, markdown, blocks); err != nil {
		t.Fatalf("window %s: %v", what, err)
	}
}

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
	if _, err := IndexItem(ctx, tx, nil, ItemComment, comment, "The first paragraph.\n\nThe second paragraph.", text.Origins{}, time.Now(), nil, nil); err != nil {
		t.Fatalf("index the comment: %v", err)
	}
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
	if _, err := IndexItem(ctx, tx, nil, ItemComment, comment, body, text.Origins{}, time.Now(), nil, nil); err != nil {
		t.Fatalf("index the comment: %v", err)
	}
	if _, err := tx.Exec(ctx, `delete from comments where id = $1::uuid`, comment); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	never := "00000000-0000-0000-0000-0000000000ff"
	for _, item := range []struct {
		kind ItemKind
		id   string
		what string
	}{
		{ItemComment, comment, "a comment deleted after it was indexed"},
		{ItemComment, never, "a comment that never existed"},
		{ItemAsk, never, "an ask that never existed"},
	} {
		written, err := WriteItemWindows(ctx, tx, item.kind, item.id)
		if written || err != nil {
			t.Errorf("window %s = %v, %v; want (false, nil)", item.what, written, err)
		}
	}
}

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

func respelledVersionBlocks(t *testing.T, tree *pmdoc.Node, markdown string, cuts []struct{ nodeType, text string }) []pmdoc.BlockOffset {
	t.Helper()
	_, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render the tree of %q: %v", markdown, err)
	}
	if len(offsets) != len(cuts) {
		t.Fatalf("the tree of %q holds %d blocks (%+v), want %d", markdown, len(offsets), offsets, len(cuts))
	}
	blocks := make([]pmdoc.BlockOffset, len(offsets))
	from := 0
	for index, offset := range offsets {
		want := cuts[index]
		at := strings.Index(markdown[from:], want.text)
		if offset.Type != want.nodeType || at < 0 {
			t.Fatalf("block %d of the tree of %q is a %s, want a %s whose text %q follows offset %d", index, markdown, offset.Type, want.nodeType, want.text, from)
		}
		from += at
		blocks[index] = pmdoc.BlockOffset{ID: offset.ID, Type: offset.Type, From: from, To: from + len(want.text)}
	}
	return blocks
}

func insertRenderedVersion(t *testing.T, tx pgx.Tx, artifact string, number int, markdown string, stamp int, at time.Time) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, renderer_version, created_at)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]', $4, $5)
	`, artifact, number, markdown, stamp, at); err != nil {
		t.Fatalf("store version %d of %s: %v", number, artifact, err)
	}
}

var versionOneAt = time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)

func indexOtherRendererVersionOne(t *testing.T, tx pgx.Tx, artifact, markdown string, cuts []struct{ nodeType, text string }) (*pmdoc.Node, []pmdoc.BlockOffset) {
	t.Helper()
	return indexVersionOne(t, tx, artifact, markdown, pmdoc.RendererVersion-1, cuts)
}

func indexVersionOne(t *testing.T, tx pgx.Tx, artifact, markdown string, stamp int, cuts []struct{ nodeType, text string }) (*pmdoc.Node, []pmdoc.BlockOffset) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("read %q: %v", markdown, err)
	}
	stored := respelledVersionBlocks(t, tree, markdown, cuts)
	insertRenderedVersion(t, tx, artifact, 1, markdown, stamp, versionOneAt)
	if _, won, _, err := IndexBlocks(context.Background(), tx, versions.HeadForm, artifact, 1, versionOneAt, markdown, stored, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
		t.Fatalf("index version 1 (won %v): %v", won, err)
	}
	return tree, stored
}

func indexVersionTwo(t *testing.T, tx pgx.Tx, artifact, markdown string, blocks []pmdoc.BlockOffset) (time.Time, []Target) {
	t.Helper()
	versionTwoAt := versionOneAt.Add(time.Hour)
	insertRenderedVersion(t, tx, artifact, 2, markdown, pmdoc.RendererVersion, versionTwoAt)
	moved, won, _, err := IndexBlocks(context.Background(), tx, versions.HeadForm, artifact, 2, versionTwoAt, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{})
	if err != nil || !won {
		t.Fatalf("index version 2 (won %v): %v", won, err)
	}
	return versionTwoAt, moved
}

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
	versionTwoAt, _ := indexVersionTwo(t, tx, artifact, markdown, blocks)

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
	for _, block := range blocks {
		body := markdown[block.From:block.To]
		if (block.ID == list || block.ID == quote) && body == recorded[block.ID] {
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
	if want := []string{closing}; !slices.Equal(textsAtTwo, want) {
		t.Errorf("version 2 records the texts of blocks %v, want that of the reworded paragraph alone (%v)", textsAtTwo, want)
	}
	for _, respelled := range []string{list, quotedList} {
		if slices.Contains(moved, Target{Kind: "block", ID: refKey + "#" + respelled}) {
			t.Errorf("version 2 counts the cited list %s as moved (%v); its text holds the tree it held", respelled, moved)
		}
	}
}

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

func TestAListWrittenWithTheOtherMarkerKeepsItsChangedVersion(t *testing.T) {
	t.Parallel()
	checkKeptAcrossRenderers(t, "other-marker-md", otherMarkerDocument, otherMarkerDocumentBlocks, map[int]string{3: "* ", 9: "1) "}, 12)
}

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

func TestABlockInsideATypedBlockKeepsItsChangedVersion(t *testing.T) {
	t.Parallel()
	checkKeptAcrossRenderers(t, "typed-md", typedDocument, typedDocumentBlocks, map[int]string{7: "* "}, 30)
}

func TestABlockOfARespelledListKeepsItsChangedVersionUntilItsContentChanges(t *testing.T) {
	t.Parallel()
	const document = "- one\n\n  - five\n  \n\n  - six\n\n- two\n"
	const top, one, inner, five, six, two = 0, 1, 2, 3, 4, 5
	cuts := []struct{ nodeType, text string }{
		{"bullet_list", "- one\n\n  - five\n  \n\n  - six\n\n- two"},
		{"paragraph", "one"},
		{"bullet_list", "- five\n  \n\n  - six"},
		{"paragraph", "five"},
		{"paragraph", "six"},
		{"paragraph", "two"},
	}
	reword := func(from string) func(*pmdoc.Node) {
		return func(tree *pmdoc.Node) {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Text == from {
					node.Text += ", reworded"
				}
				return true
			})
		}
	}
	item := func(words string) *pmdoc.Node {
		paragraph := &pmdoc.Node{Type: "paragraph"}
		if words != "" {
			paragraph.Children = []*pmdoc.Node{{Type: "text", Text: words}}
		}
		return &pmdoc.Node{Type: "list_item", Children: []*pmdoc.Node{paragraph}}
	}
	for _, test := range []struct {
		name            string
		stamp           int
		edit            func(*pmdoc.Node)
		takesVersionTwo []int
	}{
		{"nothing changes", pmdoc.RendererVersion - 1, func(*pmdoc.Node) {}, nil},
		{"nothing changes in a text with this build's number", pmdoc.RendererVersion, func(*pmdoc.Node) {}, nil},
		{"another item is reworded", doctext.EditorWriter, reword("two"), []int{top, two}},
		{"another item is reworded in a text with this build's number", pmdoc.RendererVersion, reword("two"), []int{top, two}},
		{"an item of the inner list is reworded", doctext.EditorWriter, reword("six"), []int{top, inner, six}},
		{"an item is added before the inner list", doctext.EditorWriter, func(tree *pmdoc.Node) {
			tree.Children[0].Children = slices.Insert(tree.Children[0].Children, 0, item("zero"))
		}, []int{top}},
		{"the item before the inner list goes", doctext.EditorWriter, func(tree *pmdoc.Node) {
			tree.Children[0].Children = tree.Children[0].Children[:1]
		}, []int{top}},
		{"an empty item is added to the inner list", doctext.EditorWriter, func(tree *pmdoc.Node) {
			list := tree.Children[0].Children[0].Children[1]
			list.Children = append(list.Children, item(""))
		}, []int{top, inner}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "one-item-md")
			tree, stored := indexVersionOne(t, tx, artifact, document, test.stamp, cuts)
			test.edit(tree)
			pmdoc.EnsureBlockIDs(tree)
			markdown, blocks := renderedBlocks(t, tree)
			indexVersionTwo(t, tx, artifact, markdown, blocks)
			for index, block := range stored {
				at := slices.IndexFunc(blocks, func(now pmdoc.BlockOffset) bool { return now.ID == block.ID })
				if at < 0 {
					continue
				}
				body := markdown[blocks[at].From:blocks[at].To]
				if index == inner && body == cuts[inner].text {
					t.Fatalf("this build writes the inner list as version 1 recorded it, %q; the test needs another spelling", body)
				}
				want := 1
				if slices.Contains(test.takesVersionTwo, index) {
					want = 2
				}
				if changed, _, sum, _ := indexedChange(t, tx, artifact, block.ID, 2); changed != want || sum != BlockTextSum(body) {
					t.Errorf("the %s %q, now %q, changed at version %d with the sum %s, want version %d with the sum of its text", block.Type, cuts[index].text, body, changed, sum, want)
				}
			}
		})
	}
}

func TestAnUnchangedBlocksDateSurvivesBothSwitchDirections(t *testing.T) {
	t.Parallel()
	const document = "First [one] paragraph.\n\n- item [two]\n\n  - inner [three]\n\n- another item\n\nLast paragraph.\n"
	editors := func(markdown string, blocks []pmdoc.BlockOffset) (string, []pmdoc.BlockOffset) {
		moved := slices.Clone(blocks)
		for index, block := range blocks {
			moved[index].From += strings.Count(markdown[:block.From], "[")
			moved[index].To += strings.Count(markdown[:block.To], "[")
		}
		return strings.ReplaceAll(markdown, "[", "\\["), moved
	}
	for _, test := range []struct{ name, edited string }{
		{"another block is edited", "Last paragraph."},
		{"another item of the same list is edited", "another item"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tx := windowFixture(t)
			artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "switched-md")
			tree, err := pmdoc.ParseRendering(document)
			if err != nil {
				t.Fatal(err)
			}
			edited := tree.Children[2]
			if test.edited == "another item" {
				edited = tree.Children[1].Children[1].Children[0]
			}
			changed := []string{edited.ID()}
			if test.edited == "another item" {
				changed = append(changed, tree.Children[1].ID())
			}
			for number := 1; number <= 3; number++ {
				edited.Children[0].Text = strings.Repeat("again ", number-1) + test.edited
				markdown, blocks := renderedBlocks(t, tree)
				stamp := pmdoc.RendererVersion
				if number == 2 {
					markdown, blocks = editors(markdown, blocks)
					stamp = doctext.EditorWriter
				}
				at := versionOneAt.Add(time.Duration(number-1) * time.Hour)
				insertRenderedVersion(t, tx, artifact, number, markdown, stamp, at)
				if _, won, _, err := IndexBlocks(t.Context(), tx, versions.HeadForm, artifact, number, at, markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil || !won {
					t.Fatalf("index version %d (won %v): %v", number, won, err)
				}
				for _, block := range blocks {
					body := markdown[block.From:block.To]
					want, wantAt := 1, versionOneAt
					if slices.Contains(changed, block.ID) {
						want, wantAt = number, at
					}
					if version, changedAt, sum, _ := indexedChange(t, tx, artifact, block.ID, number); version != want || !changedAt.Equal(wantAt) || sum != BlockTextSum(body) {
						t.Errorf("at version %d the %s %q changed at version %d (%s), want version %d (%s)", number, block.Type, body, version, changedAt.UTC(), want, wantAt)
					}
				}
			}
		})
	}
}

const footnotedDocument = "Opening paragraph, see \\[^1] here.\n\n[^1]: A note.\n"

var footnotedDocumentBlocks = []struct{ nodeType, text string }{
	{"paragraph", "Opening paragraph, see \\[^1] here."},
	{"footnote_definition", "[^1]: A note."},
	{"paragraph", "A note."},
}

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

func renderedBlocks(t *testing.T, tree *pmdoc.Node) (string, []pmdoc.BlockOffset) {
	t.Helper()
	markdown, offsets, err := pmdoc.RenderWithBlockOffsets(tree)
	if err != nil {
		t.Fatalf("render %+v: %v", tree, err)
	}
	blocks := make([]pmdoc.BlockOffset, len(offsets))
	for index, offset := range offsets {
		blocks[index] = pmdoc.BlockOffset{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
	}
	return markdown, blocks
}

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

	innerList := tree.Children[0].Children[0].Children[1]
	itemB := innerList.Children[0]
	itemC := itemB.Children[1].Children[0]
	itemB.Children = itemB.Children[:1]
	innerList.Children = append(innerList.Children, itemC)
	markdown, blocks := renderedBlocks(t, tree)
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

func TestABlockThatStoodInsideAListItemTakesTheNewVersionAtTheTopLevel(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "lifted-md")
	const versionOne, versionTwo = "- a\n  * b\n  * c\n", "- b\n  - c\n"
	tree, stored := indexOtherRendererVersionOne(t, tx, artifact, versionOne, []struct{ nodeType, text string }{
		{"bullet_list", "- a\n  * b\n  * c"},
		{"paragraph", "a"},
		{"bullet_list", "* b\n  * c"},
		{"paragraph", "b"},
		{"paragraph", "c"},
	})
	list, recorded := stored[2].ID, versionOne[stored[2].From:stored[2].To]

	x := tree.Children[0].Children[0].Children[1]
	itemB, itemC := x.Children[0], x.Children[1]
	itemB.Children = append(itemB.Children, &pmdoc.Node{Type: "bullet_list", Children: []*pmdoc.Node{itemC}})
	x.Children = []*pmdoc.Node{itemB}
	tree.Children = []*pmdoc.Node{x}
	pmdoc.EnsureBlockIDs(tree)
	markdown, blocks := renderedBlocks(t, tree)
	if markdown != versionTwo || len(blocks) == 0 || blocks[0].ID != list || markdown[blocks[0].From:blocks[0].To] != "- b\n  - c" {
		t.Fatalf("version 2 = %q with blocks %+v; the test needs %q with list %s written %q", markdown, blocks, versionTwo, list, "- b\n  - c")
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

func TestInnermostBlocksPicksTheTightestRangeHoldingEachStart(t *testing.T) {
	t.Parallel()
	blocks := []pmdoc.BlockOffset{{ID: "a", From: 0, To: 100}, {ID: "b", From: 10, To: 20}, {ID: "c", From: 30, To: 40}, {ID: "d", From: 120, To: 130}}
	got := innermostBlocks(everyBlock(blocks), []int{5, 15, 20, 25, 35, 50, 110, 125, 200})
	want := []int{0, 1, 0, 0, 2, 0, -1, 3, -1}
	if !slices.Equal(got, want) {
		t.Fatalf("innermostBlocks = %v, want %v", got, want)
	}
}

func TestUniqueBlocksKeepsTheFirstHolderOfEachID(t *testing.T) {
	t.Parallel()
	atBound := strings.Repeat("é", text.MaxBlockIDBytes/2)
	got, long, longest := uniqueBlocks([]pmdoc.BlockOffset{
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

func TestDocumentWindowsSkipsTheSecondHolderOfABlockID(t *testing.T) {
	t.Parallel()
	windows := documentWindows("Example", "# One\n# Two\n", []pmdoc.BlockOffset{
		{ID: "heading", Type: "heading", From: 0, To: 6},
		{ID: "heading", Type: "heading", From: 6, To: 12},
	})
	if len(windows) != 1 || !slices.Equal(windows[0].Covers, []string{"heading"}) ||
		!strings.Contains(windows[0].Text, "# One") || strings.Contains(windows[0].Text, "# Two") {
		t.Errorf("documentWindows = %#v, want one window of the first heading alone", windows)
	}
}
