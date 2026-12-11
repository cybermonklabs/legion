package docs

// What an agent edit touches (dispatch://INFRA-7453, section 9, edit_work_test.go): for each row
// of the tests that compare an answer with the base's, the same fixture and the same operations,
// with the assertion that row's text makes on the recorder - the blocks it read, the blocks it
// rendered, the whole reads and renders it made and the stored histories it loaded - as a row of
// its own, named `<test>/<row>`.
//
// This is a head-only test: the block-work recorder is the head's (section 4), so those
// assertions cannot be made at the base at all, and the tests that own these fixtures keep only
// the answer rows, which pass in both trees. The file compiles at the base and this test fails
// there naming the recorder it cannot find, reaching it by reflection through readBlockWork
// (edit_cost_helpers_test.go) and naming no head-only symbol.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An agent edit touches the blocks it changes and no other: each row is one row of one of the
// tests the plan lists, run again here for what it recorded.
func TestAgentEditsTouchOnlyTheirBlocks(t *testing.T) {
	t.Parallel()
	for _, row := range editWorkRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// editWorkRow is one row of one listed test: the document it edits, the operations it sends, the
// room it meets and what the row's text says the recorder must hold.
type editWorkRow struct {
	name string
	// room is the service and the document the row edits.
	room func(t *testing.T) (*Service, string)
	// ops is the batch, built from the document the service holds so it names that document's
	// own block ids.
	ops func(t *testing.T, service *Service, artifactID string) []model.EditOp
	// precondition is the token a conditional row sends.
	precondition bool
	// cold runs the edit with no room of the document resident.
	cold bool
	// refused says the row's batch is one the service refuses, so the run holds the recorder and
	// not the edit's answer.
	refused bool
	// eitherAnswer says the row's assertion is on the recorder whatever the service answered: a
	// guarded document is one some of the guarded rows' batches are refused on, as this tree's
	// own operations refuse them (TestAGuardedEditRendersWholeAndSaysSo holds each row to that
	// answer), and the work the attempt made is the row's subject either way.
	eitherAnswer bool
	// before is a committed edit the row makes before the one it reads the recorder for.
	before []model.EditOp
	// across says the row's assertion is over its `before` edit and its own edit together: the
	// recorder starts afresh at each edit (startBlockWork), so a row whose subject is what two
	// edits did between them - one whole render of a stored version across both, and none at
	// the second - reads the recorder after each and sums the two (blockWork.plus).
	across bool
	// rereads says the row's subject is the re-read of a stored version, so its fixture keeps
	// the renderer stamp it was built with. Every other row's latest version is stamped with
	// this build's renderer version before the edit it measures: the version createDocument
	// wrote stamps none, and the first edit after a version no renderer version stamped - or
	// another build's - reads and renders that version whole (the plan's section 6, the cause
	// `other renderer`), which is work of the re-read and not of the edit the row is about.
	rereads bool
	// between runs between the row's first operation, committed on its own, and the rest.
	between func(t *testing.T, service *Service, artifactID string)
	// after runs after the row's edit and before the recorder is read.
	after func(t *testing.T, service *Service, artifactID string)
	// check is the row's own assertion on what the recorder counted.
	check func(t *testing.T, service *Service, artifactID string, work blockWork)
}

// run builds the row's document, runs its batch and makes the row's assertion on the recorder.
func (row editWorkRow) run(t *testing.T) {
	t.Helper()
	service, artifactID := row.room(t)
	if !row.rereads {
		// These helpers seed the live history over createDocument's placeholder version 1.
		// Make that initial version describe the seed, then index it before measuring an edit.
		// Otherwise refs.textSince reconstructs the unindexed placeholder with a whole render.
		if latestVersionNumber(t, service, artifactID) == 1 {
			markdown := editCostText(t, service, artifactID)
			if markdown != versionMarkdown(t, service.store, artifactID, 1) {
				if _, err := service.store.Pool.Exec(context.Background(),
					`update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`, artifactID, markdown); err != nil {
					t.Fatalf("record the seed's version 1: %v", err)
				}
				for range 4 {
					if tick := reconcileBlockIndex(t, service, ""); tick.Documents == 0 {
						break
					}
				}
			}
		}
		stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	}
	ops := row.ops(t, service, artifactID)
	if row.between != nil && len(ops) > 1 {
		if _, err := editCostApply(service, artifactID, ops[:1], nil); err != nil {
			t.Fatalf("the row's first operation answered %v, want it taken", err)
		}
		row.between(t, service, artifactID)
		ops = ops[1:]
	}
	var before blockWork
	if len(row.before) > 0 {
		if _, err := editCostApply(service, artifactID, row.before, nil); err != nil {
			t.Fatalf("the edit before the row's own answered %v, want it taken", err)
		}
		if row.across {
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatalf("this tree's document service records no block work: the recorder is the head's (dispatch://INFRA-7453, section 4)")
			}
			before = work
		}
	}
	if row.cold {
		closeDocumentRoom(t, service, artifactID)
	}
	var precondition *model.EditPrecondition
	if row.precondition {
		precondition = &model.EditPrecondition{Document: documentToken(t, service, artifactID)}
		if row.cold {
			closeDocumentRoom(t, service, artifactID)
		}
	}
	outcome, err := editCostApply(service, artifactID, ops, precondition)
	if err != nil && !row.refused && !row.eitherAnswer {
		t.Fatalf("the row's edit answered %v, want it taken", err)
	}
	if err == nil && row.refused {
		t.Fatal("the row's edit was taken, and the row is one the service refuses")
	}
	t.Logf("the row's edit answered changed=%t applied=%d unchanged=%d", outcome.Changed, outcome.Applied, outcome.Unchanged)
	if row.after != nil {
		row.after(t, service, artifactID)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatalf("this tree's document service records no block work: the recorder is the head's, and this test runs there (dispatch://INFRA-7453, section 4)")
	}
	row.check(t, service, artifactID, before.plus(work))
}

