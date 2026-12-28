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

type uploadThread struct {
	id, quote, paragraph string
	occurrence           *int
}

func anchorUploadThread(t *testing.T, service *Service, artifactID string, thread uploadThread) {
	t.Helper()
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: thread.id, By: model.Actor{Kind: "user", ID: "alice"},
	}, thread.quote, thread.occurrence)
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
	for _, test := range []struct {
		name, seed, upload string
		blocks             int
		threads            []uploadThread
		kept               map[int]int
	}{
		{
			name: "a paragraph moved to the end", seed: opening + moved + rest,
			upload: opening + rest + "\n" + moved, blocks: 16,
			threads: []uploadThread{
				{id: uploadThreadID(0), quote: "moves to the end", paragraph: "The paragraph that moves to the end."},
				{id: uploadThreadID(1), quote: "the move passes", paragraph: "A paragraph the move passes, with a thread."},
			},
		},
		{
			name:   "a move across rules leaves the repeated tail unchanged",
			seed:   "H\n\n***\n\nA\n\nB\n\n***\n\nC\n\nZ\n\nZ\n\nY\n\nY\n",
			upload: "H\n\nA\n\n***\n\nB\n\n***\n\nC\n\nZ\n\nZ\n\nY\n\nY\n",
			blocks: 10, kept: map[int]int{6: 6, 7: 7, 8: 8, 9: 9},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			for _, thread := range test.threads {
				anchorUploadThread(t, service, artifactID, thread)
			}
			live := liveTree(t, service, artifactID)
			if got := len(live.Children); got != test.blocks {
				t.Fatalf("the document holds %d top-level blocks, want %d", got, test.blocks)
			}
			var before map[string]string
			if test.kept == nil {
				before = blockIDsByContent(t, live)
			}

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
			after := liveTree(t, service, artifactID)
			if got := len(after.Children); got != test.blocks {
				t.Fatalf("the upload holds %d top-level blocks, want %d", got, test.blocks)
			}
			for index, from := range test.kept {
				if got, want := after.Children[index].ID(), live.Children[from].ID(); got == "" || got != want {
					t.Errorf("unchanged block %d (%q) has id %q after the upload, want its live id %q",
						index, pmdoc.TextContent(after.Children[index]), got, want)
				}
			}
			settleCurrentGeneration(t, service, artifactID)
			after = liveTree(t, service, artifactID)
			if test.kept == nil {
				if last := pmdoc.TextContent(after.Children[len(after.Children)-1]); last != strings.TrimSpace(moved) {
					t.Fatalf("the last block after the upload holds %q, want the paragraph the upload moved there", last)
				}
				requireUnchangedBlocksKeepTheirIDs(t, before, blockIDsByContent(t, after), len(before))
			}
			for index, from := range test.kept {
				if got, want := after.Children[index].ID(), live.Children[from].ID(); got == "" || got != want {
					t.Errorf("unchanged block %d (%q) has id %q after settlement, want its live id %q",
						index, pmdoc.TextContent(after.Children[index]), got, want)
				}
			}
			for _, thread := range test.threads {
				requireThreadOnItsParagraph(t, service, after, thread)
			}
		})
	}
}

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
	requireUnchangedBlocksKeepTheirIDs(t, before, blockIDsByContent(t, after), 10)
	for _, thread := range threads {
		requireThreadOnItsParagraph(t, service, after, thread)
	}
}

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
	requireUnchangedBlocksKeepTheirIDs(t, before, blockIDsByContent(t, after), 5)
	if got := after.Children[1].ID(); got != "c1" {
		t.Errorf("the callout has id %q, want the c1 its markdown names", got)
	}
	for _, thread := range threads {
		requireThreadOnItsParagraph(t, service, after, thread)
	}
}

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

