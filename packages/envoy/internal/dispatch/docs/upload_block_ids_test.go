package docs

import (
	"context"
	"encoding/json"
	"fmt"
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

func uploadThreadID(index int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", 900+index)
}
