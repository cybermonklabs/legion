package docs

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/logtest"
)

const misreadSpelled = "*(***&#120;*y***"

var misreadReplace = model.EditOp{Op: "replace", Find: "Before.", With: misreadSpelled}

func TestAnEditOfARunTheWriterOnceMisspelledIsStoredAsAnUploadOfItIs(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Before.\n")
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{misreadReplace}, editingSession, nil); err != nil {
		t.Fatalf("the edit was refused: %v", err)
	}
	stored := documentText(t, service, artifactID)
	if _, _, _, err := pmdoc.ParseWritten(stored, nil); err != nil {
		t.Fatalf("an upload of the stored text %q is refused: %v", stored, err)
	}
	if !strings.Contains(stored, misreadSpelled) {
		t.Errorf("stored %q, want the spelling %q", stored, misreadSpelled)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnEditWhoseTextWouldReadBackOtherwiseIsRefusedAsAnUploadOfItIs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, field, reason string
		op                            model.EditOp
	}{
		{"block HTML", "Intro.\n\nfoo <div>x</div> bar\n", "find", "cannot be read back", model.EditOp{Op: "delete", Find: "foo "}},
		{"emptied task", "- [ ] Done\n\nBody.\n", "with", "a task item reads back as a plain list item", model.EditOp{Op: "replace", Find: "Done", With: ""}},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, test.markdown)
				before := documentText(t, service, artifactID)
				if _, _, _, err := pmdoc.ParseWritten(before, nil); err != nil {
					t.Fatalf("the initial text %q is refused as an upload: %v", before, err)
				}
				storedBefore := latestVersionMarkdown(t, service, artifactID)
				var precondition *model.EditPrecondition
				if conditional {
					precondition = liveDocumentToken(t, service, artifactID)
				}
				_, err := joinedApplyOps(service, artifactID, []model.EditOp{test.op}, editingSession, precondition)
				var invalid *ErrInvalidOp
				if !errors.As(err, &invalid) || invalid.Field != test.field || !strings.HasPrefix(err.Error(), "operation 0: ") || !strings.Contains(err.Error(), test.reason) {
					t.Fatalf("the edit returned %v, want operation 0's %s refused with %q", err, test.field, test.reason)
				}
				if after := documentText(t, service, artifactID); after != before {
					t.Fatalf("the refused edit left %q, want %q", after, before)
				}
				if stored := latestVersionMarkdown(t, service, artifactID); stored != storedBefore {
					t.Fatalf("the refused edit stored a version %q, want the version before it, %q", stored, storedBefore)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the process-wide default logger with logtest.SetDefault.
func TestStoredTextRefusalWarningsMatchTheEditVerdict(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		op           model.EditOp
		damaged      bool
		warnings     int
	}{
		{"accepted beside old HTML", "", model.EditOp{Op: "replace", Find: "Body.", With: "Changed."}, true, 0},
		{"direct refusal", "cannot be read back", model.EditOp{Op: "delete", Find: "foo "}, false, 1},
		{"recursive refusal", "a task item reads back as a plain list item", model.EditOp{Op: "replace", Find: "Done", With: ""}, true, 1},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				_, serviceLogger := testLogger(slog.LevelWarn)
				service, artifactID := newTestServiceTo(t, serviceLogger)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "Intro.\n\nfoo <div>x</div> bar\n\nBody.\n\n- [ ] Done\n")
				if test.damaged {
					editLiveTree(t, service, artifactID, deleteRun("foo "))
				}
				before := documentText(t, service, artifactID)
				var precondition *model.EditPrecondition
				if conditional {
					precondition = liveDocumentToken(t, service, artifactID)
				}
				defaults, logger := testLogger(slog.LevelWarn)
				logtest.SetDefault(t, logger.Handler())
				outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{test.op}, editingSession, precondition)
				if test.warnings == 0 {
					if err != nil || !outcome.Changed {
						t.Fatalf("the accepted edit returned outcome=%+v error=%v", outcome, err)
					}
					if got := documentText(t, service, artifactID); got != strings.Replace(before, "Body.", "Changed.", 1) {
						t.Fatalf("the accepted edit stored %q, want only Body. changed", got)
					}
				} else {
					var invalid *ErrInvalidOp
					if !errors.As(err, &invalid) || !strings.Contains(err.Error(), test.reason) {
						t.Fatalf("the refused edit returned %v, want INVALID_OP with %q", err, test.reason)
					}
					if got := documentText(t, service, artifactID); got != before {
						t.Fatalf("the refused edit left %q, want %q", got, before)
					}
				}
				lines := defaults.Lines("pmdoc: refused a write whose markdown")
				if got := strings.Count(lines, "\n"); got != test.warnings {
					t.Fatalf("the pmdoc logger emitted %d refusal warnings, want %d: %s", got, test.warnings, lines)
				}
			})
		}
	}
}

