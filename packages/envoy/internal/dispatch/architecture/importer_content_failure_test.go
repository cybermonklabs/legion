package architecture

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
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

// holdPushIntake writes the push intake's hold, live for a day, as the delivery intake keeps it
// while it receives pushes.
func holdPushIntake(t *testing.T, importer *Importer, database *store.Store) {
	t.Helper()
	if importer.PushIntakeHold == "" {
		t.Fatal("the importer names no push-intake hold")
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into duty_holds (name, holder, expires_at) values ($1, gen_random_uuid(), now() + interval '1 day')
	`, importer.PushIntakeHold); err != nil {
		t.Fatalf("write the push intake's hold: %v", err)
	}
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

// A read whose notes GitHub does not answer records no parse result, so the next sync reads every
// note of the tree. The failed read listed both trees at that commit and kept them (read_parts), so
// that sync asks GitHub only for the notes, where the release before also listed both trees again.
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
	trees, blobs = requireReadsSince(t, fake, "the sync after the 500", trees, blobs, 0, len(unparsableFiles()))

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
// the same tree reads none; and no hourly mark sends GitHub anything for the source after either.
func TestAPushReadsAFailingTreeOnceAndTheHourlyMarkLeavesItOut(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	startReads(t, importer)

	fake.commit, fake.files = commitBroken, unparsableFiles()
	trees, blobs := fake.reads()
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the push of a tree whose notes do not parse the source records %s; want the parse failure", recorded)
	}
	requireReadsSince(t, fake, "the push of a tree whose notes do not parse", trees, blobs, 2, len(unparsableFiles()))
	requirePassSendsNothing(t, fake, importer, "the hourly mark after the push of the failing tree")

	fake.commit = commitTwo
	trees, blobs = fake.reads()
	pushImport(t, importer)
	requireReadsSince(t, fake, "the push of a later commit with the same tree", trees, blobs, 1, 0)
	requirePassSendsNothing(t, fake, importer, "the hourly mark after the push of the same tree")
	requirePassSendsNothing(t, fake, restartedImporter(t, importer), "the hourly mark of another process")
}

// The release before's pass, every 5 minutes (its SyncInterval), reads a source whose last read
// refused its notes at each pass while no push-intake hold is live, at 1 head lookup, 2 charged
// and 3 requests in all (TestControlARefusalOfTheNotesOverThreeDaysOfPasses on 26d0ff81).
const (
	releaseBeforePass        = 5 * time.Minute
	releaseBeforePassCharged = 2
	releaseBeforePassTotal   = 3
)

// A source whose last read refused its notes is read again only on an event (a push, a save, a
// person's sync) while the push intake's hold is live, as on main, whose pass skips such a source
// then: the hourly marks of 3 days with no event send GitHub nothing for it, past the day after
// which the mark reads a source no answer reached. With no live hold no push reaches the
// importer, and main reads the source at each pass: the hourly marks read it at most once a day, at
// least once in the 3 days, and with fewer requests than main's passes of those 3 days send.
func TestTheHourlyMarksOfThreeDaysSendNothingForARefusalOfTheNotes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		hold bool
	}{{name: "the push intake's hold live", hold: true}, {name: "no live hold"}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			requests := countedRequests(t, importer, fake.handler())
			if row.hold {
				holdPushIntake(t, importer, database)
			}
			startReads(t, importer)

			fake.commit, fake.files = commitBroken, unparsableFiles()
			pushImport(t, importer)
			if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
				t.Fatalf("after the push of a tree whose notes do not parse the source records %s; want the parse failure", recorded)
			}
			before, sentBefore := countsOf(fake), requests.receipts()
			var readAt []int
			for hour := 1; hour <= 72; hour++ {
				ageSync(t, database, "1 hour")
				heads := countsOf(fake).heads
				importer.markStale(context.Background())
				drainOwed(t, importer)
				if countsOf(fake).heads > heads {
					readAt = append(readAt, hour)
				}
			}
			made, sent := countsOf(fake).since(before), requests.receipts().since(sentBefore)
			passes := int64(72 * time.Hour / releaseBeforePass)
			t.Logf("P1_RECEIVES content_refused_three_days hold=%t heads=%d charged=%d total=%d read_at_hours=%v release_before_passes=%d release_before_charged=%d release_before_total=%d",
				row.hold, made.heads, sent.charged, sent.total, readAt, passes, passes*releaseBeforePassCharged, passes*releaseBeforePassTotal)
			if row.hold {
				if sent != (receipts{}) {
					t.Fatalf("with the hold live the hourly marks of 3 days after the refusal of the notes sent GitHub %+v (%+v); want nothing", sent, made)
				}
				if owed, _, _ := sourceState(t, database); owed {
					t.Fatal("with the hold live after the hourly marks of 3 days the source is owed a read; want none")
				}
			} else {
				if len(readAt) == 0 {
					t.Fatalf("with no live hold the hourly marks of 3 days read the source at no hour (%+v); want a read once its last answer is a day old", made)
				}
				for index := 1; index < len(readAt); index++ {
					if readAt[index]-readAt[index-1] < 24 {
						t.Fatalf("with no live hold the hourly marks read the source at hours %v; want at most one read a day", readAt)
					}
				}
				if sent.charged >= passes*releaseBeforePassCharged || sent.total >= passes*releaseBeforePassTotal {
					t.Fatalf("with no live hold the hourly marks of 3 days sent GitHub %+v; want fewer than the release before's %d passes, %d charged and %d in all",
						sent, passes, passes*releaseBeforePassCharged, passes*releaseBeforePassTotal)
				}
			}
			before, sentBefore = countsOf(fake), requests.receipts()
			pushImport(t, importer)
			if made, sent := countsOf(fake).since(before), requests.receipts().since(sentBefore); made.heads != 1 || sent.total == 0 {
				t.Fatalf("the push after the 3 days sent GitHub %+v (%+v); want its read, 1 head lookup", sent, made)
			}
		})
	}
}

// The owed-read migration names the push intake's hold by its text, since a migration imports no
// package; it is the hold delivery.PushIntakeHold() names.
func TestTheOwedReadMigrationNamesThePushIntakesHold(t *testing.T) {
	t.Parallel()
	migrations, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	const version = 20261230122236
	for _, migration := range migrations {
		if migration.Version != version {
			continue
		}
		if want := "name = '" + delivery.PushIntakeHold() + "'"; !strings.Contains(migration.SQL, want) {
			t.Fatalf("migration %d does not name the push intake's hold %q", version, want)
		}
		return
	}
	t.Fatalf("no embedded migration has the version %d", version)
}

// A process started after the failure was recorded, such as one a restart or a move of the
// import's lease starts, reads none of the unchanged failing tree's notes, whichever refusal of
// what the notes hold the failure is.
func TestAnotherProcessDoesNotReadAnUnchangedFailingTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		files   func() map[string]string
		failure string
	}{{
		name:    "notes that do not parse",
		files:   unparsableFiles,
		failure: "duplicate component id",
	}, {
		name: "a note over the size limit",
		files: func() map[string]string {
			files := validFiles()
			files["big.md"] = strings.Repeat("a", notes.MaxFileSize+1)
			return files
		},
		failure: notes.ErrFileTooLarge.Error(),
	}, {
		name: "more notes than a set holds",
		files: func() map[string]string {
			files := validFiles()
			for i := range notes.MaxFiles {
				files[fmt.Sprintf("extra-%04d.md", i)] = "# Extra\n"
			}
			return files
		},
		failure: notes.ErrSetTooLarge.Error(),
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: row.files()}
			importer, database := newImporterFixture(t, fake)

			first := syncCore(ctx, importer)
			if first.err == nil || !strings.Contains(first.lastError, row.failure) {
				t.Fatalf("the first sync = last_error %q, %v; want %q recorded and returned", first.lastError, first.err, row.failure)
			}
			trees, blobs := fake.reads()
			kind := recordedKind(t, database)

			again := syncCore(ctx, restartedImporter(t, importer))
			if again.err == nil || again.lastError != first.lastError {
				t.Fatalf("the sync by another process = last_error %q, %v; want %q", again.lastError, again.err, first.lastError)
			}
			requireReadsSince(t, fake, "the sync by another process", trees, blobs, 1, 0)
			if got := syncFailedEvents(projectEvents(t, database)); got != 1 {
				t.Fatalf("two syncs of one failing tree appended %d architecture.sync_failed events, want 1", got)
			}
			if replayed := recordedKind(t, database); replayed != kind {
				t.Fatalf("the sync by another process recorded the refusal as %q; want %q, as the first sync recorded it", replayed, kind)
			}
		})
	}
}

// A push that reached an importer that stopped before it imported it, as a hard kill stops one, or
// that the release before marked, leaves the source owed to the next read, and that read of an
// unchanged failing tree reads the head and the .dispatch listing and none of the notes; the hourly
// mark after it sends GitHub nothing.
func TestTheReadAfterAnUncoveredPushReadsNoNoteOfAnUnchangedFailingTree(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		mark func(t *testing.T, importer *Importer, database *store.Store)
	}{{
		name: "a push an importer of this release stopped before importing",
		mark: func(t *testing.T, _ *Importer, database *store.Store) { handOverToAStoppedImporter(t, database) },
	}, {
		name: "a push the release before marked",
		mark: func(t *testing.T, _ *Importer, database *store.Store) {
			if _, err := database.Pool.Exec(context.Background(), `
				update architecture_sources set succeeded_at = null
				where enabled and lower(repo) = lower($1) and branch = $2
			`, archRepo, "main"); err != nil {
				t.Fatalf("mark the source as the release before does: %v", err)
			}
		},
	}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: unparsableFiles()}
			importer, database := newImporterFixture(t, fake)
			startReads(t, importer)
			requirePassSendsNothing(t, fake, importer, "the hourly mark after the failure")

			row.mark(t, importer, database)
			_, heads := fake.lookups()
			trees, blobs := fake.reads()
			startReads(t, importer)
			if _, moreHeads := fake.lookups(); moreHeads-heads != 1 {
				t.Fatalf("the read after the uncovered push looked up %d heads, want 1", moreHeads-heads)
			}
			requireReadsSince(t, fake, "the read after the uncovered push", trees, blobs, 1, 0)
			if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
				t.Fatalf("after the read the source records %s; want the parse failure", recorded)
			}
			requirePassSendsNothing(t, fake, importer, "the hourly mark after that")
		})
	}
}

// handOverToAStoppedImporter hands a push to an importer whose read of it is held at its first
// GitHub call, then lets that read's claim lapse, as a killed process's does. The push woke each of
// the stopped importer's readers: the claim lapses only once the readers other than the held one
// have returned, or one of them would take the lapsed claim, as no reader of a killed process does.
func handOverToAStoppedImporter(t *testing.T, database *store.Store) {
	t.Helper()
	stalled := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11, holdInstallations: true}
	stopped := NewImporter(database, newGitHubClient(t, stalled.handler()), events.NewBroker())
	t.Cleanup(stopped.Close)
	if err := stopped.Pushed(context.Background(), archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	stalled.installations.waitHeld(t)
	lapseAfterOtherReadersReturn(t, stopped)
}

func lapseAfterOtherReadersReturn(t *testing.T, importer *Importer) {
	t.Helper()
	testwait.Eventually(t, "the importer's readers other than the held one to return", func() bool {
		importer.drainMu.Lock()
		defer importer.drainMu.Unlock()
		return importer.draining == 1 && !importer.wakeAgain
	})
	lapseClaims(t, importer.store)
}

// The importer marks each source of a push as owed a read before it answers, and a mark the
// database refuses is an error, so the delivery intake hands the push back rather than
// acknowledging a push nothing recorded.
func TestAPushWhoseMarkTheDatabaseRefusesIsAnError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	startReads(t, importer)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_push_marks() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses the mark of a push';
		end $$;
		create trigger refuse_push_marks before update on architecture_sources
			for each row when (new.read_marks <> old.read_marks) execute function refuse_push_marks();
	`); err != nil {
		t.Fatalf("make the database refuse the mark of a push: %v", err)
	}
	_, heads := fake.lookups()
	if err := importer.Pushed(ctx, archRepo, "main", nil); err == nil || !strings.Contains(err.Error(), "the test refuses the mark of a push") {
		t.Fatalf("Pushed answered %v; want the database's refusal of the mark", err)
	}
	waitForPushWorkers(t, importer)
	if _, moreHeads := fake.lookups(); moreHeads != heads {
		t.Fatalf("a push whose mark the database refused cost %d head lookups; want none: the intake hands it back", moreHeads-heads)
	}
}

