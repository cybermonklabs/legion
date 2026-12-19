package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// uploadThread is a comment the test anchors on one paragraph before an upload: its id, its quote
// and the text of the paragraph that holds the quote.
type uploadThread struct {
	id, quote, paragraph string
}

// anchorUploadThread marks thread's quote with a comment mark and inserts the comment row behind
// it, its anchor naming the block the mark landed in, as a comment's create writes it.
func anchorUploadThread(t *testing.T, service *Service, artifactID string, thread uploadThread) {
	t.Helper()
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: thread.id, By: model.Actor{Kind: "user", ID: "alice"},
	}, thread.quote, nil)
	if err != nil {
		t.Fatalf("mark %q with the comment %s: %v", thread.quote, thread.id, err)
	}
	if anchored.BlockID == "" {
		t.Fatalf("the comment %s on %q landed in no block", thread.id, thread.quote)
	}
	encoded, err := json.Marshal(map[string]any{
		"artifact_id": artifactID, "mark_id": thread.id, "version": 1,
		"quote": thread.quote, "orphaned": false, "block_id": anchored.BlockID,
	})
	if err != nil {
		t.Fatalf("encode the anchor of the comment %s: %v", thread.id, err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, thread.id, encoded); err != nil {
		t.Fatalf("insert the comment %s: %v", thread.id, err)
	}
}

// blockIDsByContent is the id of each block of tree, at every depth, keyed by its type and the
// text it holds. Each test document holds no two blocks of one type and text, so a key names one
// block before an upload and the same block after it, wherever the upload put it.
func blockIDsByContent(t *testing.T, tree *pmdoc.Node) map[string]string {
	t.Helper()
	ids := map[string]string{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node == tree || node.Type == "text" {
			return true
		}
		id := node.ID()
		if id == "" {
			return true
		}
		key := node.Type + ":" + pmdoc.TextContent(node)
		if _, twice := ids[key]; twice {
			t.Fatalf("two %s blocks hold %q; each block of the test document must be one of a kind", node.Type, pmdoc.TextContent(node))
		}
		ids[key] = id
		return true
	})
	return ids
}

