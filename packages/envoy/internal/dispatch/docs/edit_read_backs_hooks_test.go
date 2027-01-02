//go:build testhooks

package docs

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const editedOnce = "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n"

var editsParsedOnce = []struct {
	name   string
	ops    []model.EditOp
	moved  string
	blocks []string
	parses int64
	stored string
}{
	{
		name:   "an added row",
		ops:    []model.EditOp{{Op: "insert", After: "row-cell", Markdown: "| s |"}},
		blocks: []string{"row-cell"},
		parses: 1,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n| s |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "an added paragraph",
		ops:    []model.EditOp{{Op: "insert", After: "Intro.", Markdown: "Added."}},
		blocks: []string{"Intro."},
		parses: 0,
		stored: "Intro.\n\nAdded.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "a paragraph replaced by two",
		ops:    []model.EditOp{{Op: "replace", Find: "Body text.", With: "One.\n\nTwo."}},
		blocks: []string{"Body text."},
		parses: 1,
		stored: "Intro.\n\nOne.\n\nTwo.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "a paragraph replaced by a list whose spacing agrees",
		ops:    []model.EditOp{{Op: "replace", Find: "Body text.", With: "- one\n- two"}},
		blocks: []string{"Body text."},
		parses: 1,
		stored: "Intro.\n\n- one\n- two\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "a paragraph beside a list replaced by a list",
		ops:    []model.EditOp{{Op: "replace", Find: "Beside.", With: "- one\n- two"}},
		blocks: []string{"Beside."},
		parses: 0,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\n* one\n* two\n",
	},
	{
		name:   "an item's paragraph replaced by blocks that spread the item, whose spacing the server settles",
		ops:    []model.EditOp{{Op: "replace", Find: "kept", With: "One.\n\nTwo.\n\n- three"}},
		blocks: []string{"kept"},
		parses: 2,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- One.\n\n  Two.\n\n  - three\n- too\n\nBeside.\n",
	},
	{
		name:   "an item moved before the one above it",
		ops:    []model.EditOp{{Op: "move", Before: "kept"}},
		moved:  "too",
		blocks: []string{"kept", "too"},
		parses: 1,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- too\n- kept\n\nBeside.\n",
	},
	{
		name:   "an added paragraph, then a changed word",
		ops:    []model.EditOp{{Op: "insert", After: "Intro.", Markdown: "Added."}, {Op: "replace", Find: "Body", With: "Changed"}},
		blocks: []string{"Intro.", "Body text."},
		parses: 1,
		stored: "Intro.\n\nAdded.\n\nChanged text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditParsesTheSameMarkdownOnce(t *testing.T) {
	for _, test := range editsParsedOnce {
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, guarded=%v", test.name, guarded), func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, editedOnce)
				settleCurrentGeneration(t, service, artifactID)
				ops := slices.Clone(test.ops)
				if test.moved != "" {
					ops[0].Block = blockIDOfText(t, liveTree(t, service, artifactID), test.moved)
				}
				var guard *model.EditPrecondition
				if guarded {
					guard = &model.EditPrecondition{}
					tree := liveTree(t, service, artifactID)
					named := make([]string, 0, len(test.blocks))
					for _, text := range test.blocks {
						named = append(named, blockIDOfText(t, tree, text))
					}
					pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
						if slices.Contains(named, node.ID()) {
							token, err := nodeToken(node)
							if err != nil {
								t.Fatal(err)
							}
							guard.Blocks = append(guard.Blocks, model.EditBlockPrecondition{ID: node.ID(), Token: token})
						}
						return true
					})
					if len(guard.Blocks) != len(named) {
						t.Fatalf("the guard covers %d blocks, want %d", len(guard.Blocks), len(named))
					}
				}
				var parses atomic.Int64
				testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(int) { parses.Add(1) }))

				outcome, err := joinedApplyOps(service, artifactID, ops, editingSession, guard)

				if err != nil || !outcome.Changed {
					t.Fatalf("the edit answered %+v, %v", outcome, err)
				}
				if got := parses.Load(); got != test.parses {
					t.Errorf("the edit parsed a whole document %d times to compare it, want %d", got, test.parses)
				}
				if stored := documentText(t, service, artifactID); stored != test.stored {
					t.Errorf("the document is stored as %q, want %q", stored, test.stored)
				}
			})
		}
	}
}

