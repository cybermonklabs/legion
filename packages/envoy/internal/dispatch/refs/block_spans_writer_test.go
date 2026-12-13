package refs_test

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// requireTheTablesAgree holds database's block texts to the rule where no batch is part way:
// each key of the spans reads as the old table holds it, and the stored form holds
// (refstest.RequireSpansConsistent). allKeys says this build wrote every key of the old table, so
// the spans hold each of them too.
func requireTheTablesAgree(t *testing.T, database *store.Store, allKeys bool) {
	t.Helper()
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	if allKeys {
		refstest.RequireEveryOldTextHasItsSpan(t, database.Pool)
	}
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
}

// After each write of the fixture, every key this build wrote is in both tables, and the spans
// read each as document_block_texts holds it, byte for byte; each version has its stored form, and
// no write owes the copy a document, since each went through write_legacy_block_texts. After the
// contract file, which drops document_block_texts, the history read through
// document_block_history is that table's as it stood, key for key and byte for byte, and a later
// write of a fixture document commits and reads back its texts.
func TestTheWriterWritesEachTextToBothTables(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	writes := 0
	fixture := blocktexttest.HistoryWatched(t, database, func(d *blocktexttest.Document, version blocktexttest.Version) {
		writes++
		requireTheTablesAgree(t, database, true)
	})
	if writes < 10 {
		t.Fatalf("the fixture wrote %d versions, want its many", writes)
	}
	if owed := countOf(t, database, `select count(*) from document_block_spans_owed`); owed != 0 {
		t.Errorf("the writes of this build left %d documents owed the copy, want none", owed)
	}
	before := historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_texts`)
	refstest.ApplyContract(t, database.Pool)
	after := historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_history`)
	requireSameHistory(t, "the history after the contract file", after, before)

	design := fixture.Documents[0]
	latest := design.Versions[len(design.Versions)-1]
	version := design.Write(t, latest.Markdown+"\nOne more paragraph, written after the contract file.\n")
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
	written := historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_history where version = `+strconv.Itoa(version.Number))
	if len(written) == 0 {
		t.Fatalf("the write of version %d of %s after the contract file recorded no block text", version.Number, design.Slug)
	}
	for _, block := range version.Blocks {
		key := historyKey{design.ID, block.ID, version.Number}
		if text, found := written[key]; found && (text == nil || *text != version.Markdown[block.From:block.To]) {
			t.Errorf("after the contract file block %s of version %d reads %s, want %q", block.ID, version.Number, quotedText(text), version.Markdown[block.From:block.To])
		}
	}
}

// A same-version re-index adds a block beta beside an unchanged holder, alpha beta gamma, that
// only document_block_texts holds: the history is in main's shape (refstest.AsMainLeavesThem) and
// the copy has not run. The write commits, the holder is in document_block_spans as its own text,
// read through document_block_history, beta is a span of it, and beta reads the same through this
// build's reader and main's frozen statement of BlockTextAt.
func TestAWriteHeldInAnUncopiedHolderInstallsTheHolder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	blocktexttest.History(t, database)
	document := blocktexttest.NewDocument(t, database, "uncopied-holder", time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC))
	writeVersionRow(t, database, document.ID, 1, "alpha beta gamma")
	indexHandVersion(t, database, document.ID, 1, "alpha beta gamma", false, spanBlock{"holder", 0, 16})
	refstest.AsMainLeavesThem(t, database.Pool)
	if rows := countOf(t, database, `select count(*) from document_block_spans`); rows != 0 {
		t.Fatalf("main's shape holds %d spans rows, want none", rows)
	}

	indexHandVersion(t, database, document.ID, 1, "alpha beta gamma\n\nbeta", true, spanBlock{"holder", 0, 16}, spanBlock{"beta", 18, 22})
	requireStored(t, database, document.ID, map[historyKey]stored{
		{document.ID, "holder", 1}: {text: new("alpha beta gamma")},
		{document.ID, "beta", 1}:   {heldIn: "holder", start: 6, length: 4},
	})
	refstest.RequireEverySpanReadsAsTheOldTable(t, database.Pool)
	refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
	for block, want := range map[string]string{"beta": "beta", "holder": "alpha beta gamma"} {
		requireReadsAt(t, database, document.ID, block, 1, want)
	}
}

// A re-index of a version rewrites the rows of its write and keeps every row of the version
// outside it in the version's stored form, each text equal in both tables. In each row, a second
// pass at the same version loses the revision fence and writes nothing, and after the contract
// file each key reads its text through document_block_history, stored as before.
func TestAReindexOfAVersionKeepsEveryTextItsHolderHeld(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// first is the version as first indexed; earlier, where set, what a build of an earlier
		// release writes at that version after it; again the re-index of the version.
		first   handVersion
		earlier func(t *testing.T, database *store.Store, document string)
		again   handVersion
		// want is every row of the version once the re-index is written.
		want map[string]stored
	}{{
		name:  "a holder rewritten, the new text holding the child",
		first: handVersion{"alpha beta gamma", []spanBlock{{"holder", 0, 16}, {"beta", 6, 10}, {"gamma", 11, 16}}},
		// beta keeps its text, so the write leaves it out; gamma is respelled.
		again: handVersion{"alpha, beta Gamma", []spanBlock{{"holder", 0, 17}, {"beta", 7, 11}, {"gamma", 12, 17}}},
		want: map[string]stored{
			"holder": {text: new("alpha, beta Gamma")},
			"beta":   {heldIn: "holder", start: 7, length: 4},
			"gamma":  {heldIn: "holder", start: 12, length: 5},
		},
	}, {
		name:  "a holder rewritten, the new text not holding the child",
		first: handVersion{"alpha beta gamma", []spanBlock{{"holder", 0, 16}, {"beta", 6, 10}, {"gamma", 11, 16}}},
		again: handVersion{"alpha Gamma\n\nbeta", []spanBlock{{"holder", 0, 11}, {"gamma", 6, 11}, {"beta", 13, 17}}},
		want: map[string]stored{
			"holder": {text: new("alpha Gamma")},
			"gamma":  {heldIn: "holder", start: 6, length: 5},
			"beta":   {text: new("beta")},
		},
	}, {
		name:  "a new row beside an unchanged holder",
		first: handVersion{"alpha beta gamma", []spanBlock{{"holder", 0, 16}}},
		again: handVersion{"alpha beta gamma\n\nbeta", []spanBlock{{"holder", 0, 16}, {"beta", 18, 22}}},
		want: map[string]stored{
			"holder": {text: new("alpha beta gamma")},
			"beta":   {heldIn: "holder", start: 6, length: 4},
		},
	}, {
		name:  "a new holder over an unchanged whole row",
		first: handVersion{"beta", []spanBlock{{"beta", 0, 4}}},
		again: handVersion{"beta\n\nalpha beta gamma", []spanBlock{{"beta", 0, 4}, {"holder", 6, 22}}},
		want: map[string]stored{
			"holder": {text: new("alpha beta gamma")},
			"beta":   {heldIn: "holder", start: 6, length: 4},
		},
	}, {
		name:  "a stale holder in the spans",
		first: handVersion{"aaaa", []spanBlock{{"holder", 0, 4}, {"aa", 0, 2}}},
		// An earlier build rewrites the holder at the same version, through main's statement.
		earlier: func(t *testing.T, database *store.Store, document string) {
			mainWrites(t, database, document, 1, "holder", "bbbb")
		},
		again: handVersion{"bbbb\n\naa", []spanBlock{{"holder", 0, 4}, {"bb", 0, 2}, {"aa", 6, 8}}},
		want: map[string]stored{
			"holder": {text: new("bbbb")},
			"bb":     {heldIn: "holder", start: 0, length: 2},
			"aa":     {text: new("aa")},
		},
	}, {
		name:  "a stale holder in the spans that the re-index leaves out of its write",
		first: handVersion{"aaaa", []spanBlock{{"holder", 0, 4}, {"aa", 0, 2}}},
		// An earlier build re-indexes the version with the holder rewritten: its text through
		// main's statement, and its sum in the index, so this build's re-index leaves the holder
		// out of its write and finds its spans row stale.
		earlier: func(t *testing.T, database *store.Store, document string) {
			mainWrites(t, database, document, 1, "holder", "bbbb")
			if _, err := database.Pool.Exec(context.Background(),
				`update document_blocks set text_sha256 = $3 where artifact_id = $1 and block_id = $2`,
				document, "holder", refs.BlockTextSum("bbbb")); err != nil {
				t.Fatalf("record the earlier build's sum of the holder: %v", err)
			}
		},
		again: handVersion{"bbbb\n\naa", []spanBlock{{"holder", 0, 4}, {"bb", 0, 2}, {"aa", 6, 8}}},
		want: map[string]stored{
			"holder": {text: new("bbbb")},
			"bb":     {heldIn: "holder", start: 0, length: 2},
			"aa":     {text: new("aa")},
		},
	}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			document := blocktexttest.NewDocument(t, database, "reindexed", time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
			writeVersionRow(t, database, document.ID, 1, c.first.markdown)
			indexHandVersion(t, database, document.ID, 1, c.first.markdown, false, c.first.blocks...)
			requireTheTablesAgree(t, database, true)
			owedBefore := int64(0)
			if c.earlier != nil {
				c.earlier(t, database, document.ID)
				owedBefore = countOf(t, database, `select coalesce(max(generation), 0) from document_block_spans_owed`)
				if owedBefore == 0 {
					t.Fatalf("the earlier build's write left the document owed nothing")
				}
			}

			indexHandVersion(t, database, document.ID, 1, c.again.markdown, true, c.again.blocks...)
			want := make(map[historyKey]stored, len(c.want))
			for block, row := range c.want {
				want[historyKey{document.ID, block, 1}] = row
			}
			requireStored(t, database, document.ID, want)
			requireTheTablesAgree(t, database, true)
			if c.earlier != nil {
				// The write raises the owed document's generation, so a plan the copy made of the
				// version before it is not applied.
				if owed := countOf(t, database, `select coalesce(max(generation), 0) from document_block_spans_owed`); owed != owedBefore+1 {
					t.Errorf("the re-index left the owed generation at %d, want %d", owed, owedBefore+1)
				}
			}
			for key, row := range want {
				requireReadsAt(t, database, document.ID, key.block, 1, row.reads(want))
			}

			// A pass that loses the revision fence writes nothing.
			spans := historyOf(t, database, `select artifact_id::text, block_id, version, coalesce(text, held_in || '@' || start || '+' || length) from document_block_spans`)
			old := historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_texts`)
			if won := indexHandVersion(t, database, document.ID, 1, c.first.markdown, false, c.first.blocks...); won {
				t.Fatalf("a second pass at version 1 won the revision fence")
			}
			requireSameHistory(t, "the spans after a pass that lost the fence", historyOf(t, database, `select artifact_id::text, block_id, version, coalesce(text, held_in || '@' || start || '+' || length) from document_block_spans`), spans)
			requireSameHistory(t, "the old table after a pass that lost the fence", historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_texts`), old)

			if c.earlier != nil {
				// Both tables hold every key alike (requireTheTablesAgree), and the version has its
				// stored form, so the copy has nothing left to write: a finished copy leaves the
				// document owed nothing, and the contract file's first part needs that.
				if _, err := database.Pool.Exec(context.Background(), `delete from document_block_spans_owed where artifact_id = $1`, document.ID); err != nil {
					t.Fatalf("settle the document's owed entry as the finished copy does: %v", err)
				}
			}
			refstest.ApplyContract(t, database.Pool)
			requireStored(t, database, document.ID, want)
			refstest.RequireSpansConsistent(t, database.Pool, blocktexttest.Hold)
			history := historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_history`)
			if len(history) != len(want) {
				t.Errorf("after the contract file the history holds %d rows, want one for each of the %d keys", len(history), len(want))
			}
			for key, row := range want {
				if got, wantText := history[key], row.reads(want); got == nil || *got != wantText {
					t.Errorf("after the contract file %s reads %s, want %q", key.block, quotedText(got), wantText)
				}
			}
		})
	}
}