const excusedBlockMessage = "dispatch: the stored-text check excused a block that already read back otherwise before the write"

// If this test fails because it is brittle, delete it.
func TestAnEditBesideABlockThatAlreadyReadsBackOtherwiseIsStoredAndLogsTheBlock(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Body.\n- two\n")
	misread := browserSpreadsSecondItem(t, service, artifactID)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, editingSession, nil); err != nil {
		t.Fatalf("the edit beside the old misread was refused: %v", err)
	}
	lines := logs.Lines(excusedBlockMessage)
	want := fmt.Sprintf("room=%s block=%s difference=\"list_item spread\"", artifactID, misread)
	if strings.Count(lines, excusedBlockMessage) != 1 || !strings.Contains(lines, want) || strings.Contains(lines, "Body.") || strings.Contains(lines, "Changed.") || strings.Contains(lines, "two") {
		t.Fatalf("the stale block's warning = %q, want one text-free warning with %s", lines, want)
	}
	if got := documentText(t, service, artifactID); got != "- Changed.\n- two\n" {
		t.Fatalf("the stored edit = %q, want the changed first item and unchanged second item", got)
	}
	if spread := liveTree(t, service, artifactID).Children[0].Children[1].Attrs.Core.(pmdoc.ListItemAttrs).Spread; spread != pmdoc.Some(true) {
		t.Fatalf("the untouched sibling's spread = %v, want true", spread)
	}
}

func TestAnEditThatRemovesAnOldUnreadableBlockBesideAStaleSpreadIsStored(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		damage []func(*pmdoc.Node) *pmdoc.Node
	}{
		{"the only refused block", []func(*pmdoc.Node) *pmdoc.Node{deleteRun("foo ")}},
		{"one of two refused blocks", []func(*pmdoc.Node) *pmdoc.Node{deleteRun("foo "), deleteRun("qux ")}},
	} {
		for _, conditional := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/conditional=%v", test.name, conditional), func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, "- Body.\n- two\n\nfoo <div>x</div> bar\n\nqux <p>y</p> end\n")
				browserSpreadsSecondItem(t, service, artifactID)
				for _, damage := range test.damage {
					editLiveTree(t, service, artifactID, damage)
				}
				before := documentText(t, service, artifactID)
				if _, _, _, err := pmdoc.ParseWritten(before, nil); err == nil {
					t.Fatalf("the browser's text %q has no refused block", before)
				}
				tree := liveTree(t, service, artifactID)
				var precondition *model.EditPrecondition
				if conditional {
					token, err := nodeToken(tree)
					if err != nil {
						t.Fatal(err)
					}
					precondition = &model.EditPrecondition{Document: token}
				}
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: tree.Children[1].ID()}}, editingSession, precondition); err != nil {
					t.Fatalf("the delete of the old unreadable block returned %v, want it stored", err)
				}
				want := strings.Replace(before, "<div>x</div> bar\n\n", "", 1)
				if got := documentText(t, service, artifactID); want == before || got != want {
					t.Fatalf("the delete stored %q, want %q", got, want)
				}
			})
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusedEditLogsNoBlockItsCheckExcused(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelWarn)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Body.\n- two\n\nBetween.\n\n- [ ] Done\n")
	browserSpreadsSecondItem(t, service, artifactID)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, editingSession, nil); err != nil {
		t.Fatal(err)
	}
	before := logs.Lines(excusedBlockMessage)
	if strings.Count(before, excusedBlockMessage) != 1 {
		t.Fatalf("the accepted edit's excused-block log = %q, want one line", before)
	}
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Done", With: ""}}, editingSession, nil)
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "a task item reads back as a plain list item") {
		t.Fatalf("the emptied task returned %v, want its stored-text refusal", err)
	}
	if after := logs.Lines(excusedBlockMessage); after != before {
		t.Fatalf("a refused batch logged an excused block: before %q, after %q", before, after)
	}
}