//nolint:paralleltest // it counts the block work of the whole process (pmdoc.CountBlockWorkForTest).
func TestABatchOfHeaderEditsReadsEachTableBackOnce(t *testing.T) {
	const lead = "Before.\n\n"
	edited := "| One | Two | Three | Four |\n| --- | --- | --- | --- |\n| 1 | 2 | 3 | 4 |\n"
	tree, err := parseInput(edited)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	var ops []model.EditOp
	want := []int{len(lead + edited), len(lead + edited)}
	for _, heading := range []string{"One", "Two", "Three", "Four"} {
		ops = append(ops, model.EditOp{Op: "replace", Find: heading, With: heading + " changed"})
		edited = strings.Replace(edited, heading, heading+" changed", 1)
		want = append(want, len(lead+edited), len(lead+edited))
	}
	var counted []int
	testcleanup.Add(t, pmdoc.CountBlockWorkForTest(func(bytes int) { counted = append(counted, bytes) }))

	batch, err := applyOperations(tree, ops)
	if err == nil {
		batch, err = settleBatchTree(batch)
	}

	if err != nil {
		t.Fatalf("edit the header: %v", err)
	}
	slices.Sort(counted)
	if !slices.Equal(counted, want) {
		t.Errorf("%d edits of a table's header did %v bytes of block work, want the render and the parse of each of its %d states once, %v",
			len(ops), counted, len(ops)+1, want)
	}
	if stored, err := renderTree(batch.tree); err != nil || stored != edited {
		t.Errorf("the batch leaves %q (%v), want %q", stored, err, edited)
	}
}

func openDocument(t *testing.T, markdown string) (*Service, string, *roomPeer) {
	t.Helper()
	service, artifactID := newResidentReadService(t, markdown)
	return service, artifactID, newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
}

