package docs

// The work the replay's block replacements record: the replay's own rows assert the version,
// the token and the
// read-back, which both trees answer alike; this file asserts what the head's recorder counted
// for those same edits, which is the head's alone.
//
// This is a head-only test: the block-work recorder is the head's (section 4), so the file
// compiles at the base and the test fails there naming the recorder it cannot find, reaching it
// by reflection through readBlockWork (edit_cost_helpers_test.go) and naming no head-only
// symbol.

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A block replacement records no whole render and no whole read of the document the edit met:
// the replay's loose-list replacement, and a list replacement beside a tree whose rendering reads
// back otherwise (TestParseForWriteRefusesADocumentItsRenderingReadsBackOtherwise) and beside
// blocks that parse back as written, each run warm and cold. A cold edit's own load is the one
// load the rows allow.
func TestAgentEditsRecordNoWholeWork(t *testing.T) {
	t.Parallel()
	for _, row := range replayWorkRows() {
		for _, cold := range []bool{false, true} {
			name := row.name + "/warm"
			if cold {
				name = row.name + "/cold"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				row.run(t, cold)
			})
		}
	}
}

// replayWorkRow is one of the replay's block replacements, read here for the work it recorded.
type replayWorkRow struct {
	name     string
	markdown string
	// parsed seeds through pmdoc.Parse + editCostTreeRoom rather than the write-path create, for a
	// document whose rendering does not read back as written.
	parsed bool
	// ops is the replacement, built from the document the service holds so it names that
	// document's own block ids.
	ops func(t *testing.T, service *Service, artifactID string) []model.EditOp
}

// run makes the row's document, runs its replacement warm or cold, and holds the recorder to
// what the row says: no whole render and no whole read by the edit, and, for the cold row, the
// one load a cold write makes.
func (row replayWorkRow) run(t *testing.T, cold bool) {
	t.Helper()
	var service *Service
	var artifactID string
	if row.parsed {
		tree, err := pmdoc.Parse(row.markdown)
		if err != nil {
			t.Fatalf("parse %s: %v", row.name, err)
		}
		service, artifactID = editCostTreeRoom(t, tree)
		indexSeededVersion(t, service, artifactID)
		stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
	} else {
		service, artifactID = editCostCreatedRoom(t, row.markdown)
	}
	ops := row.ops(t, service, artifactID)
	if cold {
		closeDocumentRoom(t, service, artifactID)
	} else if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the warm document: %v", err)
	}
	requireIndexedEditSeed(t, service, artifactID)
	if _, err := editCostApply(service, artifactID, ops, nil); err != nil {
		t.Fatalf("the block replacement of %s: %v", row.name, err)
	}
	stored := documentText(t, service, artifactID)
	if !strings.Contains(stored, "- three") || !strings.Contains(stored, "- four") || strings.Contains(stored, "- one") {
		t.Errorf("stored text after %s did not hold the replaced list:\n%s", row.name, stored)
	}
	work, held := readBlockWork(t, service)
	if !held {
		t.Fatalf("this tree's document service records no block work: the recorder is the head's, and this test runs there")
	}
	t.Logf("the block replacement of %s: whole=%+v loaded=%+v", row.name, work.Whole, work.Loaded)
	wantWhole := 0
	if cold {
		wantWhole = 1
	}
	if len(work.Whole) != wantWhole {
		t.Errorf("the block replacement of %s recorded %d whole entries (%+v), want %d",
			row.name, len(work.Whole), work.Whole, wantWhole)
	}
	for _, whole := range work.Whole {
		if !cold || whole.Site != "cold load" || whole.Cause != "load" {
			t.Errorf("the block replacement of %s read or rendered the document whole at %s (cause %q), want only the cold load on a cold edit", row.name, whole.Site, whole.Cause)
		}
	}
	loads := len(work.Loaded)
	switch {
	case cold && loads != 1:
		t.Errorf("the cold block replacement of %s decoded %d stored histories (%v), want the cold load alone", row.name, loads, work.Loaded)
	case cold && loads == 1 && work.Loaded[0].Tag != "cold load":
		t.Errorf("the cold block replacement of %s loaded %+v, want the cold load alone", row.name, work.Loaded)
	case !cold && loads != 0:
		t.Errorf("the warm block replacement of %s decoded %d stored histories (%v), want none", row.name, loads, work.Loaded)
	}
}

// replayWorkRows are the replay's block replacements: the loose list beside untouched blocks, and
// a list replacement beside a tree whose rendering reads back otherwise
// (TestParseForWriteRefusesADocumentItsRenderingReadsBackOtherwise) and beside blocks that parse.
func replayWorkRows() []replayWorkRow {
	const looseList = "Intro paragraph.\n\n- one\n\n- two\n\nOutro paragraph.\n"
	replaceSecondBlock := func(t *testing.T, service *Service, artifactID string) []model.EditOp {
		t.Helper()
		ids := editIndexTopLevelIDs(t, service, artifactID)
		if len(ids) < 3 {
			t.Fatalf("the row's document holds %d top-level blocks, want the replaced block between two others", len(ids))
		}
		return []model.EditOp{
			{Op: "insert", After: "block:" + ids[1], Markdown: "- three\n- four\n"},
			{Op: "delete", Block: ids[1]},
		}
	}
	return []replayWorkRow{
		{name: "a loose list replaced beside untouched blocks", markdown: looseList, ops: replaceSecondBlock},
		{
			name:     "a block replaced beside a tree that renders but does not parse back",
			markdown: "Intro paragraph.\n\n- one\n- two\n\n" + replayWorkUnparseableBlock(),
			parsed:   true,
			ops:      replaceSecondBlock,
		},
		{
			name:     "a block replaced beside blocks that parse",
			markdown: "Intro paragraph.\n\n- one\n- two\n\nOutro paragraph that parses back.\n",
			ops:      replaceSecondBlock,
		},
	}
}

// replayWorkUnparseableBlock is a block whose rendering does not read back as written
// (TestParseForWriteRefusesADocumentItsRenderingReadsBackOtherwise in pmdoc/readback_test.go).
func replayWorkUnparseableBlock() string {
	return "> [^n]: -\n> -\n"
}