// editWorkNoWhole fails for every whole read or whole render the edit made, the cold load's own
// excepted: a cold write's load is one row of its own, its read of the document it decoded and
// its render of that same document together, which every cold row holds and no warm one does.
func editWorkNoWhole(t *testing.T, what string, work blockWork) {
	t.Helper()
	load := false
	for _, whole := range work.Whole {
		if whole.Cause == "load" && !load {
			load = true
			continue
		}
		t.Errorf("%s read or rendered the document whole at %s (cause %q), want neither", what, whole.Site, whole.Cause)
	}
}

// editWorkOnlyBlocks fails unless counts holds the named blocks alone, each once.
func editWorkOnlyBlocks(t *testing.T, what string, counts map[string]int, blocks ...string) {
	t.Helper()
	wanted := map[string]bool{}
	for _, block := range blocks {
		wanted[block] = true
		if counts[block] != 1 {
			t.Errorf("%s holds %s %d times, want once (%v)", what, block, counts[block], counts)
		}
	}
	for block, count := range counts {
		if !wanted[block] {
			t.Errorf("%s holds the untouched block %s %d times, want none (%v)", what, block, count, counts)
		}
	}
}

// editWorkRenderedBlocks is the blocks the edit rendered, by id, counting the renders of each.
func editWorkRenderedBlocks(work blockWork) map[string]int {
	rendered := map[string]int{}
	for _, render := range work.Rendered {
		rendered[render.Block]++
	}
	return rendered
}

// editWorkBlockHolding is the id of the innermost block of the document whose rendering holds
// phrase, read from the document the service holds (editIndexBlockID, index_test.go): a parse of
// the document's markdown would name ids that parse minted, not the document's.
func editWorkBlockHolding(t *testing.T, service *Service, artifactID, phrase string) string {
	t.Helper()
	return editIndexBlockID(t, service, artifactID, phrase)
}

// editWorkRoom is the room a row edits: a service holding markdown, settling nothing on a timer.
func editWorkRoom(markdown string) func(t *testing.T) (*Service, string) {
	return func(t *testing.T) (*Service, string) {
		t.Helper()
		return editCostRoom(t, markdown)
	}
}

// editWorkReplace is the one-operation batch most rows send.
func editWorkReplace(find, with string) func(*testing.T, *Service, string) []model.EditOp {
	return func(*testing.T, *Service, string) []model.EditOp {
		return []model.EditOp{{Op: "replace", Find: find, With: with}}
	}
}

// editWorkRows is every row this test makes: each one row of one of the tests the plan lists,
// named `<test>/<row>`.
func editWorkRows() []editWorkRow {
	rows := editWorkGuardedRows()
	rows = append(rows, editWorkTouchedBlockRows()...)
	rows = append(rows, editWorkOccurrenceRows()...)
	rows = append(rows, editWorkIndexRows()...)
	rows = append(rows, editWorkColdLoadRows()...)
	rows = append(rows, editWorkMoreRows()...)
	return rows
}