func numberedLines(count int) string {
	var text strings.Builder
	for index := range count {
		fmt.Fprintf(&text, "Paragraph %d of the document, which no edit of this test names.\n\n", index)
	}
	return text.String()
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditOfAnOpenDocumentReadsBackTheBlocksItChanges(t *testing.T) {
	service, artifactID, peer := openDocument(t, "First.\n\n"+numberedLines(60)+"Middle.\n\n"+numberedLines(60)+
		"- one item\n- another\n\nBetween.\n\n| h |\n| --- |\n| row-cell |\n\nLast.\n")
	var read []int
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { read = append(read, bytes) }))
	for _, step := range []struct {
		name  string
		write func(t *testing.T)
		op    model.EditOp
		whole bool
	}{
		{name: "the first edit reads the whole document", op: model.EditOp{Op: "replace", Find: "Middle.", With: "Middle, changed."}, whole: true},
		{name: "the next one reads its own blocks", op: model.EditOp{Op: "replace", Find: "Middle, changed.", With: "Middle, changed again."}},
		{name: "so does one of the first block", op: model.EditOp{Op: "replace", Find: "First.", With: "First, changed."}},
		{name: "and one that adds a paragraph", op: model.EditOp{Op: "insert", After: "Last.", Markdown: "Added."}},
		{name: "and one that adds an item to a list", op: model.EditOp{Op: "insert", After: "one item", Markdown: "- an added item"}},
		{name: "and one that adds a row to a table", op: model.EditOp{Op: "insert", After: "row-cell", Markdown: "| an added row |"}},
		{name: "and one that adds a list after a list", op: model.EditOp{Op: "insert", Before: "Between.", Markdown: "- a list of its own"}},
		{name: "and one that replaces a paragraph by blocks", op: model.EditOp{Op: "replace", Find: "Added.", With: "Added, changed.\n\n- and a list"}},
		{name: "one after a browser's edit reads the whole document", write: func(t *testing.T) {
			peer.sync()
			peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[3].Children[0].Text = "A browser wrote this."
				return tree
			})
		}, op: model.EditOp{Op: "replace", Find: "Middle, changed again.", With: "Middle."}, whole: true},
		{name: "and the next one its own blocks again", op: model.EditOp{Op: "replace", Find: "Middle.", With: "The end."}},
		{name: "one after a comment's mark its own blocks", write: func(t *testing.T) {
			insertAnchoredCommentWithID(t, service, artifactID, uploadCommentID(0), "The end.")
		}, op: model.EditOp{Op: "replace", Find: "First, changed.", With: "First."}},
		{name: "and one after an upload its own blocks", write: func(t *testing.T) {
			if _, err := joinedReplaceText(service, artifactID, roomMarkdown(t, service, artifactID)+"\nUploaded.\n", editingSession); err != nil {
				t.Fatal(err)
			}
		}, op: model.EditOp{Op: "replace", Find: "Uploaded.", With: "Uploaded, changed."}},
	} {
		if step.write != nil {
			step.write(t)
		}
		read = nil
		if outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{step.op}, editingSession, nil); err != nil || !outcome.Changed {
			t.Fatalf("%s: the edit answered %+v, %v", step.name, outcome, err)
		}
		var want []int
		if step.whole {
			want = []int{len(roomMarkdown(t, service, artifactID))}
		}
		if !slices.Equal(read, want) {
			t.Errorf("%s: the edit read whole texts of %v bytes back, want %v", step.name, read, want)
		}
		text, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
		if err != nil {
			t.Fatal(err)
		}
		if stored := documentText(t, service, artifactID); stored != text {
			t.Errorf("%s: the document's text is %q, want the whole render %q", step.name, stored, text)
		}
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditExcusesNoHeadingForAnIDThatAPageSet(t *testing.T) {
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "## Plan\n\n"+numberedLines(10)+"Middle.\n\n## End\n\n"+numberedLines(10))
	peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
	peer.editTree(setHeadingID("a-heading"))
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Middle.", With: "Middle, changed."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	requireHeadingID := func() {
		t.Helper()
		tree := liveTree(t, service, artifactID)
		if core, _ := tree.Children[0].Attrs.Core.(pmdoc.HeadingAttrs); core.ID != pmdoc.Some("a-heading") {
			t.Fatalf("the first heading holds %+v, want the id that the page set", core)
		}
	}
	requireHeadingID()
	var read []int
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { read = append(read, bytes) }))

	outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Middle, changed.", With: "The middle."}}, editingSession, nil)

	if err != nil || !outcome.Changed || len(read) != 0 {
		t.Errorf("the second edit answered %+v, %v and read whole texts of %v bytes back, want none", outcome, err, read)
	}
	if got := logs.Lines(excusedBlockMessage); got != "" {
		t.Errorf("the edits logged blocks that read back otherwise:\n%s", got)
	}
	requireHeadingID()
	if _, err := namedVersion(t, service, artifactID, "The plan", editingSession); err != nil {
		t.Fatal(err)
	}
	want := "## Plan\n\n" + numberedLines(10) + "The middle.\n\n## End\n\n" + strings.TrimSuffix(numberedLines(10), "\n")
	if stored := latestVersionMarkdown(t, service, artifactID); stored != want {
		t.Errorf("the version after the edits holds\n%s\nwant\n%s", stored, want)
	}
}