func TestAnUploadThatReordersTypedBlocksKeepsTheIDsOfTheirUnchangedChildren(t *testing.T) {
	t.Parallel()
	task := func(id, last string) string {
		return ":::plan_task{#" + id + "}\nStatus: open.\n\n" + last + "\n:::\n\n"
	}
	for _, test := range []struct {
		name, seed, upload string
		liveTask, nextTask int
	}{
		{
			name:     "t1 moved before the mover",
			seed:     "Intro paragraph.\n\nMover paragraph.\n\n" + task("t1", "Do X.") + task("t2", "Do Y."),
			upload:   "Intro paragraph.\n\n" + task("t1", "Do X now.") + "Mover paragraph.\n\n" + task("t2", "Do Y."),
			liveTask: 2, nextTask: 1,
		},
		{
			name:     "t1 moved after the mover",
			seed:     "Intro paragraph.\n\n" + task("t1", "Do X.") + "Mover paragraph.\n\n" + task("t2", "Do Y."),
			upload:   "Intro paragraph.\n\nMover paragraph.\n\n" + task("t1", "Do X now.") + task("t2", "Do Y."),
			liveTask: 1, nextTask: 2,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			live := liveTree(t, service, artifactID)
			if len(live.Children) != 4 || live.Children[test.liveTask].ID() != "t1" || live.Children[3].ID() != "t2" {
				t.Fatalf("the document holds %d top-level blocks, want the intro, the mover, t1 and t2", len(live.Children))
			}
			liveT1, liveT2 := live.Children[test.liveTask], live.Children[3]
			if len(liveT1.Children) != 2 || len(liveT2.Children) != 2 {
				t.Fatal("the seeded plan tasks must each hold two paragraphs")
			}

			if _, err := joinedReplaceText(service, artifactID, test.upload, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("the upload = %v, want it taken", err)
			}
			settleCurrentGeneration(t, service, artifactID)

			after := liveTree(t, service, artifactID)
			if len(after.Children) != 4 {
				t.Fatalf("the upload holds %d top-level blocks, want 4", len(after.Children))
			}
			t1, mover, t2 := after.Children[test.nextTask], after.Children[3-test.nextTask], after.Children[3]
			if len(t1.Children) != 2 || len(t2.Children) != 2 {
				t.Fatal("the uploaded plan tasks must each hold two paragraphs")
			}
			for _, pair := range []struct {
				what      string
				got, want *pmdoc.Node
			}{
				{"the intro", after.Children[0], live.Children[0]},
				{"the mover", mover, live.Children[3-test.liveTask]},
				{"t1's unchanged first line", t1.Children[0], liveT1.Children[0]},
				{"t2's first line", t2.Children[0], liveT2.Children[0]},
				{"t2's last line", t2.Children[1], liveT2.Children[1]},
			} {
				if got, want := pair.got.ID(), pair.want.ID(); got == "" || got != want {
					t.Errorf("%s (%q) has id %q after the upload, want the %q it held", pair.what, pmdoc.TextContent(pair.got), got, want)
				}
			}
			if t1.ID() != "t1" || t2.ID() != "t2" {
				t.Errorf("the plan tasks hold ids %q and %q, want t1 and t2", t1.ID(), t2.ID())
			}
			changed := t1.Children[1].ID()
			if changed == "" || slices.Contains(blockIDsOfTree(live), changed) {
				t.Errorf("t1's changed line has id %q, want a fresh one", changed)
			}
		})
	}
}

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
	twice := numberedParagraphs(6_000, func(index int) string { return fmt.Sprintf("Paragraph %d written twice.", index%3_000) })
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
		from               func(index int) int
		inserted           int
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

func shortParagraph(index int) string {
	return fmt.Sprintf("Short-%05d.", index)
}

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

func numberedParagraphs(count int, text func(index int) string) []string {
	texts := make([]string, count)
	for index := range texts {
		texts[index] = text(index)
	}
	return texts
}

func joinParagraphs(texts []string) string {
	return strings.Join(texts, "\n\n") + "\n"
}

func reversedParagraphs(texts []string) []string {
	reversed := slices.Clone(texts)
	slices.Reverse(reversed)
	return reversed
}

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

func TestAnUploadKeepsEqualCopiesAmongTheBlocksTheyStoodAmong(t *testing.T) {
	t.Parallel()
	sections := "## A\n\nTBD.\n\n## B\n\nTBD.\n\n## C\n\nTBD.\n"
	for _, test := range []struct {
		name, live, upload string
		kept               map[int]int
	}{
		{
			name: "section A moved to the end", live: sections,
			upload: "## B\n\nTBD.\n\n## C\n\nTBD.\n\n## A\n\nTBD.\n",
			kept:   map[int]int{0: 2, 1: 3, 2: 4, 3: 5, 4: 0, 5: 1},
		},
		{
			name: "a copy written before the first unique block", live: "A.\n\nS.\n\nS.\n\nS.\n\nB.\n",
			upload: "S.\n\nA.\n\nS.\n\nS.\n\nS.\n\nB.\n",
			kept:   map[int]int{1: 0, 2: 1, 3: 2, 4: 3, 5: 4},
		},
		{
			name: "the copies before and after two unique blocks", live: "S.\n\nA.\n\nS.\n\nB.\n",
			upload: "A.\n\nS.\n\nB.\n\nS.\n",
			kept:   map[int]int{0: 1, 1: 2, 2: 3, 3: 0},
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

func swappedEnds(markdown string) string {
	blocks := strings.Split(strings.TrimRight(markdown, "\n"), "\n\n")
	blocks[0], blocks[len(blocks)-1] = blocks[len(blocks)-1], blocks[0]
	return strings.Join(blocks, "\n\n") + "\n"
}