// editWorkGuardedRows are the rows of TestAGuardedEditRendersWholeAndSaysSo: each guarded case
// renders the document whole and records the cause it took the whole path for.
func editWorkGuardedRows() []editWorkRow {
	var rows []editWorkRow
	for _, guarded := range editCostGuardedRows() {
		guarded := guarded
		rows = append(rows, editWorkRow{
			name: "TestAGuardedEditRendersWholeAndSaysSo/" + guarded.name,
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				service, artifactID, _ := guarded.room(t)
				return service, artifactID
			},
			ops: func(*testing.T, *Service, string) []model.EditOp { return guarded.ops },
			// A guarded document is one some of these cases refuse outright; the row holds the
			// recorder either way, which is what it is here for.
			eitherAnswer: true,
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				if guarded.splices {
					// Text written as it stands that reads back at its place takes the splice
					// (the narrowed seventh case): no whole read or render.
					editWorkNoWhole(t, "the edit beside "+guarded.name, work)
					return
				}
				if len(work.Whole) == 0 {
					t.Errorf("the guarded edit of %s recorded no whole read or render, and a guarded document is read and rendered whole", guarded.name)
					return
				}
				named := false
				for _, whole := range work.Whole {
					if whole.Cause == "" {
						t.Errorf("the guarded edit of %s recorded a whole %s with no cause, and a guarded edit says why it took the whole path", guarded.name, whole.Site)
					}
					named = named || whole.Cause == guarded.cause
				}
				if guarded.cause != "" && !named {
					t.Errorf("the guarded edit of %s recorded %+v, want a whole render with the cause %q", guarded.name, work.Whole, guarded.cause)
				}
			},
		})
	}
	return rows
}

// editWorkTouchedBlockRows are the rows whose text says the edit touched its own blocks alone:
// the conditional table edit, the mixed conditional batch, the growth weigh, the stored ask
// attribute, the list-item selector and the move in place.
func editWorkTouchedBlockRows() []editWorkRow {
	const table = "Alpha paragraph stands before the table.\n\n" +
		"| Column | Value |\n| --- | --- |\n| row | cell |\n\n" +
		"Bravo paragraph stands after it.\n"
	const list = "1. deploy\n\nAn untouched paragraph stands beside the list.\n"
	const growth = "Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"
	// The id of the list block the list-item selector's row reads, taken while the list stands:
	// its row's ops name it, and its check, which runs on the document the edit left, holds it.
	var listBlock string
	return []editWorkRow{
		{
			name:         "TestAConditionalTableEditReadsOnlyItsTable/the table's cell replaced",
			room:         editWorkRoom(table),
			precondition: true,
			ops:          editWorkReplace("cell", "value"),
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				// The edit rewrote the cell, so the table is named by a phrase it left as it
				// was: a block is read from the document the service holds now.
				editWorkOnlyBlocks(t, "the conditional table edit's read", work.Read, editWorkBlockHolding(t, service, artifactID, "| Column |"))
				editWorkNoWhole(t, "the conditional table edit", work)
			},
		},
		{
			name:         "TestAMixedConditionalBatchGivesTheBasesFirstError/the batch the first operation refuses",
			room:         editWorkRoom(table),
			precondition: true,
			refused:      true,
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "a phrase the document does not hold", With: "anything"},
					{Op: "replace", Find: "cell", With: "value"},
				}
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				// The first operation's find matches nothing, and a miss names the document's
				// nearest blocks from a whole read of it (wholeCauseLocatorMiss): that read is
				// the batch's own work, and the refused batch makes no other.
				for _, whole := range work.Whole {
					if whole.Cause == "locator miss" {
						continue
					}
					t.Errorf("the refused mixed batch read or rendered the document whole at %s (cause %q), want the locator's miss alone", whole.Site, whole.Cause)
				}
			},
		},
		{
			name: "TestTheGrowthWeighAnswersFromTheLayout/a paragraph that grows",
			room: editWorkRoom(growth),
			ops:  editWorkReplace("Alpha paragraph holds", "Alpha paragraph now holds rather more of"),
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the growth weigh's edit", work)
				editWorkOnlyBlocks(t, "the growth weigh's read", work.Read, editWorkBlockHolding(t, service, artifactID, "Alpha paragraph"))
			},
		},
		{
			name: "TestAStoredAskAttributeIsStrippedBySplice/the paragraph beside the ask",
			room: editWorkRoom(editCostAskDocument),
			ops:  editWorkReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the edit beside the ask", work)
				editWorkOnlyBlocks(t, "the edit beside the ask's render", editWorkRenderedBlocks(work), editWorkBlockHolding(t, service, artifactID, "Alpha paragraph"))
			},
		},
		{
			name: "TestAListItemSelectorEditsWithoutAWholeRead/the item selected by its marker",
			room: editWorkRoom(list),
			ops: func(t *testing.T, service *Service, artifactID string) []model.EditOp {
				t.Helper()
				// The item's replacement leaves plain text where the list stood, which is a
				// block of the document's own: the list the edit reads is named before it.
				listBlock = editWorkBlockHolding(t, service, artifactID, "1. deploy")
				return []model.EditOp{{Op: "replace", Find: "5. deploy", With: "ship"}}
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the list-item selector's edit", work)
				editWorkOnlyBlocks(t, "the list-item selector's read", work.Read, listBlock)
			},
		},
		{
			name: "TestAMoveInPlaceIsNamedWithoutReadingUntouchedBlocks/the block moved where it stands",
			room: editWorkRoom("Alpha paragraph.\n\nBravo paragraph.\n\nCharlie paragraph.\n"),
			ops: func(t *testing.T, service *Service, artifactID string) []model.EditOp {
				t.Helper()
				return []model.EditOp{{
					Op:    "move",
					Block: editWorkBlockHolding(t, service, artifactID, "Bravo paragraph"),
					After: "Alpha paragraph.",
				}}
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the move in place", work)
				// The move names where it goes by a quote, so the block holding that quote is
				// read beside the block it moves; the third paragraph is neither.
				editWorkOnlyBlocks(t, "the move in place's read", work.Read,
					editWorkBlockHolding(t, service, artifactID, "Bravo paragraph"),
					editWorkBlockHolding(t, service, artifactID, "Alpha paragraph"))
			},
		},
	}
}

