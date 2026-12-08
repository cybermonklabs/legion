package docs

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// misreadBefore is a paragraph of an emphasised `(` and then a `y` both emphasised and strong,
// which reads back as written. misreadSpelled is the paragraph that writes a strong `x` between
// the two, in the spelling the writer gives it (its `x` a reference, so the run of three asterisks
// after the `(` both closes and opens: pmdoc's finalResorts), and misreadWritten the same tree
// with the `x` written as a letter, where that run cannot close the emphasis, so the text reads
// back otherwise and an upload of it is refused.
const misreadBefore = "*(**y***\n"
const misreadSpelled, misreadWritten = "*(***&#120;*y***", "*(***x*y***"

// misreadReplace writes misreadSpelled's tree over plain text, so no span of the text it replaces
// is carried onto what it writes.
var misreadReplace = model.EditOp{Op: "replace", Find: "Before.", With: misreadSpelled}

// judgeAsUnreadable has the stored-text check judge every text holding misreadSpelled with
// misreadWritten in its place (judgedTexts): a spelling of the same tree that reads back otherwise,
// which no tree a test builds renders to. It fails the test where no text the check judged held
// misreadSpelled, since the check was then handed nothing that reads back otherwise.
func judgeAsUnreadable(t *testing.T) {
	t.Helper()
	var rewritten atomic.Int64
	rewrite := func(markdown string) string {
		if strings.Contains(markdown, misreadSpelled) {
			rewritten.Add(1)
		}
		return strings.ReplaceAll(markdown, misreadSpelled, misreadWritten)
	}
	judgedTexts.Store(&rewrite)
	testcleanup.Add(t, func() {
		judgedTexts.Store(nil)
		if rewritten.Load() == 0 {
			t.Errorf("the stored-text gate judged no text holding %q", misreadSpelled)
		}
	})
}

// The edit misreadReplace makes is stored with a text an upload of it is stored with: the writer
// spells the run it leaves so it reads back.
func TestAnEditOfARunTheWriterOnceMisspelledIsStoredAsAnUploadOfItIs(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n")
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{misreadReplace}, editingSession, nil); err != nil {
		t.Fatalf("the edit was refused: %v", err)
	}
	stored := documentText(t, service, artifactID)
	if _, err := pmdoc.ParseForWrite(stored, nil); err != nil {
		t.Fatalf("an upload of the stored text %q is refused: %v", stored, err)
	}
	if !strings.Contains(stored, misreadSpelled) {
		t.Errorf("stored %q, want the spelling %q", stored, misreadSpelled)
	}
}

// The text an edit batch stores is judged as an upload of that text is: a replace's own checks
// read back only the shape of the block it changed, so an edit could store a text an upload of it
// is refused for. An edit whose text would read back otherwise is refused with an upload's words,
// on the operation that wrote there, and leaves the document as it was, with a document
// precondition and without one. The check is handed a spelling of the edit's text that reads back
// otherwise (judgeAsUnreadable).
func TestAnEditWhoseTextWouldReadBackOtherwiseIsRefusedAsAnUploadOfItIs(t *testing.T) {
	// Not parallel: it writes the process-wide judgedTexts hook.
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%v", conditional), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Before.\n")
			before := documentText(t, service, artifactID)
			if _, err := pmdoc.ParseForWrite(before, nil); err != nil {
				t.Fatalf("the initial text %q is refused as an upload: %v", before, err)
			}
			var precondition *model.EditPrecondition
			if conditional {
				token, err := nodeToken(liveTree(t, service, artifactID))
				if err != nil {
					t.Fatal(err)
				}
				precondition = &model.EditPrecondition{Document: token}
			}
			judgeAsUnreadable(t)
			_, err := joinedApplyOps(service, artifactID, []model.EditOp{misreadReplace}, editingSession, precondition)
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" || !strings.HasPrefix(err.Error(), "operation 0: ") || !strings.Contains(err.Error(), "reads back otherwise") {
				t.Fatalf("the edit returned %v, want operation 0's with refused as reading back otherwise", err)
			}
			if after := documentText(t, service, artifactID); after != before {
				t.Fatalf("the refused edit left %q, want %q", after, before)
			}
		})
	}
}

