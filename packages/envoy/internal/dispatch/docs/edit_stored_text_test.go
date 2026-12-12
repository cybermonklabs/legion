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
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// misreadSpelled writes a strong x between an emphasised opening bracket and a y under both
// emphasis and strong. Its character reference lets the fused delimiter run close and open.
const misreadSpelled = "*(***&#120;*y***"

var misreadReplace = model.EditOp{Op: "replace", Find: "Before.", With: misreadSpelled}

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

// The exact stored text is judged on both edit paths. Deleting the lead before inline HTML
// leaves refused block HTML, and emptying a task item loses its checkbox on read-back. Neither
// refusal changes the live document or its stored version.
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
				if _, err := pmdoc.ParseForWrite(before, nil); err != nil {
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

// The pmdoc default logger reports refusals, not attempted judgements. An accepted edit beside
// old block HTML emits no refusal warning; direct and recursive refusals emit exactly one.
func TestStoredTextRefusalWarningsMatchTheEditVerdict(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger with logtest.SetDefault.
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

// A browser-set spread on an untouched item is excused, without logging the item's text. The edit
// settles the spread of only the lists and list items it changed (pmdoc.SettleDerived), so the
// untouched item keeps the spread the browser gave it, which its markdown does not carry.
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

// The formula's list-shaped source makes an input-grammar read misalign the following table.
// Its old cell-alignment mismatch must still be excused, while a newly emptied task is refused.
// Replacing a plain block with another held display formula also reads that block back alone.
func TestAnEditBesideExistingMathUsesBothStoredReadGrammars(t *testing.T) {
	// Not parallel: seedHoldingMath temporarily enables process-wide staged creation.
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%t", conditional), func(t *testing.T) {
			const markdown = "$$\n- y\n$$\n\n| h |\n| :- |\n| old |\n| kept |\n\n- [ ] Done\n\nPay $y$ now.\n\nBody.\n"
			service, artifactID := seedHoldingMath(t, markdown)
			snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				cell := tree.Children[1].Children[2].Children[0]
				attrs := cell.Attrs.Core.(pmdoc.TableCellAttrs)
				attrs.Alignment = pmdoc.Some("center")
				cell.Attrs.Core = attrs
				return tree
			})
			precondition := func() *model.EditPrecondition {
				if conditional {
					return liveDocumentToken(t, service, artifactID)
				}
				return nil
			}
			before, storedBefore := documentText(t, service, artifactID), latestVersionMarkdown(t, service, artifactID)
			_, err := joinedApplyOps(service, artifactID,
				[]model.EditOp{{Op: "replace", Find: "Done", With: ""}}, editingSession, precondition())
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "with" ||
				!strings.Contains(err.Error(), "a task item reads back as a plain list item") {
				t.Fatalf("the new misread returned %v, want the emptied task refused", err)
			}
			if now := documentText(t, service, artifactID); now != before {
				t.Fatalf("the refused edit changed the document from %q to %q", before, now)
			}
			if now := latestVersionMarkdown(t, service, artifactID); now != storedBefore {
				t.Fatalf("the refused edit changed stored bytes from %q to %q", storedBefore, now)
			}
			outcome, err := joinedApplyOps(service, artifactID,
				[]model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}, editingSession, precondition())
			if err != nil || !outcome.Changed {
				t.Fatalf("the edit beside existing math and the old misread returned %+v, %v, want it stored", outcome, err)
			}
			want := strings.Replace(before, "Body.", "Changed.", 1)
			if now := documentText(t, service, artifactID); now != want {
				t.Fatalf("the accepted edit wrote %q, want %q", now, want)
			}
			cell := liveTree(t, service, artifactID).Children[1].Children[2].Children[0]
			if alignment := cell.Attrs.Core.(pmdoc.TableCellAttrs).Alignment.Value(); alignment != "center" {
				t.Fatalf("the untouched cell's alignment became %q, want its old center alignment", alignment)
			}
			// The document holds math_block already. This writes no new element kind, but
			// checks the new block's own read-back on the non-creating build.
			outcome, err = joinedApplyOps(service, artifactID,
				[]model.EditOp{{Op: "replace", Find: "Changed.", With: "$$\nz\n$$"}}, editingSession, precondition())
			if err != nil || !outcome.Changed {
				t.Fatalf("replacing the plain paragraph with a held display formula returned %+v, %v", outcome, err)
			}
			want = strings.Replace(want, "Changed.", "$$\nz\n$$", 1)
			if now := documentText(t, service, artifactID); now != want {
				t.Fatalf("the formula replacement wrote %q, want %q", now, want)
			}
			snapshotAndCommitVersion(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
			if now := latestVersionMarkdown(t, service, artifactID); now != want {
				t.Fatalf("the successful edits stored %q, want %q", now, want)
			}
		})
	}
}

// A text the parser refuses still tells which of its blocks already read back otherwise: the old
// differences outside its refused blocks are read with those blocks set aside. So deleting an old
// block-HTML paragraph, the only refused block or one of two, beside an item whose spread a
// browser set is stored on both edit paths, though the spread still reads back otherwise.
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
				if _, err := pmdoc.ParseForWrite(before, nil); err == nil {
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

// A verdict can excuse an old spread and refuse a new mismatch in the same batch. None of
// its excused blocks is logged when the stored-text check refuses that batch.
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

// browserSpreadsSecondItem writes a derived spread the tight list's markdown cannot carry.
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
			// The edit before the measured one leaves the room's rendering state holding the state
			// it wrote, so the measured edit meets a warm room, as an edit of a document someone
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
