package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAMoveToTheStartLandsBesideABrowserKeystrokeInABlockItPasses: a browser types into the Alpha
// paragraph between a write's two operations, and the second operation moves the Delta paragraph
// to the start, past the paragraph the browser typed into. The move re-creates the moved block
// alone, so it touches no block the browser changed: the write commits, its version is the read
// point's state with the write's own updates, and the room holds both writers' edits.
func TestAMoveToTheStartLandsBesideABrowserKeystrokeInABlockItPasses(t *testing.T) {
	t.Parallel()
	const (
		check = "a move touches only the moved block"
		row   = "a move to the start past the block a browser typed into"
	)
	service, artifactID := readPointWarmService(t, readPointProse)
	state := readPointRoomState(t, service, artifactID)
	delta := readPointBlockHolding(t, service, artifactID, "Delta paragraph holds")

	var version int
	var updates [][]byte
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Charlie paragraph holds", "Charlie paragraph now holds")...); err != nil {
			return fmt.Errorf("the first operation: %w", err)
		}
		editAsPeer(t, service, artifactID, replaceRun("Alpha paragraph holds", "Alpha paragraph as the browser holds"))
		if err := readPointApply(ctx, service, artifactID, model.EditOp{Op: "move", Block: delta, Before: "start"}); err != nil {
			if errors.Is(err, errForkReleased) {
				failAsExpectedAtBase(t, check, row,
					"the move was released (%v): it re-created the blocks it passed, the one the browser typed into among them", err)
			}
			return fmt.Errorf("the move: %w", err)
		}
		updates = readPointWriteUpdates(t, ctx, artifactID)
		result, err := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if err != nil {
			return fmt.Errorf("the version: %w", err)
		}
		version = result.Version.Number
		return nil
	}); err != nil {
		t.Fatalf("the write beside the browser's keystroke: %v", err)
	}

	markdown, token := readPointRendering(t, readPointReplayOf(t, state, updates))
	readPointHoldsVersion(t, service, artifactID, version, markdown, token)
	if !strings.HasPrefix(markdown, "Delta paragraph holds") || strings.Contains(markdown, "as the browser holds") {
		t.Errorf("the write's version renders\n%s\nwant Delta first and nothing of the browser's keystroke", markdown)
	}
	live := documentText(t, service, artifactID)
	if !strings.HasPrefix(live, "Delta paragraph holds") {
		t.Errorf("the room renders\n%s\nwant the moved Delta paragraph first", live)
	}
	if !strings.Contains(live, "Charlie paragraph now holds") {
		t.Errorf("the room renders\n%s\nwant the write's Charlie edit in it", live)
	}
	if !strings.Contains(live, "Alpha paragraph as the browser holds") {
		failAsExpectedAtBase(t, check, row, "the room renders\n%s\nwant the browser's keystroke in it: both writers' edits land", live)
	}
}

// TestAOnePlaceMoveRecreatesTheMovedBlockAlone: a write moves the Bravo paragraph one place, up
// past Alpha or down past Charlie, and a browser types into one of those blocks between the
// write's two operations. The move re-creates the moved block alone, whichever blocks the edit
// read to compare the documents before and after it: a keystroke in the block it passes lands
// beside the write, and a keystroke in the moved block releases the write, which re-creates that
// block.
func TestAOnePlaceMoveRecreatesTheMovedBlockAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// first is the paragraph the write's first operation edits, typed the one the browser types
		// into, and anchor the one the move lands before, or after where after is set.
		first, typed, anchor string
		after                bool
		// order is the paragraphs the room holds once the write commits, in document order, and
		// nil where the write is released.
		order []string
	}{
		{name: "up past the block a browser typed into", first: "Charlie", typed: "Alpha", anchor: "Alpha", order: []string{"Bravo", "Alpha", "Charlie", "Delta"}},
		{name: "down past the block a browser typed into", first: "Delta", typed: "Charlie", anchor: "Charlie", after: true, order: []string{"Alpha", "Charlie", "Bravo", "Delta"}},
		{name: "up, the moved block a browser typed into", first: "Charlie", typed: "Bravo", anchor: "Alpha"},
		{name: "down, the moved block a browser typed into", first: "Delta", typed: "Bravo", anchor: "Charlie", after: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := readPointWarmService(t, readPointProse)
			bravo := readPointBlockHolding(t, service, artifactID, "Bravo paragraph holds")
			anchor := "block:" + readPointBlockHolding(t, service, artifactID, row.anchor+" paragraph holds")
			move := model.EditOp{Op: "move", Block: bravo, Before: anchor}
			if row.after {
				move = model.EditOp{Op: "move", Block: bravo, After: anchor}
			}
			typed := row.typed + " paragraph as the browser holds"
			written := row.first + " paragraph now holds"
			err := joinedWrite(service, func(ctx context.Context) error {
				if err := readPointApply(ctx, service, artifactID, readPointReplaceOp(row.first+" paragraph holds", written)...); err != nil {
					return fmt.Errorf("the first operation: %w", err)
				}
				editAsPeer(t, service, artifactID, replaceRun(row.typed+" paragraph holds", typed))
				if err := readPointApply(ctx, service, artifactID, move); err != nil {
					return fmt.Errorf("the move: %w", err)
				}
				return nil
			})
			if row.order == nil {
				if !errors.Is(err, errForkReleased) {
					t.Fatalf("the move of the block a browser typed into answered %v; want errForkReleased, as the move re-creates that block", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the move beside the browser's keystroke answered %v; want it committed, as the move re-creates only the moved block", err)
			}
			live := documentText(t, service, artifactID)
			at := -1
			for _, name := range row.order {
				next := strings.Index(live, name+" paragraph")
				if next <= at {
					t.Fatalf("the room renders\n%s\nwant the paragraphs in the order %v", live, row.order)
				}
				at = next
			}
			for _, want := range []string{typed, written} {
				if !strings.Contains(live, want) {
					t.Errorf("the room renders\n%s\nwant %q in it: both writers' edits land", live, want)
				}
			}
		})
	}
}