// A document whose text already reads back otherwise in one block - a browser edit can leave one -
// still takes an edit elsewhere: the difference the text held before the edit, in the same block
// and the same characters, is not the edit's. It is stored all the same, so it is logged, by block
// id and the kind of difference alone, since a log line carries no document text. A browser writes
// the second block into the tree misreadSpelled spells, and the check is handed that block in a
// spelling that reads back otherwise (judgeAsUnreadable), in the text before the edit and in the
// text the edit stores alike.
func TestAnEditBesideABlockThatAlreadyReadsBackOtherwiseIsStoredAndLogsTheBlock(t *testing.T) {
	// Not parallel: it writes the process-wide judgedTexts hook.
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Plain words.\n\n"+misreadBefore)
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		paragraph := tree.Children[1]
		if len(paragraph.Children) != 2 || pmdoc.TextContent(paragraph) != "(y" {
			t.Fatalf("the second block does not hold misreadBefore")
		}
		var strong pmdoc.Mark
		for _, mark := range paragraph.Children[1].Marks {
			if mark.Type == "strong" {
				strong = mark
			}
		}
		x := &pmdoc.Node{Type: "text", Text: "x", Marks: []pmdoc.Mark{strong}}
		paragraph.Children = []*pmdoc.Node{paragraph.Children[0], x, paragraph.Children[1]}
		return tree
	})
	tree := liveTree(t, service, artifactID)
	misread := tree.Children[1].ID()
	stored := documentText(t, service, artifactID)
	if !strings.Contains(stored, misreadSpelled) {
		t.Fatalf("the browser's text %q lacks %q: the edit would prove nothing", stored, misreadSpelled)
	}
	if verdict, err := pmdoc.RefuseMisreadStored(nil, "", tree, strings.ReplaceAll(stored, misreadSpelled, misreadWritten)); err != nil || !errors.Is(verdict.Refusal, pmdoc.ErrMisreadRendering) {
		t.Fatalf("the unreadable spelling is not a misread (%v, %v): the edit would prove nothing", verdict.Refusal, err)
	}
	judgeAsUnreadable(t)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Plain words.", With: "Plain words, edited."}}, editingSession, nil); err != nil {
		t.Fatalf("the edit beside the old misread was refused: %v", err)
	}
	const message = "dispatch: a write stores a block that reads back otherwise, as the text it replaces already did"
	lines := logs.Lines(message)
	want := fmt.Sprintf("room=%s block=%s difference=\"paragraph text\"", artifactID, misread)
	if strings.Count(lines, message) != 1 || !strings.Contains(lines, want) || strings.Contains(lines, misreadWritten) || strings.Contains(lines, "Plain words") {
		t.Fatalf("the stale block's warning = %q, want one text-free warning with %s", lines, want)
	}
}

// An edit settles the spread of only the lists and list items it changed (pmdoc.SettleDerived): an
// item beside the text it writes keeps the spread a browser edit gave it, which its markdown does
// not carry, since that spread is not the edit's, and the edit is stored all the same.
func TestAnEditLeavesTheSpreadOfAnItemBesideTheTextItWrites(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Body.\n- two\n")
	sibling := func(tree *pmdoc.Node) *pmdoc.Node { return tree.Children[0].Children[1] }
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := sibling(tree)
		attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
		attrs.Spread = pmdoc.Some(true)
		item.Attrs.Core = attrs
		return tree
	})
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, editingSession, nil); err != nil {
		t.Fatalf("the edit of the first item was refused: %v", err)
	}
	if spread := sibling(liveTree(t, service, artifactID)).Attrs.Core.(pmdoc.ListItemAttrs).Spread; spread != pmdoc.Some(true) {
		t.Fatalf("the untouched sibling's spread = %v, want true", spread)
	}
}

// countBlockReadBacks counts every read-back of a document-level block the package makes from here
// to the end of the test (blockReadBacksCounted), as countRenders records its renders. One test
// counts at a time, and the count is taken away in a cleanup (testcleanup.Add).
func countBlockReadBacks(t *testing.T) *atomic.Int64 {
	t.Helper()
	count := &atomic.Int64{}
	if !blockReadBacksCounted.CompareAndSwap(nil, count) {
		t.Fatal("another test is counting block read-backs")
	}
	testcleanup.Add(t, func() { blockReadBacksCounted.Store(nil) })
	return count
}

// A batch of replaces in one large block reads that block back once for each replace and once for
// the block it started from, since each replace starts from the very block the one before it left
// and the batch shares one read-back of each, and it renders the document once: the read-back it
// answers with is cut from the rendering it stores. A conditional batch runs its operations a
// second time to resolve the blocks its precondition must name, and judges nothing in that run, so
// it costs the same.
func TestReplacesInOneBlockReadItBackOnceEachAndRenderTheDocumentOnce(t *testing.T) {
	// Not parallel: it installs process-wide render and block read-back counters.
	const replaces = 4
	words := make([]string, 2000)
	for index := range words {
		words[index] = fmt.Sprintf("w%04d", index)
	}
	large := strings.Join(words, " ") + "."
	ops := make([]model.EditOp, replaces)
	for index := range ops {
		word := words[100*(index+1)]
		ops[index] = model.EditOp{Op: "replace", Find: word, With: "v" + word[1:]}
	}
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%v", conditional), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Intro.\n\n"+large+"\n")
			settleCurrentGeneration(t, service, artifactID)
			// The edit before the measured one leaves the room's replica holding the state it
			// wrote, so the measured edit meets a warm room, as an edit of a document someone
			// reads does.
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Intro.", With: "Intro, warmed."}}, editingSession, nil); err != nil {
				t.Fatal(err)
			}
			var precondition *model.EditPrecondition
			if conditional {
				block := liveTree(t, service, artifactID).Children[1]
				token, err := nodeToken(block)
				if err != nil {
					t.Fatal(err)
				}
				precondition = &model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: block.ID(), Token: token}}}
			}
			readBacks := countBlockReadBacks(t)
			renders := countRenders(t)
			outcome, err := joinedApplyOps(service, artifactID, ops, editingSession, precondition)
			rendered := renders()
			if err != nil || !outcome.Changed {
				t.Fatalf("apply replaces: outcome=%+v error=%v", outcome, err)
			}
			if got := readBacks.Load(); got > replaces+1 {
				t.Errorf("%d replaces read the block back %d times, want at most %d", replaces, got, replaces+1)
			}
			stored := documentText(t, service, artifactID)
			if len(rendered) != 1 || rendersOf(rendered, stored) != 1 {
				t.Errorf("rendered %d documents, %d the stored text, want only that one", len(rendered), rendersOf(rendered, stored))
			}
		})
	}
}