// A pass that covers versions no pass indexed records each changed text at the earliest of them
// from which it stood (textSince), so it records texts at more than one version, and each of
// those versions has a stored form of its own. Version 1 is indexed; version 2 rewrites a leaf of
// a list in a list, which each item and list around it holds, and version 3 rewrites the paragraph
// after the list; no pass indexes either, and then one pass indexes version 3. It records the
// leaf and the outer list at version 2 and the paragraph at version 3, in both tables, and stores
// each at its version: the outer list as its own text and the leaf as a span of it, at version 2.
// Every span reads as the old table, every old text has its span, and each version is stored in
// its own form. A re-index of version 3 whose index row of the leaf holds another sum, as an
// earlier build's re-index leaves it, records the leaf at version 2 again and leaves the rest of
// version 2 out of its write, so version 2's form, the leaf held in the outer list, needs the rows
// it reads of version 2 (readVersionRows); after it the tables hold the same.
//
// Negative control: a writer that stores every spans row at the pass's version fails the checks
// of version 2 after the first pass.
func TestEachVersionAPassRecordsTextsAtHasItsOwnStoredForm(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	document := blocktexttest.NewDocument(t, database, "unindexed-versions", time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	const firstLeaf, rewrittenLeaf = "The inner list's first leaf.", "The inner list's first leaf, rewritten."
	const rewrittenClosing = "A closing paragraph, rewritten."
	document.Write(t, nestedVersion(firstLeaf, "A closing paragraph."))
	document.WriteUnindexed(t, nestedVersion(rewrittenLeaf, "A closing paragraph."))
	latest := document.WriteUnindexed(t, nestedVersion(rewrittenLeaf, rewrittenClosing))
	leaf, outer := blocksHolding(t, latest, rewrittenLeaf)
	closing, _ := blocksHolding(t, latest, rewrittenClosing)
	if leaf.ID == outer.ID {
		t.Fatalf("the render of version %d holds the leaf in no block of its own inside the list, so no text holds another's", latest.Number)
	}
	leafBody, outerBody := latest.Markdown[leaf.From:leaf.To], latest.Markdown[outer.From:outer.To]
	closingBody := latest.Markdown[closing.From:closing.To]
	at := strings.Index(outerBody, leafBody)
	oldWant := map[historyKey]*string{
		{document.ID, outer.ID, 2}:   &outerBody,
		{document.ID, leaf.ID, 2}:    &leafBody,
		{document.ID, closing.ID, 3}: &closingBody,
	}
	spansWant := map[historyKey]stored{
		{document.ID, outer.ID, 2}:   {text: &outerBody},
		{document.ID, leaf.ID, 2}:    {heldIn: outer.ID, start: utf8.RuneCountInString(outerBody[:at]), length: utf8.RuneCountInString(leafBody)},
		{document.ID, closing.ID, 3}: {text: &closingBody},
	}
	// unchecked says a key is of version 1, which its own pass wrote, or of a block other than the
	// leaf, the outer list and the paragraph: the checks leave it out.
	unchecked := func(key historyKey) bool {
		return key.version < 2 || key.block != leaf.ID && key.block != outer.ID && key.block != closing.ID
	}
	requireEachVersionsForm := func() {
		t.Helper()
		requireTheTablesAgree(t, database, true)
		old := historyOf(t, database, `select artifact_id::text, block_id, version, text from document_block_texts where artifact_id = '`+document.ID+`'`)
		maps.DeleteFunc(old, func(key historyKey, _ *string) bool { return unchecked(key) })
		requireSameHistory(t, "document_block_texts", old, oldWant)
		spans := storedRows(t, database, document.ID)
		maps.DeleteFunc(spans, func(key historyKey, _ stored) bool { return unchecked(key) })
		requireSameStored(t, spans, spansWant)
		requireReadsAt(t, database, document.ID, leaf.ID, latest.Number, leafBody)
	}

	if !indexBlocks(t, database, document.ID, latest.Number, latest.At, latest.Markdown, latest.Blocks, false) {
		t.Fatalf("the pass at version %d over versions 2 and 3 lost the revision fence", latest.Number)
	}
	requireEachVersionsForm()

	before := xminOf(t, database, document.ID, leaf.ID, 2)
	if _, err := database.Pool.Exec(ctx, `update document_blocks set text_sha256 = $3 where artifact_id = $1 and block_id = $2`,
		document.ID, leaf.ID, refs.BlockTextSum(firstLeaf)); err != nil {
		t.Fatalf("leave another sum in the leaf's index row: %v", err)
	}
	if !indexBlocks(t, database, document.ID, latest.Number, latest.At, latest.Markdown, latest.Blocks, true) {
		t.Fatalf("the re-index of version %d lost the revision fence", latest.Number)
	}
	if after := xminOf(t, database, document.ID, leaf.ID, 2); after == before {
		t.Fatalf("the re-index of version %d left the leaf's spans row at version 2 as it was, want it recorded there again", latest.Number)
	}
	requireEachVersionsForm()
}

// nestedVersion is a version of TestEachVersionAPassRecordsTextsAtHasItsOwnStoredForm's document:
// a list in a list, whose inner list's first leaf is leaf, and closing, the paragraph after it.
func nestedVersion(leaf, closing string) string {
	return "# Versions no pass indexed\n\nA paragraph every version keeps.\n\n" +
		"- The outer list's first item.\n  - " + leaf + "\n  - The inner list's second leaf.\n- The outer list's second item.\n\n" +
		closing + "\n"
}

// blocksHolding is the innermost and the outermost block of version whose text holds needle.
func blocksHolding(t *testing.T, version blocktexttest.Version, needle string) (model.ArtifactBlock, model.ArtifactBlock) {
	t.Helper()
	var innermost, outermost model.ArtifactBlock
	found := false
	for _, block := range version.Blocks {
		if !strings.Contains(version.Markdown[block.From:block.To], needle) {
			continue
		}
		if !found || block.To-block.From < innermost.To-innermost.From {
			innermost = block
		}
		if !found || block.To-block.From > outermost.To-outermost.From {
			outermost = block
		}
		found = true
	}
	if !found {
		t.Fatalf("no block of version %d holds %q", version.Number, needle)
	}
	return innermost, outermost
}

// xminOf is the xmin of block's row of document_block_spans at version of document, which any
// write of the row moves.
func xminOf(t *testing.T, database *store.Store, document, block string, version int) string {
	t.Helper()
	var xmin string
	if err := database.Pool.QueryRow(context.Background(), `
		select xmin::text from document_block_spans where artifact_id = $1 and block_id = $2 and version = $3
	`, document, block, version).Scan(&xmin); err != nil {
		t.Fatalf("read the xmin of %s at version %d: %v", block, version, err)
	}
	return xmin
}

// spanBlock is one block of a hand-made version: its id and its offsets into the markdown.
type spanBlock struct {
	id       string
	from, to int
}

// handVersion is a hand-made version as a render hands it to the block index: its markdown and
// its blocks in document order, each parent before the blocks inside it.
type handVersion struct {
	markdown string
	blocks   []spanBlock
}

// stored is how one row of document_block_spans stores its text: as its own (text), or as length
// characters of the row heldIn from start.
type stored struct {
	text          *string
	heldIn        string
	start, length int
}

// reads is the text the row reads as, its holder's in rows being its own.
func (s stored) reads(rows map[historyKey]stored) string {
	if s.heldIn == "" {
		return *s.text
	}
	for key, row := range rows {
		if key.block == s.heldIn {
			return string([]rune(*row.text)[s.start : s.start+s.length])
		}
	}
	return ""
}

// historyKey is one key of the block-text history.
type historyKey struct {
	artifact, block string
	version         int
}

// writeVersionRow records version number of document with markdown, as a version write does.
func writeVersionRow(t *testing.T, database *store.Store, document string, number int, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')
	`, document, number, markdown); err != nil {
		t.Fatalf("write version %d of %s: %v", number, document, err)
	}
}

// indexHandVersion indexes the hand-made version number of document (indexBlocks), each block a
// paragraph, after owing the document a re-index of its blocks where reindex says so, and answers
// whether it won the revision fence.
func indexHandVersion(t *testing.T, database *store.Store, document string, number int, markdown string, reindex bool, spans ...spanBlock) bool {
	t.Helper()
	blocks := make([]model.ArtifactBlock, len(spans))
	for index, span := range spans {
		blocks[index] = model.ArtifactBlock{ID: span.id, Type: "paragraph", From: span.from, To: span.to}
	}
	return indexBlocks(t, database, document, number, time.Now(), markdown, blocks, reindex)
}

// indexBlocks indexes version number of document, written at at with markdown and rendered as
// blocks, through refs.IndexBlocks in a transaction of its own, as a pass of this build does,
// after owing the document a re-index of its blocks where reindex says so, as the reconciliation
// owes one, and answers whether it won the revision fence.
func indexBlocks(t *testing.T, database *store.Store, document string, number int, at time.Time, markdown string, blocks []model.ArtifactBlock, reindex bool) bool {
	t.Helper()
	ctx := context.Background()
	if reindex {
		if _, err := database.Pool.Exec(ctx, `update document_block_versions set version = null where artifact_id = $1`, document); err != nil {
			t.Fatalf("owe %s a re-index: %v", document, err)
		}
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the index of version %d of %s: %v", number, document, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, won, stated, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, document, number, at, markdown, blocks, nil, nil, text.Origins{}, refs.TypedFacts{})
	if err != nil {
		t.Fatalf("index version %d of %s: %v", number, document, err)
	}
	if err := graphstore.Caused(ctx, tx, stated, graphstore.NoEvent); err != nil {
		t.Fatalf("append what version %d of %s stated: %v", number, document, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the index of version %d of %s: %v", number, document, err)
	}
	return won
}

// mainWrites writes block's text at version number of document as a build of an earlier release
// writes it: main's statement, run against document_block_texts directly.
func mainWrites(t *testing.T, database *store.Store, document string, number int, block, body string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), refstest.MainE4cb76f8BlockTextsUpsert,
		document, number, []string{block}, []string{body}); err != nil {
		t.Fatalf("write %s at version %d of %s as an earlier build writes it: %v", block, number, document, err)
	}
}

// requireStored fails t unless document_block_spans holds exactly want of document's rows: each
// key, stored as its own text or as the span want gives it.
func requireStored(t *testing.T, database *store.Store, document string, want map[historyKey]stored) {
	t.Helper()
	requireSameStored(t, storedRows(t, database, document), want)
}

// storedRows is every row of document_block_spans of document, by key, as each stores its text.
func storedRows(t *testing.T, database *store.Store, document string) map[historyKey]stored {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, version, text, coalesce(held_in, ''), coalesce(start, 0), coalesce(length, 0)
		from document_block_spans where artifact_id = $1
	`, document)
	if err != nil {
		t.Fatalf("read the spans of %s: %v", document, err)
	}
	defer rows.Close()
	got := map[historyKey]stored{}
	for rows.Next() {
		var key historyKey
		var row stored
		if err := rows.Scan(&key.block, &key.version, &row.text, &row.heldIn, &row.start, &row.length); err != nil {
			t.Fatalf("read the spans of %s: %v", document, err)
		}
		key.artifact = document
		got[key] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the spans of %s: %v", document, err)
	}
	return got
}

