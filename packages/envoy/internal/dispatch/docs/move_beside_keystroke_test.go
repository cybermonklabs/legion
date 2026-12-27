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
	for _, want := range []string{"Alpha paragraph as the browser holds", "Charlie paragraph now holds"} {
		if !strings.Contains(live, want) {
			t.Errorf("the room renders\n%s\nwant %q in it: both writers' edits land", live, want)
		}
	}
}