// requireThreadOnItsParagraph holds a comment after the upload and the settlement that follows it
// to its own paragraph: its row names the block id the paragraph holds, which is where its
// anchor_block places it, and its quote and its orphaned flag are as before.
func requireThreadOnItsParagraph(t *testing.T, service *Service, tree *pmdoc.Node, thread uploadThread) {
	t.Helper()
	var paragraphID string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "paragraph" && pmdoc.TextContent(node) == thread.paragraph {
			paragraphID = node.ID()
			return false
		}
		return true
	})
	if paragraphID == "" {
		t.Fatalf("the document after the upload holds no paragraph %q", thread.paragraph)
	}
	var block, quote string
	var orphaned bool
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(anchor->>'block_id', ''), coalesce(anchor->>'quote', ''),
		       coalesce((anchor->>'orphaned')::boolean, false)
		from comments where id = $1
	`, thread.id).Scan(&block, &quote, &orphaned); err != nil {
		t.Fatalf("read the anchor of the comment %s: %v", thread.id, err)
	}
	if block != paragraphID || quote != thread.quote || orphaned {
		t.Errorf("the comment %s on %q names the block %q with the quote %q, orphaned=%t; want the paragraph %q's block %q, the quote %q, not orphaned",
			thread.id, thread.quote, block, quote, orphaned, thread.paragraph, paragraphID, thread.quote)
	}
}

// requireUnchangedBlocksKeepTheirIDs holds each block the two trees both hold, by its type and
// its text, to the id it held before the upload.
func requireUnchangedBlocksKeepTheirIDs(t *testing.T, before, after map[string]string, want int) {
	t.Helper()
	kept := 0
	for key, id := range before {
		got, held := after[key]
		if !held {
			continue
		}
		kept++
		if got != id {
			t.Errorf("the unchanged block %q has the id %q after the upload, want the %q it held", key, got, id)
		}
	}
	if kept != want {
		t.Errorf("the upload left %d blocks of the document as they were, want %d", kept, want)
	}
}

// A whole-document upload keeps the id of each block it leaves unchanged where it moves a block
// past that block, and the block it moves without change keeps its own where no other block of
// either text holds the same content. A comment on such a block keeps naming it.
func TestAnUploadThatMovesABlockKeepsTheIDsOfTheBlocksItDoesNotChange(t *testing.T) {
	t.Parallel()
	opening := "# Upload keeps ids\n\nOpening paragraph.\n\n"
	moved := "The paragraph that moves to the end.\n\n"
	rest := "## Lists\n\n- first bullet\n- second bullet\n\n" +
		"A paragraph the move passes, with a thread.\n\n" +
		"1. first numbered\n2. second numbered\n\n" +
		"## More\n\nMiddle paragraph one.\n\n> A quoted line.\n\nMiddle paragraph two.\n\n" +
		"- [ ] an open task\n- [x] a done task\n\n" +
		"## Last section\n\nClosing paragraph one.\n\nClosing paragraph two.\n\nFinal paragraph.\n"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, opening+moved+rest)
	live := liveTree(t, service, artifactID)
	if got := len(live.Children); got != 16 {
		t.Fatalf("the document holds %d top-level blocks, want 16", got)
	}
	threads := []uploadThread{
		{id: uploadThreadID(0), quote: "moves to the end", paragraph: "The paragraph that moves to the end."},
		{id: uploadThreadID(1), quote: "the move passes", paragraph: "A paragraph the move passes, with a thread."},
	}
	for _, thread := range threads {
		anchorUploadThread(t, service, artifactID, thread)
	}
	before := blockIDsByContent(t, liveTree(t, service, artifactID))

	if _, err := joinedReplaceText(service, artifactID, opening+rest+"\n"+moved, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)

	after := liveTree(t, service, artifactID)
	if last := pmdoc.TextContent(after.Children[len(after.Children)-1]); last != strings.TrimSpace(moved) {
		t.Fatalf("the last block after the upload holds %q, want the paragraph the upload moved there", last)
	}
	requireUnchangedBlocksKeepTheirIDs(t, before, blockIDsByContent(t, after), len(before))
	for _, thread := range threads {
		requireThreadOnItsParagraph(t, service, after, thread)
	}
}

// A whole-document upload keeps the id of each block it leaves unchanged where it inserts blocks
// before it, the paragraphs inside a typed block that keeps its id included, and a comment on such
// a paragraph keeps naming it.
func TestAnUploadThatInsertsBlocksBeforeTypedBlocksKeepsTheIDsOfTheirParagraphs(t *testing.T) {
	t.Parallel()
	intro := "# Plan\n\nIntro paragraph.\n\n"
	tasks := ":::plan_task{#t1}\nTask one first paragraph.\n\nTask one second paragraph.\n:::\n\n" +
		":::plan_task{#t2}\nTask two first paragraph.\n\nTask two second paragraph.\n:::\n\n" +
		":::plan_task{#t3}\nTask three only paragraph.\n:::\n"
	appendices := "\n## Appendix A\n\nAppendix A text.\n\n## Appendix B\n\nAppendix B text.\n"
	var inserted strings.Builder
	inserted.WriteString("## Summary\n\n")
	for index := 1; index <= 14; index++ {
		fmt.Fprintf(&inserted, "Inserted paragraph %d.\n\n", index)
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, intro+tasks+appendices)
	threads := []uploadThread{
		{id: uploadThreadID(0), quote: "one first", paragraph: "Task one first paragraph."},
		{id: uploadThreadID(1), quote: "one second", paragraph: "Task one second paragraph."},
		{id: uploadThreadID(2), quote: "two first", paragraph: "Task two first paragraph."},
		{id: uploadThreadID(3), quote: "two second", paragraph: "Task two second paragraph."},
		{id: uploadThreadID(4), quote: "three only", paragraph: "Task three only paragraph."},
	}
	for _, thread := range threads {
		anchorUploadThread(t, service, artifactID, thread)
	}
	before := blockIDsByContent(t, liveTree(t, service, artifactID))

	if got := strings.Count(inserted.String(), "\n\n"); got != 15 {
		t.Fatalf("the upload inserts %d blocks, want 15", got)
	}
	if _, err := joinedReplaceText(service, artifactID, intro+inserted.String()+tasks, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)

	after := liveTree(t, service, artifactID)
	// The heading and the intro, the three plan tasks and their five paragraphs.
	requireUnchangedBlocksKeepTheirIDs(t, before, blockIDsByContent(t, after), 10)
	for _, thread := range threads {
		requireThreadOnItsParagraph(t, service, after, thread)
	}
}

// A block an upload moves without change under another parent - into a typed block, or out of
// one to the top level - keeps its id where no other block of either text holds its content, and
// stands for its live block, so a comment on it keeps naming it.
func TestAnUploadThatMovesABlockUnderAnotherParentKeepsItsIDAndItsComment(t *testing.T) {
	t.Parallel()
	callout := func(body string) string { return ":::callout{#c1 kind=\"note\" title=\"\"}\n" + body + "\n:::\n\n" }
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro paragraph.\n\nMover unique words.\n\n"+
		callout("Inside one.\n\nLeaver unique words.")+"Outro paragraph.\n")
	threads := []uploadThread{
		{id: uploadThreadID(0), quote: "Mover unique", paragraph: "Mover unique words."},
		{id: uploadThreadID(1), quote: "Leaver unique", paragraph: "Leaver unique words."},
	}
	for _, thread := range threads {
		anchorUploadThread(t, service, artifactID, thread)
	}
	before := blockIDsByContent(t, liveTree(t, service, artifactID))

	upload := "Intro paragraph.\n\n" + callout("Inside one.\n\nMover unique words.") + "Leaver unique words.\n\nOutro paragraph.\n"
	if _, err := joinedReplaceText(service, artifactID, upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)

	after := liveTree(t, service, artifactID)
	if inside := after.Children[1]; inside.Type != "callout" || len(inside.Children) != 2 || pmdoc.TextContent(inside.Children[1]) != "Mover unique words." {
		t.Fatalf("block 1 after the upload is a %s holding %q, want the callout holding the moved paragraph", inside.Type, pmdoc.TextContent(inside))
	}
	// The intro, the two moved paragraphs, the callout's first paragraph and the outro: the
	// callout itself holds other content now and keeps the id its markdown names.
	requireUnchangedBlocksKeepTheirIDs(t, before, blockIDsByContent(t, after), 5)
	if got := after.Children[1].ID(); got != "c1" {
		t.Errorf("the callout has id %q, want the c1 its markdown names", got)
	}
	for _, thread := range threads {
		requireThreadOnItsParagraph(t, service, after, thread)
	}
}

// An upload of a document's own text over an answered ask resets the ask's server state as an
// upload takes it (asUploaded), so the uploaded ask differs from the one the parse aligned with
// the live document; the anchor step finds each stand-in in that tree all the same (StandIns.In),
// so a comment on one of the ask's option paragraphs keeps its mark, its quote and its block, and
// the upload is taken. The base keeps the comment too: the row guards that reading of the
// stand-ins, which a stand-in dropped inside the ask would break.
func TestAnUploadOverAnAnsweredAskKeepsTheCommentOnItsOption(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Opening paragraph.\n\n"+
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich transport should we expose?\n\n"+
		"- REST: Matches the existing platform\n- gRPC: Adds streaming\n:::\n\nClosing paragraph.\n")
	settleCurrentGeneration(t, service, artifactID)
	answerAskOfBlock(t, service, artifactID, "ask-1", model.AskAnswer{
		User: "alice", Selected: []string{"REST"}, Text: new("Ship REST first."),
		At: time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	})
	settleCurrentGeneration(t, service, artifactID)
	markdown := roomMarkdown(t, service, artifactID)
	if !strings.Contains(markdown, `state="answered"`) {
		t.Fatalf("the document's text holds no answered ask, so the row proves nothing:\n%s", markdown)
	}
	thread := uploadThread{id: uploadThreadID(0), quote: "Matches the existing", paragraph: "REST: Matches the existing platform"}
	anchorUploadThread(t, service, artifactID, thread)

	if _, err := joinedReplaceText(service, artifactID, roomMarkdown(t, service, artifactID), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload of the document's own text = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	requireThreadOnItsParagraph(t, service, liveTree(t, service, artifactID), thread)
}

// A typed block that keeps its id aligns its children within itself alone, so an upload that
// moves a block past two plan tasks and changes one line of the first keeps the id of each line of
// each task it leaves unchanged, also where the same line repeats in the other task.
func TestAnUploadThatReordersTypedBlocksKeepsTheIDsOfTheirUnchangedChildren(t *testing.T) {
	t.Parallel()
	task := func(id, last string) string {
		return ":::plan_task{#" + id + "}\nStatus: open.\n\n" + last + "\n:::\n\n"
	}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro paragraph.\n\nMover paragraph.\n\n"+task("t1", "Do X.")+task("t2", "Do Y."))
	live := liveTree(t, service, artifactID)
	if len(live.Children) != 4 || live.Children[2].ID() != "t1" || live.Children[3].ID() != "t2" {
		t.Fatalf("the document holds %d top-level blocks, want the intro, the mover, t1 and t2", len(live.Children))
	}

	upload := "Intro paragraph.\n\n" + task("t1", "Do X now.") + "Mover paragraph.\n\n" + task("t2", "Do Y.")
	if _, err := joinedReplaceText(service, artifactID, upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload = %v, want it taken", err)
	}
	settleCurrentGeneration(t, service, artifactID)

	after := liveTree(t, service, artifactID)
	t1, mover, t2 := after.Children[1], after.Children[2], after.Children[3]
	for _, pair := range []struct {
		what      string
		got, want *pmdoc.Node
	}{
		{"the intro", after.Children[0], live.Children[0]},
		{"the mover", mover, live.Children[1]},
		{"t1's unchanged first line", t1.Children[0], live.Children[2].Children[0]},
		{"t2's first line", t2.Children[0], live.Children[3].Children[0]},
		{"t2's last line", t2.Children[1], live.Children[3].Children[1]},
	} {
		if got, want := pair.got.ID(), pair.want.ID(); got == "" || got != want {
			t.Errorf("%s (%q) has id %q after the upload, want the %q it held", pair.what, pmdoc.TextContent(pair.got), got, want)
		}
	}
	if t1.ID() != "t1" || t2.ID() != "t2" {
		t.Errorf("the plan tasks hold ids %q and %q, want t1 and t2", t1.ID(), t2.ID())
	}
	if changed := t1.Children[1].ID(); changed == live.Children[2].Children[1].ID() {
		t.Errorf("t1's changed line kept the id %q of the line it replaced, want a fresh one", changed)
	}
}

// A reupload of a large document keeps the id of each block it leaves unchanged: an unchanged
// table of 2,000 rows whose second column repeats one value, 6,000 equal paragraphs whose two
// unique ends the upload swaps, and, with one paragraph inserted before them, 4,000 named callouts
// of one body and 6,000 code blocks of one text in distinct languages, whose blocks differ in an
// attribute alone; and those code blocks with the first and the last swapped, where a key blind
// to the language would carry each end's id onto the other. An upload that reverses unique
// paragraphs, 6,000 of them or as many short ones as one upload may hold (mostShortParagraphs),
// keeps each one's id past the alignment's bound on its work, where a unique block still pairs by
// its key. Where every tenth of those short paragraphs is the same TBD. and the upload reverses
// the unique ones of the first half, writes the first paragraph as TBD. and changes the last,
// each unique paragraph it keeps keeps its id, and so does each TBD. of the second half, the one
// TBD. on each side of a gap between two unique paragraphs that kept their order. 6,000 paragraphs of 3,000 texts each written twice, reversed, are timed
// alone: past the bound a repeated block may take a fresh id. Each reupload's time is logged,
// before the ids are held; the head-against-base bound on it is
// TestAReuploadCostsAtMostTwiceTheBase's (cmd/dispatch, tag basebuild).
func TestAReuploadOfALargeDocumentKeepsTheIDsOfItsUnchangedBlocks(t *testing.T) {
	t.Parallel()
	var table strings.Builder
	table.WriteString("| Item | Value |\n| --- | --- |\n")
	for row := range 2_000 {
		fmt.Fprintf(&table, "| item %d | same value |\n", row)
	}
	paragraphs := func(first, last string) string {
		return first + "\n\n" + strings.Repeat("Same paragraph.\n\n", 6_000) + last + "\n"
	}
	var callouts, code strings.Builder
	for index := range 4_000 {
		fmt.Fprintf(&callouts, ":::callout{#c%d}\nOne body.\n:::\n\n", index)
	}
	for index := range 6_000 {
		fmt.Fprintf(&code, "```lang%d\nsame code\n```\n\n", index)
	}
	unique := numberedParagraphs(6_000, func(index int) string { return fmt.Sprintf("Paragraph %d with words of its own.", index) })
	twice := numberedParagraphs(6_000, func(index int) string { return fmt.Sprintf("Paragraph %d written twice.", index/2) })
	most := mostShortParagraphs(t)
	short := numberedParagraphs(most, shortParagraph)
	tbd := numberedParagraphs(most, func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return shortParagraph(index)
	})
	halfReversed, halfFrom := firstHalfReversed(tbd, "TBD.")
	swapping := func(first, last int) func(int) int {
		return func(index int) int {
			switch index {
			case first:
				return last
			case last:
				return first
			}
			return index
		}
	}
	reversing := func(count int) func(int) int {
		return func(index int) int { return count - 1 - index }
	}
	for _, test := range []struct {
		name, live, upload string
		// from is the index of the live top-level block whose ids the upload's block at index
		// holds, counting after the inserted ones, or -1 where the upload may give it fresh ids;
		// nil holds each block at its own index. inserted is how many new blocks open the upload,
		// before the live ones.
		from     func(index int) int
		inserted int
	}{
		{name: "an unchanged table of 2,000 rows", live: table.String(), upload: table.String()},
		{
			name:   "6,000 equal paragraphs, their unique ends swapped",
			live:   paragraphs("Start unique.", "End unique."),
			upload: paragraphs("End unique.", "Start unique."),
			from:   swapping(0, 6_001),
		},
		{name: "4,000 named callouts of one body", live: callouts.String(), upload: "Inserted.\n\n" + callouts.String(), inserted: 1},
		{name: "6,000 code blocks of one text in distinct languages", live: code.String(), upload: "Inserted.\n\n" + code.String(), inserted: 1},
		{
			name:   "6,000 code blocks of one text in distinct languages, the first and the last swapped",
			live:   code.String(),
			upload: swappedEnds(code.String()),
			from:   swapping(0, 5_999),
		},
		{name: "6,000 unique paragraphs, reversed", live: joinParagraphs(unique), upload: joinParagraphs(reversedParagraphs(unique)), from: reversing(6_000)},
		{
			name:   "6,000 paragraphs of 3,000 texts each written twice, reversed",
			live:   joinParagraphs(twice),
			upload: joinParagraphs(reversedParagraphs(twice)),
			from:   func(int) int { return -1 },
		},
		{
			name:   "short unique paragraphs, as many as one upload may hold, reversed",
			live:   joinParagraphs(short),
			upload: joinParagraphs(reversedParagraphs(short)),
			from:   reversing(most),
		},
		{
			name:   "short paragraphs, as many as one upload may hold, every tenth TBD., the first half's unique ones reversed, the first written as TBD. and the last changed",
			live:   joinParagraphs(tbd),
			upload: joinParagraphs(halfReversed),
			from:   func(index int) int { return halfFrom[index] },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.live)
			live := liveTree(t, service, artifactID)
			started := time.Now()
			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the reupload = %v, want it taken", err)
			}
			t.Logf("the reupload of %d top-level blocks took %s", len(live.Children), time.Since(started))
			after := liveTree(t, service, artifactID)
			if len(after.Children) != len(live.Children)+test.inserted {
				t.Fatalf("the document holds %d top-level blocks after the reupload, want %d", len(after.Children), len(live.Children)+test.inserted)
			}
			changed, held := 0, 0
			for index := range live.Children {
				from := index
				if test.from != nil {
					from = test.from(index)
				}
				if from < 0 {
					continue
				}
				held++
				if strings.Join(blockIDsOfTree(after.Children[index+test.inserted]), " ") != strings.Join(blockIDsOfTree(live.Children[from]), " ") {
					changed++
				}
			}
			if changed > 0 {
				t.Errorf("%d of %d top-level blocks changed an id of their subtree in a reupload that leaves each unchanged", changed, held)
			}
		})
	}
}

// shortParagraph is a short paragraph of its own text, each as long as the others up to the
// 100,000th, so that one paragraph measures what each adds to a document (mostShortParagraphs).
// Its text holds no space: a space parts a paragraph's text into two inline nodes, which weigh
// it a quarter more, so a document would hold a fifth fewer such paragraphs.
func shortParagraph(index int) string {
	return fmt.Sprintf("Short-%05d.", index)
}

// mostShortParagraphs is how many short paragraphs (shortParagraph) one upload may hold: as many
// as both caps of a document, pmdoc.MaxDocumentBytes of markdown and pmdoc.MaxDocumentElements,
// accept, each paragraph's bytes and weight, and what the document adds beside them, measured as
// an upload's parse counts them (pmdoc.MeasureDocument). That many measure within both caps, and
// one more past one of them.
func mostShortParagraphs(t *testing.T) int {
	t.Helper()
	measure := func(count int) pmdoc.DocumentSize {
		return pmdoc.MeasureDocument(joinParagraphs(numberedParagraphs(count, shortParagraph)))
	}
	one, two := measure(1), measure(2)
	elements, bytes := two.Elements-one.Elements, two.Bytes-one.Bytes
	most := min((pmdoc.MaxDocumentElements-(one.Elements-elements))/elements, (pmdoc.MaxDocumentBytes-(one.Bytes-bytes))/bytes)
	if size := measure(most); size.TooLong() || size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, past what one upload may send", most, size)
	}
	if size := measure(most + 1); !size.TooLong() && !size.TooHeavy() {
		t.Fatalf("%d short paragraphs measure %+v, within what one upload may send, so %d is not the most", most+1, size, most)
	}
	return most
}

// numberedParagraphs is the texts of count paragraphs, text(index) each.
func numberedParagraphs(count int, text func(index int) string) []string {
	texts := make([]string, count)
	for index := range texts {
		texts[index] = text(index)
	}
	return texts
}

// joinParagraphs is markdown of one paragraph of each text, parted by blank lines.
func joinParagraphs(texts []string) string {
	return strings.Join(texts, "\n\n") + "\n"
}

// reversedParagraphs is texts in reverse order.
func reversedParagraphs(texts []string) []string {
	reversed := slices.Clone(texts)
	slices.Reverse(reversed)
	return reversed
}

// firstHalfReversed is texts with the texts of the first half other than repeated in reverse order
// among the places they hold, each repeated text and the rest of the second half left where they
// stand, the first text written as repeated and the last one changed, with no space added, which
// would weigh it more than the cap leaves: the second half's repeated texts then stand at neither
// end of the list, nor in the same places among the repeated texts alone. It answers too, for each
// place of the upload, the place in texts its text comes from, or -1 for a repeated text of the
// first half, which an upload may give a fresh id, and for the changed last text.
func firstHalfReversed(texts []string, repeated string) ([]string, []int) {
	upload := slices.Clone(texts)
	from := make([]int, len(texts))
	var places []int
	for index, text := range texts {
		from[index] = index
		if index >= len(texts)/2 {
			continue
		}
		if text == repeated {
			from[index] = -1
		} else {
			places = append(places, index)
		}
	}
	for at, place := range places {
		source := places[len(places)-1-at]
		upload[place], from[place] = texts[source], source
	}
	last := len(texts) - 1
	upload[0], from[0] = repeated, -1
	upload[last], from[last] = texts[last]+"Changed.", -1
	return upload, from
}

// blockIDsOfTree is the id of node and of each block under it, in document order.
func blockIDsOfTree(node *pmdoc.Node) []string {
	var ids []string
	pmdoc.Walk(node, func(child *pmdoc.Node) bool {
		if id := child.ID(); id != "" {
			ids = append(ids, id)
		}
		return true
	})
	return ids
}

func uploadThreadID(index int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", 900+index)
}

// A whole-document upload keeps each copy of a repeated block among the blocks it stood among: a
// copy keeps its own id or takes a fresh one, never an equal copy's, however the upload moves a
// unique block past the copies or writes another copy among them. A comment on the TBD of section
// B stays on that paragraph when section A moves to the end.
func TestAnUploadKeepsEqualCopiesAmongTheBlocksTheyStoodAmong(t *testing.T) {
	t.Parallel()
	sections := "## A\n\nTBD.\n\n## B\n\nTBD.\n\n## C\n\nTBD.\n"
	for _, test := range []struct {
		name, live, upload string
		// kept is the live block, by its top-level index, whose id each top-level block of the
		// upload keeps; every other block of the upload takes a fresh id.
		kept map[int]int
	}{
		{
			name: "section A moved to the end", live: sections,
			upload: "## B\n\nTBD.\n\n## C\n\nTBD.\n\n## A\n\nTBD.\n",
			kept:   map[int]int{0: 2, 1: 3, 2: 4, 3: 5, 4: 0},
		},
		{
			name: "a copy written before the first unique block", live: "A.\n\nS.\n\nS.\n\nS.\n\nB.\n",
			upload: "S.\n\nA.\n\nS.\n\nS.\n\nS.\n\nB.\n",
			kept:   map[int]int{1: 0, 2: 1, 3: 2, 4: 3, 5: 4},
		},
		{
			name: "the copies before and after two unique blocks", live: "S.\n\nA.\n\nS.\n\nB.\n",
			upload: "A.\n\nS.\n\nB.\n\nS.\n",
			kept:   map[int]int{0: 1, 1: 2, 2: 3},
		},
		{
			name: "a second TBD under section A", live: sections,
			upload: "## A\n\nTBD.\n\nTBD.\n\n## B\n\nTBD.\n\n## C\n\nTBD.\n",
			kept:   map[int]int{0: 0, 1: 1, 3: 2, 4: 3, 5: 4, 6: 5},
		},
		{
			name: "a rule between a heading and its paragraph, another rule further on", live: "# Head\n\nPara.\n\n---\n\nEnd.\n",
			upload: "# Head\n\n---\n\nPara.\n\n---\n\nEnd.\n",
			kept:   map[int]int{0: 0, 2: 1, 3: 2, 4: 3},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.live)
			var thread string
			if test.live == sections {
				thread = uploadThreadID(0)
				second := 1
				anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
					Kind: MarkComment, ID: thread, By: model.Actor{Kind: "user", ID: "alice"},
				}, "TBD", &second)
				if err != nil || anchored.BlockID == "" {
					t.Fatalf("mark the TBD of section B = %+v, %v, want it in a block", anchored, err)
				}
				encoded, err := json.Marshal(map[string]any{
					"artifact_id": artifactID, "mark_id": thread, "version": 1,
					"quote": "TBD", "orphaned": false, "block_id": anchored.BlockID,
				})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := service.store.Pool.Exec(context.Background(), `
					insert into comments (id, issue_key, author, body, anchor)
					values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'On B', $2)
				`, thread, encoded); err != nil {
					t.Fatalf("insert the comment on B's TBD: %v", err)
				}
			}
			live := liveTree(t, service, artifactID)
			liveIDs := map[string]bool{}
			for _, block := range live.Children {
				liveIDs[block.ID()] = true
			}

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
			settleCurrentGeneration(t, service, artifactID)

			after := liveTree(t, service, artifactID)
			for index, block := range after.Children {
				from, keeps := test.kept[index]
				switch {
				case keeps && block.ID() != live.Children[from].ID():
					t.Errorf("block %d (%s %q) has the id %q after the upload, want the %q of live block %d",
						index, block.Type, pmdoc.TextContent(block), block.ID(), live.Children[from].ID(), from)
				case !keeps && liveIDs[block.ID()]:
					t.Errorf("block %d (%s %q) took the live id %q, want a fresh one: it is a copy the upload wrote or moved",
						index, block.Type, pmdoc.TextContent(block), block.ID())
				}
			}
			if thread == "" {
				return
			}
			var block string
			var orphaned bool
			if err := service.store.Pool.QueryRow(context.Background(),
				`select coalesce(anchor->>'block_id', ''), coalesce((anchor->>'orphaned')::boolean, false) from comments where id = $1`,
				thread).Scan(&block, &orphaned); err != nil {
				t.Fatalf("read the comment on B's TBD: %v", err)
			}
			var want string
			for index, heading := range after.Children[:len(after.Children)-1] {
				if heading.Type == "heading" && pmdoc.TextContent(heading) == "B" {
					want = after.Children[index+1].ID()
				}
			}
			if block != want || orphaned {
				t.Errorf("the comment on B's TBD names the block %q, orphaned=%t, want B's TBD %q, not orphaned", block, orphaned, want)
			}
		})
	}
}

// swappedEnds is markdown with its first and its last block swapped, its blocks parted by blank
// lines.
func swappedEnds(markdown string) string {
	blocks := strings.Split(strings.TrimRight(markdown, "\n"), "\n\n")
	blocks[0], blocks[len(blocks)-1] = blocks[len(blocks)-1], blocks[0]
	return strings.Join(blocks, "\n\n") + "\n"
}
