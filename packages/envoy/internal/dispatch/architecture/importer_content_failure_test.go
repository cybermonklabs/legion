package architecture

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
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

func restartedImporter(t *testing.T, importer *Importer) *Importer {
	t.Helper()
	next := NewImporter(importer.store, importer.github, events.NewBroker()).ServesBuild(importer.build)
	next.PushIntakeHold = importer.PushIntakeHold
	t.Cleanup(next.Close)
	return next
}

func requireParseFailure(t *testing.T, what string, source sourceAnswer) {
	t.Helper()
	if source.err == nil || !strings.Contains(source.lastError, "duplicate component id") {
		t.Fatalf("%s = last_error %q, %v; want the parse failure recorded and returned", what, source.lastError, source.err)
	}
}

type sourceAnswer struct {
	lastError string
	err       error
}

func syncCore(ctx context.Context, importer *Importer) sourceAnswer {
	source, err := importer.Sync(ctx, "CORE", archRepo)
	answer := sourceAnswer{err: err}
	if source.LastError != nil {
		answer.lastError = *source.LastError
	}
	return answer
}

func TestAnUnchangedTreeWhoseNotesFailToParseIsReadOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)

	first := syncCore(ctx, importer)
	requireParseFailure(t, "the first sync", first)
	trees, blobs := fake.reads()
	if blobs != len(unparsableFiles()) {
		t.Fatalf("the first sync read %d blobs, want each of the %d notes", blobs, len(unparsableFiles()))
	}

	second := syncCore(ctx, restartedImporter(t, importer))
	if second.err == nil || second.err.Error() != first.err.Error() {
		t.Fatalf("the second sync at the same commit and tree, by another process, returned %v, want %v", second.err, first.err)
	}
	if second.lastError != first.lastError {
		t.Fatalf("the second sync's last_error = %q, want %q", second.lastError, first.lastError)
	}
	trees, blobs = requireReadsSince(t, fake, "the second sync at the same commit and tree, by another process", trees, blobs, 1, 0)

	fake.commit = commitTwo
	third := syncCore(ctx, restartedImporter(t, importer))
	if third.err == nil || third.err.Error() != first.err.Error() || third.lastError != first.lastError {
		t.Fatalf("the sync of a new commit with the same tree = %q, %v; want %v", third.lastError, third.err, first.err)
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
	requireParseFailure(t, "the sync after the 500", syncCore(ctx, importer))
	trees, blobs = requireReadsSince(t, fake, "the sync after the 500", trees, blobs, 2, len(unparsableFiles()))

	if _, err := restartedImporter(t, importer).Sync(ctx, "CORE", archRepo); err == nil {
		t.Fatal("the sync of the unchanged failing tree succeeded")
	}
	requireReadsSince(t, fake, "the sync of the unchanged failing tree, by another process", trees, blobs, 1, 0)
}

// A GitHub read that fails at the tree whose notes failed replaces the recorded failure, so the
// sync after it reads that tree's notes in full rather than recording the parse failure again.
func TestAGitHubReadFailureAtTheFailedTreeMakesTheNextSyncReadItInFull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, _ := newImporterFixture(t, fake)

	requireParseFailure(t, "the first sync", syncCore(ctx, importer))
	fake.treeStatus = http.StatusInternalServerError
	failed, err := importer.Sync(ctx, "CORE", archRepo)
	if err == nil || failed.LastError == nil || !strings.Contains(*failed.LastError, "status 500") {
		t.Fatalf("the sync whose listing GitHub answers 500 = %+v, %v; want the 500 recorded", failed, err)
	}
	trees, blobs := fake.reads()

	fake.treeStatus = 0
	requireParseFailure(t, "the sync after the 500, at the same tree", syncCore(ctx, importer))
	requireReadsSince(t, fake, "the sync after the 500, at the same tree", trees, blobs, 2, len(unparsableFiles()))
}