// editWorkOccurrenceRows are the read rows of TestARepeatedPhraseReadsOnlyTheChosenOccurrence
// (the architect's decision, dispatch://INFRA-7453/comment/a80a4003-c3a2-4b48-bfca-3d9d61ff7075):
// that test keeps its answer rows and its allocation row, and the blocks each of its edits read
// are rows here.
func editWorkOccurrenceRows() []editWorkRow {
	second := 1
	first := 0
	return []editWorkRow{
		{
			// Two matching headings, the second chosen, with a browser edit of the unselected
			// first heading before the operation that selects the second.
			name: "TestARepeatedPhraseReadsOnlyTheChosenOccurrence/the second of two matching headings",
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				service, artifactID := editCostRoom(t, "## Plan\n\nAlpha paragraph.\n\n## Plan\n\nBravo paragraph.\n")
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Children[0].Text = "Alpha paragraph the browser rewrote."
					return tree
				})
				return service, artifactID
			},
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "insert", After: "heading:Plan", Occurrence: &second, Markdown: "A paragraph after the second heading.\n"}}
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the edit selecting the second heading", work)
				headings := editWorkHeadingIDs(t, service, artifactID, "Plan")
				if len(headings) < 2 {
					t.Fatalf("the document holds %d headings named Plan, want two", len(headings))
				}
				if work.Read[headings[0]] != 0 {
					t.Errorf("the edit read the unselected first heading %d times, want none (%v)", work.Read[headings[0]], work.Read)
				}
				if work.Read[headings[1]] == 0 {
					t.Errorf("the edit read the chosen second heading no times, want it read (%v)", work.Read)
				}
			},
		},
		{
			// A document whose every paragraph holds the phrase, with a replace at one
			// occurrence: the read holds the chosen paragraph alone.
			name: "TestARepeatedPhraseReadsOnlyTheChosenOccurrence/the chosen occurrence of a repeated phrase",
			room: editWorkRoom(editWorkRepeatedPhrase(6)),
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{{Op: "replace", Find: "the repeated phrase", With: "the chosen phrase", Occurrence: &second}}
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the occurrence replace", work)
				editWorkOnlyBlocks(t, "the occurrence replace's read", work.Read, editWorkBlockHolding(t, service, artifactID, "the chosen phrase"))
			},
		},
		{
			// A batch of two replaces of `X` at occurrence 0 on two paragraphs that each hold
			// `X`: the first edits the first paragraph and the second the second, each block read
			// once.
			name: "TestARepeatedPhraseReadsOnlyTheChosenOccurrence/two replaces at occurrence 0",
			room: editWorkRoom("Alpha paragraph holds X here.\n\nBravo paragraph holds X too.\n"),
			ops: func(*testing.T, *Service, string) []model.EditOp {
				return []model.EditOp{
					{Op: "replace", Find: "X", With: "Y", Occurrence: &first},
					{Op: "replace", Find: "X", With: "Z", Occurrence: &first},
				}
			},
			check: func(t *testing.T, service *Service, artifactID string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the two replaces at occurrence 0", work)
				editWorkOnlyBlocks(t, "the two replaces' read", work.Read,
					editWorkBlockHolding(t, service, artifactID, "Alpha paragraph"),
					editWorkBlockHolding(t, service, artifactID, "Bravo paragraph"))
			},
		},
	}
}