// requireSameStored fails t unless got, rows of document_block_spans, holds exactly want: each
// key, stored as its own text or as the span want gives it.
func requireSameStored(t *testing.T, got, want map[historyKey]stored) {
	t.Helper()
	for _, key := range slices.SortedFunc(maps.Keys(want), compareHistoryKeys) {
		row, found := got[key]
		switch {
		case !found:
			t.Errorf("document_block_spans holds no row of %s at version %d", key.block, key.version)
		case row.heldIn != want[key].heldIn || row.start != want[key].start || row.length != want[key].length ||
			quotedText(row.text) != quotedText(want[key].text):
			t.Errorf("%s at version %d is stored as %s, want %s", key.block, key.version, row, want[key])
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			t.Errorf("document_block_spans holds a row of %s at version %d, which no write of the test made", key.block, key.version)
		}
	}
}

// String says how the row is stored.
func (s stored) String() string {
	if s.heldIn == "" {
		return "its own text " + quotedText(s.text)
	}
	return "a span of " + s.heldIn + " at " + strconv.Itoa(s.start) + "+" + strconv.Itoa(s.length)
}

// requireReadsAt fails t unless block of document reads want at version through this build's
// reader (refs.BlockTextAt) and through main's frozen statement of it.
func requireReadsAt(t *testing.T, database *store.Store, document, block string, version int, want string) {
	t.Helper()
	ctx := context.Background()
	read, err := refs.BlockTextAt(ctx, database.Pool, document, block, version)
	if err != nil {
		t.Fatalf("read %s at version %d: %v", block, version, err)
	}
	if read.Text == nil || *read.Text != want {
		t.Errorf("this build reads %s at version %d as %s, want %q", block, version, quotedText(read.Text), want)
	}
	var exists, indexed bool
	var earliest, removed *int
	var main *string
	if err := database.Pool.QueryRow(ctx, refstest.MainE4cb76f8BlockTextAt, document, block, version).Scan(&exists, &indexed, &earliest, &main, &removed); err != nil {
		t.Fatalf("read %s at version %d through main's statement: %v", block, version, err)
	}
	if !indexed || main == nil || *main != want {
		t.Errorf("main's statement reads %s at version %d as %s (indexed %v), want %q", block, version, quotedText(main), indexed, want)
	}
}