// If this test fails because it is brittle, delete it.
func TestExcusedBlockWarningsStayWithinEightLines(t *testing.T) {
	t.Parallel()
	for _, count := range []int{0, 1, 8, 9, 32} {
		t.Run(fmt.Sprintf("blocks=%d", count), func(t *testing.T) {
			logs, logger := testLogger(slog.LevelWarn)
			service := &Service{logger: logger}
			excused := make([]pmdoc.StoredMisread, count)
			for index := range excused {
				excused[index] = pmdoc.StoredMisread{Block: fmt.Sprintf("block-%d", index), Kind: "list_item spread"}
			}
			service.logExcusedBlocks("room-for-log-test", excused)
			output := logs.String()
			if got, want := strings.Count(output, "\n"), min(count, 8); got != want {
				t.Fatalf("%d excused blocks logged %d lines, want %d: %s", count, got, want, output)
			}
			if count > 8 && !strings.Contains(output, fmt.Sprintf("room=room-for-log-test excused=%d logged=7", count)) {
				t.Fatalf("the bounded warning lacks the total and logged counts: %s", output)
			}
		})
	}
}

func browserSpreadsSecondItem(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	var id string
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := tree.Children[0].Children[1]
		id = item.ID()
		attrs := item.Attrs.Core.(pmdoc.ListItemAttrs)
		attrs.Spread = pmdoc.Some(true)
		item.Attrs.Core = attrs
		return tree
	})
	return id
}

func batchStart(t *testing.T, markdown string, paragraphsOfOneLineBreak int) pmdoc.ValidDocument {
	t.Helper()
	tree, err := parseInput(markdown + strings.Repeat("A paragraph that no operation names.\n\n", 20))
	if err != nil {
		t.Fatal(err)
	}
	for range paragraphsOfOneLineBreak {
		tree.Children = slices.Insert(tree.Children, 1, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "hardbreak"}}})
	}
	pmdoc.EnsureBlockIDs(tree)
	valid, err := pmdoc.ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	return valid
}

func batchReadByBlocks(t *testing.T, valid pmdoc.ValidDocument, ops []model.EditOp) (editBatch, error) {
	t.Helper()
	start := validatedBatchTree(valid)
	if start.rendered = renderingThatReadsBack(t, valid); start.rendered == nil || !start.rendered.Layout.Reading().Known() {
		t.Fatal("the document does not read back as itself")
	}
	return runBatch(start, ops, nil, blockReadBacks{}, notInTransaction)
}

func batchReadWhole(valid pmdoc.ValidDocument, ops []model.EditOp) (editBatch, error) {
	return runBatch(validatedBatchTree(valid), ops, nil, blockReadBacks{}, notInTransaction)
}

func settledText(t *testing.T, batch editBatch, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("the batch is refused: %v", err)
	}
	if batch, err = settleBatchTree(batch); err != nil {
		t.Fatal(err)
	}
	stored, err := pmdoc.ValidateDocument(batch.tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	rendered := renderingThatReadsBack(t, stored)
	if !rendered.Layout.Reading().Known() {
		t.Errorf("the stored text does not read back as the document:\n%s", rendered.Markdown)
	}
	return rendered.Markdown
}