// editWorkRepeatedPhrase is a document of paragraphs each holding one phrase.
func editWorkRepeatedPhrase(paragraphs int) string {
	var markdown strings.Builder
	for paragraph := range paragraphs {
		fmt.Fprintf(&markdown, "Paragraph %d holds the repeated phrase and nothing else.\n\n", paragraph)
	}
	return markdown.String()
}

// editWorkHeadingIDs is the id of each top-level heading of the document whose text is title, in
// document order, read from the document the service holds.
func editWorkHeadingIDs(t *testing.T, service *Service, artifactID, title string) []string {
	t.Helper()
	markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document: %v", err)
	}
	var ids []string
	for _, block := range blocks {
		text := strings.TrimSpace(markdown[block.From:min(block.To, len(markdown))])
		if !strings.HasPrefix(text, "#") || !strings.HasSuffix(text, " "+title) {
			continue
		}
		ids = append(ids, block.ID)
	}
	return ids
}

// editWorkIndexRows are the rows of TestAnEditsIndexWritesWhatTheWholeIndexWrites (index_test.go)
// that name one edit: in each of them the edit's index records no whole render of the document.
// A row that drives its writes itself (editIndexRow.custom) and names no ops has no one edit to
// replay here; its index is held to the whole index by its own test.
func editWorkIndexRows() []editWorkRow {
	var rows []editWorkRow
	for _, indexed := range editIndexRows() {
		indexed := indexed
		if indexed.ops == nil {
			continue
		}
		rows = append(rows, editWorkRow{
			name: "TestAnEditsIndexWritesWhatTheWholeIndexWrites/" + indexed.name,
			cold: indexed.cold,
			room: func(t *testing.T) (*Service, string) {
				t.Helper()
				f := newEditIndexFixture(t)
				artifactID := f.document(t, indexed.markdown)
				if indexed.before != nil {
					indexed.before(t, f, artifactID)
				}
				return f.service, artifactID
			},
			ops: func(t *testing.T, service *Service, artifactID string) []model.EditOp {
				t.Helper()
				return indexed.ops(t, &editIndexFixture{database: serviceStore(service), service: service}, artifactID)
			},
			check: func(t *testing.T, _ *Service, _ string, work blockWork) {
				t.Helper()
				editWorkNoWhole(t, "the indexed edit", work)
				for _, render := range work.Rendered {
					if render.Tag != "" && render.Tag != "index" {
						t.Errorf("the indexed edit rendered %s tagged %q, want the index's tag or none", render.Block, render.Tag)
					}
				}
			},
		})
	}
	return rows
}

// serviceStore is the store a service writes to, for a row that holds the service and needs the
// database beside it.
func serviceStore(service *Service) *store.Store { return service.store }

// editWorkColdLoadRows is the row of TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn
// that this file can build on its own: a cold edit with no other append makes one load in all.
func editWorkColdLoadRows() []editWorkRow {
	return []editWorkRow{{
		name: "TestAColdWritesLossVerdictLoadsNothingWhenTheHeadIsItsOwn/a cold edit with no other append",
		room: editWorkRoom("Alpha paragraph holds the words the edit rewrites.\n\nBravo paragraph stands untouched beside it.\n"),
		cold: true,
		ops:  editWorkReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		check: func(t *testing.T, _ *Service, _ string, work blockWork) {
			t.Helper()
			if len(work.Loaded) != 1 {
				t.Errorf("the cold edit decoded %d stored histories (%v), want the one load a cold write makes", len(work.Loaded), work.Loaded)
			}
			editWorkNoWhole(t, "the cold edit", work)
		},
	}}
}
