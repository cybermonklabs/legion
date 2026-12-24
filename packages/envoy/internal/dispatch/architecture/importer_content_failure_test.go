package architecture

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func unparsableFiles() map[string]string {
	return map[string]string{"api.md": "x\n", "API.md": "duplicate\n"}
}

func requireReadsSince(t *testing.T, fake *fakeSource, what string, trees, blobs, wantTrees, wantBlobs int) (int, int) {
	t.Helper()
	nowTrees, nowBlobs := fake.reads()
	if nowTrees-trees != wantTrees || nowBlobs-blobs != wantBlobs {
		t.Fatalf("%s read %d trees and %d blobs, want %d trees and %d blobs",
			what, nowTrees-trees, nowBlobs-blobs, wantTrees, wantBlobs)
	}
	return nowTrees, nowBlobs
}

func syncFailedEvents(events []string) int {
	count := 0
	for _, event := range events {
		if strings.HasPrefix(event, "architecture.sync_failed ") {
			count++
		}
	}
	return count
}

// TestAnUnchangedTreeWhoseNotesFailToParseIsReadOnce: a sync that failed on
// the notes of an architecture tree records the same failure again while the
// tree's SHA stays the same, without listing the tree or reading its notes
// (INFRA-3663).
func TestAnUnchangedTreeWhoseNotesFailToParseIsReadOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)

	first, firstErr := importer.Sync(ctx, "CORE", archRepo)
	if firstErr == nil || first.LastError == nil || !strings.Contains(*first.LastError, "duplicate component id") {
		t.Fatalf("the first sync = %+v, %v; want the parse failure recorded", first, firstErr)
	}
	trees, blobs := fake.reads()
	if blobs != len(unparsableFiles()) {
		t.Fatalf("the first sync read %d blobs, want each of the %d notes", blobs, len(unparsableFiles()))
	}

	second, secondErr := importer.Sync(ctx, "CORE", archRepo)
	if secondErr == nil || secondErr.Error() != firstErr.Error() {
		t.Fatalf("the second sync at the same commit and tree returned %v, want %v", secondErr, firstErr)
	}
	if second.LastError == nil || *second.LastError != *first.LastError {
		t.Fatalf("the second sync's last_error = %v, want %q", second.LastError, *first.LastError)
	}
	trees, blobs = requireReadsSince(t, fake, "the second sync at the same commit and tree", trees, blobs, 1, 0)

	fake.commit = commitTwo
	third, thirdErr := importer.Sync(ctx, "CORE", archRepo)
	if thirdErr == nil || thirdErr.Error() != firstErr.Error() || third.LastError == nil || *third.LastError != *first.LastError {
		t.Fatalf("the sync of a new commit with the same tree = %+v, %v; want %v", third, thirdErr, firstErr)
	}
	trees, blobs = requireReadsSince(t, fake, "the sync of a new commit with the same tree", trees, blobs, 1, 0)

	if got := syncFailedEvents(projectEvents(t, database)); got != 1 {
		t.Fatalf("three syncs of one failing tree appended %d architecture.sync_failed events, want 1", got)
	}

	fake.files = validFiles()
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("the sync of a changed tree: %v", err)
	}
	requireReadsSince(t, fake, "the sync of a changed tree", trees, blobs, 2, len(validFiles()))
}

// TestAGitHubReadFailureIsReadInFullOnTheNextSync: a failed GitHub read is
// not a failure of the tree's notes, so the next sync reads the tree in full.
func TestAGitHubReadFailureIsReadInFullOnTheNextSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles(), blobStatus: http.StatusInternalServerError}
	importer, _ := newImporterFixture(t, fake)

	failed, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil || failed.LastError == nil || !strings.Contains(*failed.LastError, "status 500") {
		t.Fatalf("the sync whose note read GitHub answers 500 = %+v, %v; want the 500 recorded", failed, err)
	}
	trees, blobs := fake.reads()

	fake.blobStatus = 0
	reread, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil || reread.LastError == nil || !strings.Contains(*reread.LastError, "duplicate component id") {
		t.Fatalf("the sync after the 500 = %+v, %v; want the parse failure recorded", reread, err)
	}
	trees, blobs = requireReadsSince(t, fake, "the sync after the 500", trees, blobs, 2, len(unparsableFiles()))

	if _, err := importer.Sync(ctx, "CORE", archRepo); err == nil {
		t.Fatal("the sync of the unchanged failing tree succeeded")
	}
	requireReadsSince(t, fake, "the sync of the unchanged failing tree", trees, blobs, 1, 0)
}