func TestAnEditBesideAQuoteThatAPersonEmptiedIsStored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, headingID string }{
		{name: "no page gave a heading its id"},
		{name: "a page gave the heading its id", headingID: "a-heading"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "## Plan\n\n> One.\n>\n> Two.\n\nText.\n")
			peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
			peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				for _, paragraph := range tree.Children[1].Children {
					paragraph.Children = nil
				}
				return tree
			})
			if test.headingID != "" {
				peer.editTree(setHeadingID(test.headingID))
			}
			before := roomMarkdown(t, service, artifactID)

			outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Text.", With: "Text, changed."}}, editingSession, nil)

			if err != nil || !outcome.Changed {
				t.Fatalf("the edit answered %+v, %v, want it stored", outcome, err)
			}
			if got, want := roomMarkdown(t, service, artifactID), strings.Replace(before, "Text.", "Text, changed.", 1); got != want {
				t.Errorf("the document reads\n%q\nwant\n%q", got, want)
			}
		})
	}
}

func TestAReplacementThatLeavesNothingButEmptyParagraphsIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, markdown, first, last string }{
		{"a quote", "> One.\n>\n> Two.\n\nText.\n", "One.", "Two."},
		{"a ticked item", "- [x] Done.\n\n  Details.\n\nText.\n", "Details.", "Done."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, test.markdown)
			empty := func(text string) error {
				_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: text, With: ""}}, editingSession, nil)
				return err
			}
			if err := empty(test.first); err != nil {
				t.Fatalf("empty the paragraph %q: %v", test.first, err)
			}
			before := roomMarkdown(t, service, artifactID)

			err := empty(test.last)

			var refused *ErrInvalidOp
			if !errors.As(err, &refused) || refused.Field != "with" {
				t.Errorf("the replacement of %q answered %v, want its new text refused", test.last, err)
			}
			if after := roomMarkdown(t, service, artifactID); after != before {
				t.Errorf("the refused replacement left\n%q\nin place of\n%q", after, before)
			}
		})
	}
}

func TestAnEditOfAnOpenDocumentWeighsTheWholeOfIt(t *testing.T) {
	t.Parallel()
	// A paragraph of n backticks makes n elements more than a paragraph of one word, since each is always written with a
	// backslash.
	const backtick = "\\`"
	for _, test := range []struct {
		name  string
		stale bool
	}{
		{name: "a document that reads back"},
		{name: "a document with a block that a browser left unreadable", stale: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelWarn)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, "foo <div>x</div> bar\n\n"+numberedLines(10)+"Middle.\n\n"+numberedLines(10))
			peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
			var excused int
			if test.stale {
				peer.editTree(deleteRun("foo "))
				excused = 1
			}
			replace := func(find, with string) error {
				_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, editingSession, nil)
				return err
			}
			if err := replace("Middle.", "Changed."); err != nil {
				t.Fatal(err)
			}
			before := pmdoc.MeasureDocument(roomMarkdown(t, service, artifactID)).Elements
			past := pmdoc.MaxDocumentElements - before + 1
			want := fmt.Sprintf("make %d elements, past the %d one document may hold (it made %d)", pmdoc.MaxDocumentElements+1, pmdoc.MaxDocumentElements, before)

			if err := replace("Changed.", strings.Repeat(backtick, past)); !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want) {
				t.Errorf("an edit past the limit = %v, want it refused: %s", err, want)
			}
			if err := replace("Changed.", strings.Repeat(backtick, past-1)); err != nil {
				t.Errorf("an edit up to the limit = %v, want it taken", err)
			}
			if got := strings.Count(logs.Lines(excusedBlockMessage), excusedBlockMessage); got != 2*excused {
				t.Errorf("the two edits that were stored logged %d blocks that already read back otherwise, want %d", got, 2*excused)
			}
		})
	}
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditWeighsTheDocumentAsItStandsUnderItsLock(t *testing.T) {
	for _, test := range []struct {
		name          string
		types, closes bool
	}{
		{name: "nothing changes after the read before the lock"},
		{name: "a browser leaves a block unreadable", types: true},
		{name: "the room closes", closes: true},
		{name: "a browser leaves a block unreadable and the room closes", types: true, closes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs, logger := testLogger(slog.LevelWarn)
			service, artifactID := newTestServiceTo(t, logger)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			seedServiceText(t, service, artifactID, numberedLines(10)+"foo <div>x</div> bar\n\n"+numberedLines(10)+"Middle.\n")
			peer := newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Middle.", With: "Middle, changed."}}, editingSession, nil); err != nil {
				t.Fatal(err)
			}
			peer.sync()
			loaded, err := loadEdit(t.Context(), service, artifactID)
			if err != nil {
				t.Fatalf("read the document before the lock: %v", err)
			}
			if test.types {
				peer.editTree(deleteRun("foo "))
				waitForLandedAppends(t, service, artifactID)
			}
			if test.closes {
				closeDocumentRoom(t, service, artifactID)
			}
			var read []int
			testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { read = append(read, bytes) }))

			outcome, _, err := applyLoadedEdit(service, loaded, artifactID, []model.EditOp{{Op: "replace", Find: "Middle, changed.", With: "The end."}}, nil, func() {})

			if err != nil || !outcome.Changed {
				t.Fatalf("the edit answered %+v, %v", outcome, err)
			}
			if whole := len(read) > 0; whole != (test.types || test.closes) {
				t.Errorf("the edit read whole texts of %v bytes back, want one read: %t", read, test.types || test.closes)
			}
			excused := 0
			if test.types {
				excused = 1
			}
			if got := strings.Count(logs.Lines(excusedBlockMessage), excusedBlockMessage); got != excused {
				t.Errorf("the edit logged %d blocks that already read back otherwise, want %d", got, excused)
			}
			text, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
			if err != nil {
				t.Fatal(err)
			}
			if stored := documentText(t, service, artifactID); stored != text || !strings.Contains(text, "The end.") {
				t.Errorf("the document's text is %q, want the whole render %q with the edit", stored, text)
			}
		})
	}
}