// historyOf is the rows query answers, each a document, a block, a version and a text, by key.
func historyOf(t *testing.T, database *store.Store, query string) map[historyKey]*string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read the history (%s): %v", query, err)
	}
	defer rows.Close()
	history := map[historyKey]*string{}
	for rows.Next() {
		var key historyKey
		var body *string
		if err := rows.Scan(&key.artifact, &key.block, &key.version, &body); err != nil {
			t.Fatalf("read the history (%s): %v", query, err)
		}
		history[key] = body
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the history (%s): %v", query, err)
	}
	return history
}

// requireSameHistory fails t, naming what, for each key got and want do not hold alike.
func requireSameHistory(t *testing.T, what string, got, want map[historyKey]*string) {
	t.Helper()
	differ := 0
	for _, key := range slices.SortedFunc(maps.Keys(want), compareHistoryKeys) {
		if body, found := got[key]; !found || quotedText(body) != quotedText(want[key]) {
			if differ++; differ <= 20 {
				t.Errorf("%s: %s %s@v%d reads %s, want %s", what, key.artifact, key.block, key.version, quotedText(body), quotedText(want[key]))
			}
		}
	}
	for key := range got {
		if _, wanted := want[key]; !wanted {
			if differ++; differ <= 20 {
				t.Errorf("%s: %s %s@v%d is a row the history did not hold", what, key.artifact, key.block, key.version)
			}
		}
	}
	if differ > 20 {
		t.Errorf("%s: %d keys in all read otherwise", what, differ)
	}
}

// compareHistoryKeys orders keys by document, block and version.
func compareHistoryKeys(a, b historyKey) int {
	if byArtifact := strings.Compare(a.artifact, b.artifact); byArtifact != 0 {
		return byArtifact
	}
	if byBlock := strings.Compare(a.block, b.block); byBlock != 0 {
		return byBlock
	}
	return a.version - b.version
}

// countOf is the one number query answers.
func countOf(t *testing.T, database *store.Store, query string) int64 {
	t.Helper()
	var count int64
	if err := database.Pool.QueryRow(context.Background(), query).Scan(&count); err != nil {
		t.Fatalf("count (%s): %v", query, err)
	}
	return count
}

// quotedText is text quoted, or "no text" for none.
func quotedText(body *string) string {
	if body == nil {
		return "no text"
	}
	return strconv.Quote(*body)
}