func TestAnInsertIsJudgedByItsOwnBlocksBehindParagraphsOfOneLineBreakEach(t *testing.T) {
	t.Parallel()
	const misread = "| h |\n| --- |\n| `c`*__>__`a\\|b`* |"
	for _, test := range []struct {
		name, between, markdown string
		stored                  bool
	}{
		{"a block with content between them and the list", "Between.\n\n", "Added.", true},
		{"directly before the list", "", "Added.", false},
		{"a text that reads back otherwise", "Between.\n\n", misread, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			valid := batchStart(t, "Before.\n\n"+test.between+"- one\n- two\n\n", 9)
			insert := []model.EditOp{{Op: "insert", After: "one", Markdown: test.markdown}}

			batch, err := batchReadByBlocks(t, valid, insert)
			_, whole := batchReadWhole(valid, insert)

			if whole == nil || !strings.Contains(whole.Error(), pmdoc.ErrMisreadRendering.Error()) {
				t.Fatalf("the comparison of the whole document answers %v, want that the text reads back otherwise", whole)
			}
			if test.stored {
				settledText(t, batch, err)
			} else if fmt.Sprint(err) != fmt.Sprint(whole) {
				t.Fatalf("the insert answers %v, want the refusal of the whole comparison, %v", err, whole)
			}
		})
	}
}

func TestABatchSettlesTheSpacingOfAListByItsOwnBlocks(t *testing.T) {
	t.Parallel()
	moveOutAndBack := func(tree *pmdoc.Node) []model.EditOp {
		var lists []*pmdoc.Node
		for _, block := range tree.Children {
			if block.Type == "bullet_list" {
				lists = append(lists, block)
			}
		}
		moved := lists[0].Children[1].ID()
		return []model.EditOp{{Op: "move", Block: moved, After: "block:" + lists[1].Children[0].ID()}, {Op: "move", Block: moved, After: "block:" + lists[0].Children[0].ID()}}
	}
	const spaced = "Before.\n\nBetween.\n\n- a\n\n- b\n\nMid.\n\n- c\n- d\n\n"
	for _, test := range []struct {
		name, markdown           string
		paragraphsOfOneLineBreak int
		ops                      func(*pmdoc.Node) []model.EditOp
		want, byTheWholeText     string
	}{
		{"an item moved out of a list and back", spaced, 0, moveOutAndBack, "\n- a\n- b\n", "\n- a\n- b\n"},
		{"the same behind paragraphs of one line break each", spaced, 9, moveOutAndBack, "\n- a\n- b\n", "\n- a\n\n- b\n"},
		{"a paragraph added to an item after another item has lost one", "Before.\n\n- One.\n\n  Two.\n- Three.\n\n", 0, func(tree *pmdoc.Node) []model.EditOp {
			return []model.EditOp{{Op: "delete", Block: tree.Children[1].Children[0].Children[1].ID()}, {Op: "insert", After: "Three.", Markdown: "Added."}}
		}, "\n- One.\n\n- Three.\n\n  Added.\n", "\n- One.\n\n- Three.\n\n  Added.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			valid := batchStart(t, test.markdown, test.paragraphsOfOneLineBreak)
			ops := test.ops(valid.Node())

			byBlocks, err := batchReadByBlocks(t, valid, ops)
			whole, wholeErr := batchReadWhole(valid, ops)

			if got := settledText(t, byBlocks, err); !strings.Contains(got, test.want) {
				t.Errorf("the batch stores\n%s\nwant in it\n%s", got, test.want)
			}
			if got := settledText(t, whole, wholeErr); !strings.Contains(got, test.byTheWholeText) {
				t.Errorf("the batch that reads the whole document stores\n%s\nwant in it\n%s", got, test.byTheWholeText)
			}
		})
	}
}
