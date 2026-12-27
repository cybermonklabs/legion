package docs

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestAReleasedWriteVersionsAndCommitsNothing: a browser commits to the block a write's second
// operation targets, between the write's two operations, and that operation is released. The
// write's version and its commit then answer errForkReleased, the route's 503, rather than judging
// the released operation's text or committing the first operation alone: nothing of the write is
// stored, and the room holds the browser's edit.
func TestAReleasedWriteVersionsAndCommitsNothing(t *testing.T) {
	t.Parallel()
	const check = "a released write commits nothing"
	service, artifactID := readPointWarmService(t, readPointProse)
	versions := latestVersionNumber(t, service, artifactID)
	const browsed = "Bravo paragraph holds enough words to edit without touching the others"

	err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID,
			readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			t.Fatalf("the first operation: %v", err)
		}
		editAsPeer(t, service, artifactID, readPointCommitOfOneParagraph(t, service, artifactID, "Bravo paragraph",
			"Bravo paragraph holds enough words to edit without touching its neighbours", browsed))
		released := readPointApply(ctx, service, artifactID, readPointReplaceOp("Bravo paragraph holds", "Bravo paragraph now holds")...)
		if !errors.Is(released, errForkReleased) {
			t.Fatalf("the second operation answered %v, want errForkReleased", released)
		}
		_, versionErr := service.SnapshotVersion(ctx, artifactID, readPointAgent)
		if errors.As(versionErr, new(*ErrEditLost)) {
			failAsExpectedAtBase(t, check, "the version",
				"the released write's version judged the released operation's text lost (%v); the head answers errForkReleased", versionErr)
		}
		if !errors.Is(versionErr, errForkReleased) {
			t.Fatalf("the released write's version answered %v, want errForkReleased", versionErr)
		}
		return nil
	})
	if !errors.Is(err, errForkReleased) {
		t.Fatalf("the released write's commit answered %v, want errForkReleased", err)
	}

	if now := latestVersionNumber(t, service, artifactID); now != versions {
		t.Errorf("the released write left version %d, want the document still at %d", now, versions)
	}
	if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "Alpha paragraph now holds") {
		t.Errorf("the stored document renders\n%s\nwant nothing of the released write's first operation", stored)
	}
	live := documentText(t, service, artifactID)
	if !strings.Contains(live, browsed) || strings.Contains(live, "Alpha paragraph now holds") {
		t.Errorf("the room renders\n%s\nwant the browser's edit and nothing of the released write", live)
	}
}