// The release before this one writes last_sync_at and last_error on a failed sync and knows
// nothing of the failed tree, so a failure this release recorded and that release then replaced
// is not the source's failure any longer: the next sync reads the tree in full.
func TestAFailureTheReleaseBeforeReplacedIsReadInFull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)

	requireParseFailure(t, "the first sync", syncCore(ctx, importer))
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_error = $3
		where project_key = $1 and repo = $2
	`, "CORE", archRepo, "GET /repos/legion/arch/git/trees/x: status 502"); err != nil {
		t.Fatalf("record a failure as the release before does: %v", err)
	}
	trees, blobs := fake.reads()

	for _, process := range []struct {
		name     string
		importer *Importer
	}{{"the process that recorded the failure", importer}, {"another process", restartedImporter(t, importer)}} {
		requireParseFailure(t, "the sync by "+process.name, syncCore(ctx, process.importer))
		trees, blobs = requireReadsSince(t, fake, "the sync by "+process.name, trees, blobs, 2, len(unparsableFiles()))
		if _, err := database.Pool.Exec(ctx, `
			update architecture_sources
			set last_sync_at = now(), last_error = $3
			where project_key = $1 and repo = $2
		`, "CORE", archRepo, "GET /repos/legion/arch/git/trees/x: status 502"); err != nil {
			t.Fatalf("record a failure as the release before does: %v", err)
		}
	}
}

// A push of a tree whose notes do not parse reads its notes once; a push of a later commit with
// the same tree reads none; and while the delivery intake holds its durable, the five-minute pass
// sends GitHub nothing for the source within the hour after either.
func TestAPushReadsAFailingTreeOnceAndThePassLeavesItOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	syncAll(ctx, importer)

	fake.commit, fake.files = commitBroken, unparsableFiles()
	trees, blobs := fake.reads()
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the push of a tree whose notes do not parse the source records %s; want the parse failure", recorded)
	}
	requireReadsSince(t, fake, "the push of a tree whose notes do not parse", trees, blobs, 2, len(unparsableFiles()))
	requirePassSendsNothing(t, fake, importer, "the pass after the push of the failing tree")

	fake.commit = commitTwo
	trees, blobs = fake.reads()
	pushImport(t, importer)
	requireReadsSince(t, fake, "the push of a later commit with the same tree", trees, blobs, 1, 0)
	requirePassSendsNothing(t, fake, importer, "the pass after the push of the same tree")
	requirePassSendsNothing(t, fake, restartedImporter(t, importer), "the pass of another process")
}

// A process started after the failure was recorded, such as one a restart or a move of the
// import's lease starts, reads none of the unchanged failing tree's notes.
func TestAnotherProcessDoesNotReadAnUnchangedFailingTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)

	first := syncCore(ctx, importer)
	requireParseFailure(t, "the first sync", first)
	trees, blobs := fake.reads()

	again := syncCore(ctx, restartedImporter(t, importer))
	requireParseFailure(t, "the sync by another process", again)
	if again.lastError != first.lastError {
		t.Fatalf("the sync by another process recorded %q, want %q", again.lastError, first.lastError)
	}
	requireReadsSince(t, fake, "the sync by another process", trees, blobs, 1, 0)
	if got := syncFailedEvents(projectEvents(t, database)); got != 1 {
		t.Fatalf("two syncs of one failing tree appended %d architecture.sync_failed events, want 1", got)
	}
}

// A process of another build reads the unchanged failing tree's notes once, since its parser or
// limits can differ; a process of the build that recorded the failure reads none.
func TestAFailureAnotherBuildRecordedIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, _ := newImporterFixture(t, fake)
	importer.ServesBuild(commitOne)

	requireParseFailure(t, "the first sync", syncCore(ctx, importer))
	trees, blobs := fake.reads()

	requireParseFailure(t, "the sync by a process of the same build", syncCore(ctx, restartedImporter(t, importer)))
	trees, blobs = requireReadsSince(t, fake, "the sync by a process of the same build", trees, blobs, 1, 0)

	other := restartedImporter(t, importer).ServesBuild(commitTwo)
	requireParseFailure(t, "the sync by a process of another build", syncCore(ctx, other))
	trees, blobs = requireReadsSince(t, fake, "the sync by a process of another build", trees, blobs, 2, len(unparsableFiles()))

	requireParseFailure(t, "the next sync by that build", syncCore(ctx, restartedImporter(t, other)))
	requireReadsSince(t, fake, "the next sync by that build", trees, blobs, 1, 0)
}

func requirePassSendsNothing(t *testing.T, fake *fakeSource, importer *Importer, what string) {
	t.Helper()
	installations, heads := fake.lookups()
	repositories := fake.repositoryReadCount()
	trees, blobs := fake.reads()
	syncAll(context.Background(), importer)
	moreInstallations, moreHeads := fake.lookups()
	moreTrees, moreBlobs := fake.reads()
	sent := moreInstallations - installations + moreHeads - heads + fake.repositoryReadCount() - repositories + moreTrees - trees + moreBlobs - blobs
	if sent != 0 {
		t.Fatalf("%s sent GitHub %d requests (%d installations, %d heads, %d trees, %d blobs); want none",
			what, sent, moreInstallations-installations, moreHeads-heads, moreTrees-trees, moreBlobs-blobs)
	}
}