func recordedKind(t *testing.T, database *store.Store) string {
	t.Helper()
	var kind string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(failed_tree_kind, '<null>') from architecture_sources
		where project_key = 'CORE' and repo = $1 and failed_tree_at = last_sync_at`, archRepo).Scan(&kind); err != nil {
		t.Fatalf("read the recorded refusal: %v", err)
	}
	return kind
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
	importer.markStale(context.Background())
	drainOwed(t, importer)
	moreInstallations, moreHeads := fake.lookups()
	moreTrees, moreBlobs := fake.reads()
	sent := moreInstallations - installations + moreHeads - heads + fake.repositoryReadCount() - repositories + moreTrees - trees + moreBlobs - blobs
	if sent != 0 {
		t.Fatalf("%s sent GitHub %d requests (%d installations, %d heads, %d trees, %d blobs); want none",
			what, sent, moreInstallations-installations, moreHeads-heads, moreTrees-trees, moreBlobs-blobs)
	}
}

// A failure this release recorded and the release before then replaced with a GitHub failure is
// not a recorded refusal of the notes: no hourly mark reads the source, and its next push reads the
// head once and the notes in full.
func TestAPushReadsASourceWhoseRefusalTheReleaseBeforeReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	startReads(t, importer)
	requirePassSendsNothing(t, fake, importer, "the hourly mark after the refusal")
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources
		set last_sync_at = now(), last_error = $3
		where project_key = $1 and repo = $2
	`, "CORE", archRepo, "GET /repos/legion/arch/git/trees/x: status 502"); err != nil {
		t.Fatalf("record a failure as the release before does: %v", err)
	}
	restarted := restartedImporter(t, importer)
	requirePassSendsNothing(t, fake, restarted, "the hourly mark after the release before replaced the refusal")

	_, heads := fake.lookups()
	trees, blobs := fake.reads()
	pushImport(t, restarted)
	if _, moreHeads := fake.lookups(); moreHeads-heads != 1 {
		t.Fatalf("the push after the release before replaced the refusal looked up %d heads, want 1", moreHeads-heads)
	}
	requireReadsSince(t, fake, "the push after the release before replaced the refusal", trees, blobs, 2, len(unparsableFiles()))
}

// A push whose read records a refusal of the notes is answered by that read, also when the
// importer begins to close as the read ends: the source is owed no read after it.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushWhoseImportRefusesTheNotesAsTheImporterClosesIsCovered(t *testing.T) {
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	importer.afterRead = func(*readClaim, error) { importer.abandon() }
	logged := capturePushLogs(t)

	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the push the source records %s; want the parse failure", recorded)
	}
	if stopped := logged.Lines(readStoppedMessage); stopped != "" {
		t.Fatalf("the log names a read the stop ended; want none, since the read that refused the notes ended first:\n%s", stopped)
	}
	requireNothingOwed(t, database, "the read that refused the notes")
}