//nolint:paralleltest // it counts the nodes that the whole process visits (pmdoc.CountTreeWorkForTest).
func TestAnEditReadsNoBlockAgainForItsIDs(t *testing.T) {
	const paragraphs = 400
	tree, err := pmdoc.Parse(strings.Repeat("A paragraph.\n\n", paragraphs))
	if err != nil {
		t.Fatal(err)
	}
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	edited := *tree
	edited.Children = slices.Clone(tree.Children)
	edited.Children[7] = tree.Children[7].Clone()
	edited.Children[7].Children[0].Text = "Another paragraph."
	reads := func(work func() error) int {
		t.Helper()
		var read atomic.Int64
		defer pmdoc.CountTreeWorkForTest(func(nodes int) { read.Add(int64(nodes)) })()
		if err := work(); err != nil {
			t.Fatal(err)
		}
		return int(read.Load())
	}
	starts := func(valid pmdoc.ValidDocument) (start *batchTree, read int) {
		read = reads(func() (err error) {
			start, err = editTree(valid, func() (*pmdoc.Node, error) { return nil, errors.New("the edit reads a tree of its own") })
			return err
		})
		return start, read
	}
	_, counting := starts(valid)
	start, started := starts(valid.WithDistinctBlockIDs())
	stamps := reads(func() error {
		if stamped := start.stampAskBlocks(); stamped != nil {
			t.Errorf("the edit renames the asks %+v", stamped)
		}
		return nil
	})
	settles := func(ids *pmdoc.DistinctBlockIDs) int {
		return reads(func() error {
			_, err := settleBatchTree(editBatch{beforeTree: tree, tree: &edited, distinctIDs: ids})
			return err
		})
	}
	settled, walking := settles(start.distinctIDs), settles(nil)
	t.Logf("an edit reads %d nodes at its start, %d for its ask blocks and %d at its end; where its ids are not known, %d at its start and %d at its end", started, stamps, settled, counting, walking)
	if counting-started < paragraphs || stamps != 0 || walking-settled < paragraphs {
		t.Errorf("an edit whose ids are known reads %d nodes at its start, %d for its ask blocks and %d at its end, want at least %d less than %d, 0, and as much less than %d",
			started, stamps, settled, paragraphs, counting, walking)
	}
}
