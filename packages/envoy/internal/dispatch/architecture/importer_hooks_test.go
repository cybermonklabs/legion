//go:build testhooks

package architecture

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARefreshBeforeAPushReadsItsHeadSharesTheRead(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{
		commitOne: validFiles(), commitTwo: infraFiles(),
	})
	first, second, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var letGo sync.Once
	finish := func() { letGo.Do(func() { close(release) }) }
	defer finish()
	var metadata atomic.Int64
	next := branch.handler()
	head := &headCounter{next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/legion/arch" {
			if got := r.Header.Get("Authorization"); got != "Bearer ghs_fake_source" {
				t.Errorf("repository metadata used the wrong credential")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch metadata.Add(1) {
			case 1:
				close(first)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			case 2:
				close(second)
			}
		}
		next.ServeHTTP(w, r)
	})}
	_, _, database := twoProcesses(t, branch)
	importer := NewImporter(database, newGitHubClient(t, head), events.NewBroker())
	t.Cleanup(importer.Close)
	taken := countFlightsTaken(importer)
	if err := handPush(t.Context(), importer, archRepo, "main"); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	testwait.Receive(t, "the first authenticated metadata GET", first)
	if got := head.heads.Load(); got != 0 {
		t.Fatalf("the push read the ref before the metadata gate: %d", got)
	}
	branch.moveHead(commitTwo)
	before := taken.Load()
	refresh := syncInBackground(importer)
	testwait.Eventually(t, "Refresh to enter its flight", func() bool { return taken.Load() > before })
	testwait.Quiet(t, "a second authenticated metadata GET while the push's first GET is held", second, time.Second,
		"the two real receiver handlers are independent and Refresh must join the push's held read")
	finish()
	answer := waitForSync(t, refresh, "the Refresh")
	waitForPushWorkers(t, importer)
	requireSettledAtTheNewerHead(t, database, answer, commitTwo, infraComponents, []string{"architecture.synced " + commitTwo})
	if reads, refs := metadata.Load(), head.heads.Load(); reads != 1 || refs != 1 {
		t.Errorf("push plus Refresh made %d metadata GETs and %d ref GETs, want one of each", reads, refs)
	}
	requireNothingOwed(t, database, "the shared read")
}

// A Refresh after a push's read looked the head up answers the head after its call, from any
// process: it waits for that read, which keeps its claim and stores the older head, and then the
// head is read again, as two syncs in one process share one read.
func TestARefreshAfterAPushStartsItsHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		otherProcess bool
	}{
		{"in the same process waits for the push's read and reads the head again", false},
		{"in another process waits for the push's read and reads the head again", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
			reader, other, database, heads := countedProcesses(t, branch)
			refresh := reader
			if row.otherProcess {
				refresh = other
			}
			taken := countFlightsTaken(refresh)
			branch.holdNextHeadLookup()
			if err := handPush(t.Context(), reader, archRepo, "main"); err != nil {
				t.Fatalf("mark a push: %v", err)
			}
			branch.waitHeld(t)
			branch.moveHead(commitTwo)
			held := claimAndMarksOf(t, database)
			answered := syncInBackground(refresh)
			if row.otherProcess {
				awaitTheMarkBesideTheClaim(t, database, held, "the Refresh in another process")
			} else {
				testwait.Eventually(t, "the Refresh to wait for the push's read", func() bool { return taken.Load() > 0 })
			}
			branch.releaseHeld()
			answer := waitForSync(t, answered, "the Refresh")
			waitForPushWorkers(t, reader)
			waitForPushWorkers(t, other)
			requireSettledAtTheNewerHead(t, database, answer, commitTwo, infraComponents,
				[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
			if got := heads.heads.Load(); got != 2 {
				t.Errorf("ref GETs = %d, want one per claim", got)
			}
			requireNothingOwed(t, database, "the Refresh")
		})
	}
}

func TestACallTakesAFlightThatLookedAfterItsStampThoughThatFlightsStarterHungUp(t *testing.T) {
	t.Parallel()
	rig := newRefusersRig(t, 0)
	installation := rig.holdNextInstallation(t)
	var stamped atomic.Int32
	laterStamped, held := make(chan struct{}), make(chan struct{})
	releaseLater := sync.OnceFunc(func() { close(held) })
	t.Cleanup(releaseLater)
	rig.process.afterCalledAt = func() {
		if stamped.Add(1) == 2 {
			close(laterStamped)
			<-held
		}
	}

	starterCtx, hangUp := context.WithCancel(context.Background())
	starter := make(chan syncAnswer, 1)
	go func() {
		source, err := rig.process.Sync(starterCtx, "CORE", archRepo)
		starter <- syncAnswer{source: source, err: err}
	}()
	arrived, _ := installation.channels(t)
	receiveBeforeTheDeadline(t, "the starter's flight to reach its installation lookup", arrived)
	hangUp()
	if answer := receiveBeforeTheDeadline(t, "the starter's answer once it hung up", starter); !errors.Is(answer.err, context.Canceled) {
		t.Fatalf("the starter that hung up answered %+v (err %v); want context.Canceled", answer.source, answer.err)
	}

	later := make(chan syncAnswer, 1)
	rig.syncOf(archRepo, later)
	receiveBeforeTheDeadline(t, "the later call to stamp its call", laterStamped)
	installation.releaseHeld(t)
	ended, _, leave := rig.process.syncs.DoChan(t.Context(), syncKey("CORE", archRepo), func(context.Context) (any, error) { return nil, nil })
	defer leave()
	receiveBeforeTheDeadline(t, "the starter's flight to end", ended)
	releaseLater()
	answer := receiveBeforeTheDeadline(t, "the later call's answer", later)

	t.Logf("head lookups=%d later commit=%s err=%v", rig.lookups.Load(), commitOf(answer), answer.err)
	if answer.err != nil || commitOf(answer) != commitOne {
		t.Fatalf("the later call answered commit %s (err %v); want %s, the starter's flight's", commitOf(answer), answer.err, commitOne)
	}
	if got := rig.lookups.Load(); got != 1 {
		t.Fatalf("the starter's flight and the later call made %d head lookups, want 1: the flight's, which looked the head up after the later call's stamp", got)
	}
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

func TestTwoConcurrentImportsOfOneSourceShareOneGitHubSync(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := validFiles()
	fake := &fakeSource{t: t, files: files, holdInstallations: true}
	importer, database := newImporterFixture(t, fake)
	taken := countFlightsTaken(importer)

	started := syncInBackground(importer)
	fake.installations.waitHeld(t)
	joined := joinInBackground(t, importer, taken, archRepo)
	fake.installations.releaseHeld(t)

	for _, caller := range []struct {
		who      string
		answered <-chan syncAnswer
	}{
		{"the caller that started the flight", started},
		{"the caller that joined it", joined},
	} {
		answer := waitForSync(t, caller.answered, caller.who)
		if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
			t.Fatalf("%s answered %+v (err %v); want the row at %s with no error",
				caller.who, answer.source, answer.err, commitOne)
		}
	}

	installations, heads := fake.lookups()
	trees, blobs := fake.reads()
	if installations != 1 || heads != 1 || trees != 2 || blobs != len(files) {
		t.Fatalf("two callers of one source cost %d installation lookups, %d head lookups, %d tree reads and %d blob reads; want 1, 1, 2 and %d",
			installations, heads, trees, blobs, len(files))
	}
	var snapshots int
	if err := database.Pool.QueryRow(ctx, `select count(*) from architecture_snapshots`).Scan(&snapshots); err != nil || snapshots != 1 {
		t.Fatalf("snapshots = %d err %v, want 1", snapshots, err)
	}
	if got := projectEvents(t, database); !reflect.DeepEqual(got, []string{"architecture.synced " + commitOne}) {
		t.Fatalf("two callers of one source emitted %#v, want one architecture.synced", got)
	}
}

func TestASyncWaitsForABusyProjectWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		branchMissing bool
		event         string
	}{
		{"to store its projection", false, "architecture.synced " + commitOne},
		{"to record its failure", true, "architecture.sync_failed "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeSource{t: t, files: validFiles(), branchMissing: row.branchMissing}
			importer, database := newImporterFixture(t, fake)
			storetest.RequireWaitWithoutConnection(t, database, store.ProjectOwner("CORE"), "a sync", func(ctx context.Context) error {
				source, err := importer.Sync(ctx, "CORE", archRepo)
				if row.branchMissing && err != nil && source.LastError != nil {
					return nil
				}
				return err
			})
			if got := projectEvents(t, database); len(got) != 1 || !strings.HasPrefix(got[0], row.event) {
				t.Errorf("events after the wait = %#v, want one %s", got, row.event)
			}
		})
	}
}

func TestAnImportThatMeetsTheEarlierLockOrderLetsTheEarlierBuildFinish(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		broken bool
	}{{"an import", false}, {"a failure record", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := newImportWindow(t, row.broken)
			window.fake.holdInstallations = true
			answered := window.start(t.Context(), window.sync)
			window.fake.installations.waitHeld(t)
			earlier := beginHolder(t, window.database)
			if _, err := earlier.Exec(t.Context(), `select 1 from architecture_sources where project_key = 'CORE' for update`); err != nil {
				t.Fatalf("lock the source as the earlier build does: %v", err)
			}
			window.fake.installations.releaseHeld(t)
			if answer, early := storetest.AwaitWriterInMemory(t, window.importer.store, "the import", answered); early {
				t.Fatalf("the import answered %+v, %v while the earlier build held its source", answer.source, answer.err)
			}
			if err := store.LockOwner(t.Context(), earlier, store.ProjectOwner("CORE")); err != nil {
				t.Fatalf("take CORE as the earlier build does, while the import waits for the source: %v", err)
			}
			if err := earlier.Rollback(t.Context()); err != nil {
				t.Fatalf("end the earlier build's write: %v", err)
			}
			window.requireImported(t, testwait.Receive(t, "the import to answer once the earlier build let go", answered))
		})
	}
}

func TestSyncAcrossProcessesSerializesOnTheProject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[string]string
		fails bool
	}{
		{name: "projection", files: validFiles()},
		{name: "failure_record", files: map[string]string{"broken.md": "---\ntitle: [\n---\nprose"}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: tc.files})
			_, importer, database := twoProcessesSending(t, branch.handler())
			attempt := storetest.NewRunningStatements(store.OwnerLockStatement)
			importer.store = storetest.TracedStore(t, database, attempt)

			branch.holdNextHeadLookup()
			t.Cleanup(branch.releaseHeld)
			answered := syncInBackground(importer)
			branch.waitHeld(t)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction holding the project lock: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.ProjectOwner("CORE")); err != nil {
				t.Fatalf("hold the project lock: %v", err)
			}
			branch.releaseHeld()
			pid, early, answeredEarly := storetest.WaitForRunningQueuedBehind(t, holder, attempt, answered)
			if answeredEarly {
				t.Fatalf("the import answered %v while the project lock was held, want it queued", early.err)
			}
			t.Logf("the import's backend %d queued behind the project lock", pid)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the project lock: %v", err)
			}
			answer := waitForSync(t, answered, "the import")
			if tc.fails {
				if answer.err == nil || answer.source.LastError == nil || *answer.source.LastError != capFailureMessage(answer.err) {
					t.Fatalf("the import answered %+v, want a recorded source error", answer)
				}
			} else if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
				t.Fatalf("the import answered %+v, want a successful projection at %s", answer, commitOne)
			}
		})
	}
}

// Two processes' syncs of one source serialize. While A's projection holds the project's lock,
// B's claim waits before it can mark the source. When A commits, B marks, claims, and stores
// the next read. TestAPersonsSyncWaitsForAReadClaimedBeforeItsMarkAndReadsTheHeadAgain covers a
// person's mark while another process holds the claim outside its projection.
func TestSyncAcrossProcessesSerializesOnTheSourcesClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	files := map[string]string{}
	for n := range 2 {
		files[fmt.Sprintf("c%d.md", n)] = fmt.Sprintf("---\ntitle: C%d\n---\nprose", n)
	}
	fake := &fakeSource{t: t, files: files, treeShaFollowsCommit: true}
	var heads atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		writeCommit(w, r, fmt.Sprintf("%040x", heads.Add(1)))
	})
	mux.Handle("/", fake.handler())
	client := newGitHubClient(t, mux)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	claimB := storetest.NewRunningStatements(`public.owner_lock(`)
	a, b := NewImporter(database, client, events.NewBroker()), NewImporter(storetest.TracedStore(t, database, claimB), client, events.NewBroker())
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	held := make(chan pgx.Tx, 1)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var locks atomic.Int32
	for _, process := range []*Importer{a, b} {
		process.afterSourcesLocked = func(tx pgx.Tx) {
			if locks.Add(1) == 1 {
				held <- tx
			}
			<-release
		}
	}

	answeredA := syncInBackground(a)
	holder := testwait.Receive(t, "process A's projection to hold the project and its source rows", held)
	claimA := claimAndMarksOf(t, database)
	if claimA.claim == "" || claimA.marks != 1 {
		t.Fatalf("process A holds %+v, want its live claim and one mark", claimA)
	}
	answeredB := syncInBackground(b)
	pid, early, answered := storetest.WaitForRunningQueuedBehind(t, holder, claimB, answeredB)
	if answered {
		t.Fatalf("process B's sync answered %+v (err %v) while A held the project lock; want B's claim queued",
			early.source, early.err)
	}
	t.Logf("process B's claim backend %d queued behind A's project lock", pid)
	if got := claimAndMarksOf(t, database); got != claimA {
		t.Fatalf("process B changed the source's claim or marks while A held the project lock: got %+v, want %+v", got, claimA)
	}
	if got := locks.Load(); got != 1 {
		t.Fatalf("%d projections reached the lock of the source rows while A held the source's claim; want 1, A's, with B waiting on A's store", got)
	}
	letGo()
	answerA := waitForSync(t, answeredA, "process A's sync")
	answerB := waitForSync(t, answeredB, "process B's sync")
	if answerA.err != nil || answerB.err != nil {
		t.Fatalf("process A answered err %v, process B err %v; want both syncs to succeed", answerA.err, answerB.err)
	}
	if got := claimAndMarksOf(t, database).marks; got != claimA.marks+1 {
		t.Fatalf("after both syncs, the source has %d marks, want %d", got, claimA.marks+1)
	}

	var components, snapshotsInUse int
	var lastCommit, projectedCommit string
	var componentIDs []string
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from components where project_key = 'CORE'),
		       (select count(distinct snapshot_id) from components where project_key = 'CORE'),
		       (select array_agg(id order by id) from components where project_key = 'CORE'),
		       (select last_commit from architecture_sources where project_key = 'CORE'),
		       (select s.commit from architecture_snapshots s
		          where s.id = (select max(snapshot_id) from components where project_key = 'CORE'))
	`).Scan(&components, &snapshotsInUse, &componentIDs, &lastCommit, &projectedCommit); err != nil {
		t.Fatalf("read projection: %v", err)
	}
	if components != 2 || snapshotsInUse != 1 || lastCommit != projectedCommit {
		t.Fatalf("components=%d snapshots in use=%d last_commit=%s projected=%s; want 2 components from one snapshot at last_commit",
			components, snapshotsInUse, lastCommit, projectedCommit)
	}
	if want := []string{"c0", "c1"}; !reflect.DeepEqual(componentIDs, want) {
		t.Fatalf("component IDs = %#v, want %#v", componentIDs, want)
	}
}

func countFlightsTaken(process *Importer) *atomic.Int32 {
	taken := &atomic.Int32{}
	process.afterFlightTaken = func() { taken.Add(1) }
	return taken
}

func joinInBackground(t *testing.T, process *Importer, taken *atomic.Int32, repo string) <-chan syncAnswer {
	t.Helper()
	answer := syncProjectInBackground(process, "CORE", repo)
	testwait.Until(t, "the later caller to hold the flight already running", func() (int32, bool) {
		held := taken.Load()
		return held, held >= 2
	})
	return answer
}

func TestACallerAfterTheHeadWasReadIsNotToldTheOlderHead(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	branch.holdBlobs(commitOne)
	process, _, database := twoProcesses(t, branch)
	taken := countFlightsTaken(process)

	beforeThePush := syncInBackground(process)
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	afterThePush := joinInBackground(t, process, taken, archRepo)
	branch.releaseHeld()

	older := waitForSync(t, beforeThePush, "the caller that asked before the push")
	if older.err != nil || older.source.LastCommit == nil || *older.source.LastCommit != commitOne {
		t.Fatalf("the caller that asked before the push answered %+v (err %v); want the row at %s with no error",
			older.source, older.err, commitOne)
	}
	requireSettledAtTheNewerHead(t, database,
		waitForSync(t, afterThePush, "the caller that asked after the push"), commitTwo, infraComponents,
		[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
}

func TestAnOldPushMarkSurvivesAnOverlappingNewRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	reader, _, database, heads := countedProcesses(t, branch)
	startReads(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitOne {
		t.Fatalf("initial read stored %q, want %q", got, commitOne)
	}
	storedOld, release := make(chan struct{}), make(chan struct{})
	var letGo sync.Once
	finish := func() { letGo.Do(func() { close(release) }) }
	defer finish()
	var finished atomic.Int64
	reader.afterRead = func(_ *readClaim, _ error) {
		if finished.Add(1) == 1 {
			close(storedOld)
			<-release
		}
	}
	branch.holdNextHeadLookup()
	if err := handPush(ctx, reader, archRepo, "main"); err != nil {
		t.Fatalf("mark the push whose read will be held: %v", err)
	}
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	var project, repo string
	if err := database.Pool.QueryRow(ctx, `
		update architecture_sources set succeeded_at = null
		where enabled and lower(repo) = lower($1) and branch = $2
		returning project_key, repo
	`, archRepo, "main").Scan(&project, &repo); err != nil || project != "CORE" || repo != archRepo {
		t.Fatalf("old push mark returned %q/%q, %v; want CORE/%s", project, repo, err, archRepo)
	}
	branch.releaseHeld()
	testwait.Receive(t, "the first worker read to finish writing before the follow-up", storedOld)
	var owed, legacyDue bool
	if err := database.Pool.QueryRow(ctx, `select read_owed_at is not null, succeeded_at is null
		from architecture_sources where project_key = 'CORE' and repo = $1`, archRepo).Scan(&owed, &legacyDue); err != nil {
		t.Fatal(err)
	}
	if !owed || !legacyDue {
		t.Errorf("the old-head read erased the committed old push: new debt=%t, legacy due marker=%t", owed, legacyDue)
	}
	finish()
	waitForPushWorkers(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the follow-up stored %q, want %q without new events or timer marks", got, commitTwo)
	}
	if got := heads.heads.Load(); got != 3 {
		t.Errorf("total head reads = %d, want initial, held, and follow-up", got)
	}
	requireNothingOwed(t, database, "the follow-up for the old push")
}

// A read whose write of the import the database refuses keeps its claim (endRead) and stores the
// parts it got under it (keepReadParts). A Refresh from another process 1 second later waits until
// 2 minutes after that claim, which leaves its call 1 second; the read it then claims runs to its
// own read time, past the call's deadline, and stores the import, with no failure recorded. It asks
// GitHub for the head and takes every tree and blob from the parts the failed read kept, where
// main's Refresh reads the notes again, so the two reads cost less than main's.
func TestARefreshAfterAReadTheDatabaseFailedReadsToItsOwnReadTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	paths := &gitHubPaths{next: branch.handler()}
	requests := &allRequests{next: paths}
	holder, refresher, database := twoProcessesSending(t, requests)
	if _, err := holder.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import %s: %v", commitOne, err)
	}
	waitForPushWorkers(t, holder)
	branch.moveHead(commitTwo)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_the_read() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses this write of the read';
		end $$;
		create trigger refuse_the_read before insert on components for each row execute function refuse_the_read();
	`); err != nil {
		t.Fatalf("make the database refuse the import: %v", err)
	}
	type spent struct {
		heads, trees, blobs int64
		sent                receipts
	}
	spentSince := func(heads, trees, blobs int64, before receipts) spent {
		return spent{paths.heads.Load() - heads, paths.trees.Load() - trees, paths.blobs.Load() - blobs, requests.receipts().since(before)}
	}
	heads0, trees0, blobs0, before := paths.heads.Load(), paths.trees.Load(), paths.blobs.Load(), requests.receipts()
	if err := markPush(ctx, holder, archRepo, "main"); err != nil {
		t.Fatalf("mark the source as a push does: %v", err)
	}
	claim, err := holder.claimOwed(ctx)
	if err != nil || claim == nil {
		t.Fatalf("claim the source: %v, %v; want a claim", claim, err)
	}
	var readErr error
	holder.afterRead = func(_ *readClaim, err error) { readErr = err }
	holder.readClaimed(claim)
	holder.afterRead = nil
	if readErr == nil || !strings.Contains(readErr.Error(), "the test refuses this write of the read") {
		t.Fatalf("the read answered %v; want the database's refusal of the import", readErr)
	}
	held := spentSince(heads0, trees0, blobs0, before)
	if _, err := database.Pool.Exec(ctx, `drop function refuse_the_read() cascade`); err != nil {
		t.Fatalf("let the database take the import again: %v", err)
	}

	kept := claimAndMarksOf(t, database)
	start := time.Now()
	deadlines := clocktest.New(start)
	refresher.Clock = deadlines
	heads1, trees1, blobs1, before := paths.heads.Load(), paths.trees.Load(), paths.blobs.Load(), requests.receipts()
	answered := syncInBackground(refresher)
	awaitTheMarkBesideTheClaim(t, database, kept, "the Refresh in the other process")
	deadlines.AwaitArmedAt(t, "the Refresh's call deadline", start.Add(syncTimeout))
	deadlines.Advance(syncTimeout - time.Second)
	branch.holdNextHeadLookup()
	// The kept claim's read time passes: 2 minutes after the claim, 3 minutes before its end.
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set read_claim_until = now() + interval '3 minutes' - interval '1 second'
		where read_claim = $1
	`, kept.claim); err != nil {
		t.Fatalf("pass the kept claim's read time: %v", err)
	}
	branch.waitHeld(t)
	deadlines.Advance(2 * time.Second)
	branch.releaseHeld()
	answer := waitForSync(t, answered, "the Refresh in the other process")
	waitForPushWorkers(t, refresher)
	waitForPushWorkers(t, holder)
	refreshed := spentSince(heads1, trees1, blobs1, before)
	t.Logf("P1_RECEIVES refresh_after_kept_claim holder_heads=%d holder_trees=%d holder_blobs=%d holder_charged=%d holder_total=%d refresh_heads=%d refresh_trees=%d refresh_blobs=%d refresh_charged=%d refresh_total=%d answer_err=%v",
		held.heads, held.trees, held.blobs, held.sent.charged, held.sent.total,
		refreshed.heads, refreshed.trees, refreshed.blobs, refreshed.sent.charged, refreshed.sent.total, answer.err)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
		t.Errorf("the Refresh answered %+v (err %v); want the row at %s", answer.source, answer.err, commitTwo)
	}
	if row := claimedRowOf(t, database); row.failures != 0 || row.lastError != "-" || row.retry != "-" || row.lastCommit != commitTwo {
		t.Errorf("after the Refresh the source holds %+v; want %s, no failure and no retry time", row, commitTwo)
	}
	if held.heads != 1 || refreshed.heads != 1 || refreshed.trees != 0 || refreshed.blobs != 0 || held.trees == 0 || held.blobs == 0 {
		t.Errorf("the failed read sent %+v and the Refresh %+v; want one head lookup each, the notes of %s read by the failed read, and no tree or blob asked for again by the Refresh", held, refreshed, commitTwo)
	}
	requireNothingOwed(t, database, "the Refresh after the read the database failed")
}

// A Refresh in the process whose push read looked the head up, while that read downloads the notes
// of the new commit, waits for the read and then reads the head again: the push's read alone
// downloads the trees and the blobs, and the Refresh answers what it stored.
func TestARefreshAfterAPushReadsItsHeadDownloadsTheNewNotesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	var watch atomic.Bool
	again := make(chan struct{})
	var seen sync.Once
	upstream := fake.handler()
	requests := countedRequests(t, importer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if watch.Load() && strings.Contains(r.URL.Path, "/git/trees/") {
			seen.Do(func() { close(again) })
		}
		upstream.ServeHTTP(w, r)
	}))
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit, fake.files, fake.holdArchBlobs = commitTwo, infraFiles(), true
	taken := countFlightsTaken(importer)
	before, beforeReceipts := countsOf(fake), requests.receipts()
	if err := handPush(ctx, importer, archRepo, "main"); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	fake.blobs.waitHeld(t)
	watch.Store(true)
	refresh := syncInBackground(importer)
	testwait.Eventually(t, "the Refresh to take a flight", func() bool { return taken.Load() > 0 })
	testwait.Quiet(t, "a tree read beside the push's read held at its blobs", again, time.Second,
		"the fake's handlers run independently, so a Refresh that read the notes itself would read a tree here")
	fake.blobs.releaseHeld(t)
	answer := waitForSync(t, refresh, "the Refresh")
	waitForPushWorkers(t, importer)
	made, sent := countsOf(fake).since(before), requests.receipts().since(beforeReceipts)
	t.Logf("P1_RECEIVES refresh_after_head installations=%d heads=%d trees=%d blobs=%d charged=%d total=%d",
		made.installations, made.heads, made.trees, made.blobs, sent.charged, sent.total)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
		t.Fatalf("the Refresh answered %+v (err %v); want the row at %s", answer.source, answer.err, commitTwo)
	}
	if made.trees != 2 || made.blobs != len(infraFiles()) {
		t.Fatalf("a push and a Refresh after its head lookup read %d trees and %d blobs; want 2 and %d, the push's read alone",
			made.trees, made.blobs, len(infraFiles()))
	}
	if got := syncedEvents(t, database); got != 2 {
		t.Fatalf("%d architecture.synced events; want 2, the import and the push's read", got)
	}
	requireNothingOwed(t, database, "the push's read and the Refresh")
}

// gitHubPaths counts the head lookups, tree reads and blob reads that reach next.
type gitHubPaths struct {
	next                http.Handler
	heads, trees, blobs atomic.Int64
}

func (c *gitHubPaths) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.Contains(r.URL.Path, "/commits/"):
		c.heads.Add(1)
	case strings.Contains(r.URL.Path, "/git/trees/"):
		c.trees.Add(1)
	case strings.Contains(r.URL.Path, "/git/blobs/"):
		c.blobs.Add(1)
	}
	c.next.ServeHTTP(w, r)
}

// A push's read held at the blobs of a new commit keeps its claim against a Refresh from any
// process: a Refresh from another process, and then one from the push's process, both wait for
// it, it stores the new commit, and the head is looked up again after it. The notes of the new
// commit download once.
func TestARefreshFromEachProcessDuringAPushReadDownloadsTheNotesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	paths := &gitHubPaths{next: branch.handler()}
	requests := &allRequests{next: paths}
	pusher, other, database := twoProcessesSending(t, requests)
	if _, err := pusher.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import %s: %v", commitOne, err)
	}
	waitForPushWorkers(t, pusher)
	taken := countFlightsTaken(pusher)
	branch.moveHead(commitTwo)
	branch.holdBlobs(commitTwo)
	heads0, trees0, blobs0, before := paths.heads.Load(), paths.trees.Load(), paths.blobs.Load(), requests.receipts()
	if err := handPush(ctx, pusher, archRepo, "main"); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	branch.waitHeld(t)
	held := claimAndMarksOf(t, database)
	fromOther := syncInBackground(other)
	var tookTheClaim bool
	testwait.Eventually(t, "the Refresh in the other process to write its mark", func() bool {
		now := claimAndMarksOf(t, database)
		tookTheClaim = now.claim != held.claim
		return now.marks > held.marks
	})
	joined := taken.Load()
	fromPusher := syncInBackground(pusher)
	testwait.Eventually(t, "the Refresh in the push's process to wait for its read", func() bool { return taken.Load() > joined })
	branch.releaseHeld()
	answers := map[string]syncAnswer{
		"the Refresh in the other process":  waitForSync(t, fromOther, "the Refresh in the other process"),
		"the Refresh in the push's process": waitForSync(t, fromPusher, "the Refresh in the push's process"),
	}
	waitForPushWorkers(t, pusher)
	waitForPushWorkers(t, other)
	heads, trees, blobs := paths.heads.Load()-heads0, paths.trees.Load()-trees0, paths.blobs.Load()-blobs0
	sent := requests.receipts().since(before)
	t.Logf("P1_RECEIVES cross_process_refresh heads=%d trees=%d blobs=%d charged=%d total=%d took_live_claim=%t",
		heads, trees, blobs, sent.charged, sent.total, tookTheClaim)
	if tookTheClaim {
		t.Errorf("the Refresh in the other process took the claim of the push's read held at its blobs; want it to wait for that read")
	}
	for who, answer := range answers {
		if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
			t.Errorf("%s answered %+v (err %v); want the row at %s", who, answer.source, answer.err, commitTwo)
		}
	}
	if trees != 2 || blobs != int64(len(infraFiles())) {
		t.Errorf("the push's read and two Refreshes read %d trees and %d blobs; want 2 and %d, the notes of %s once",
			trees, blobs, len(infraFiles()), commitTwo)
	}
	if heads > 3 {
		t.Errorf("the push's read and two Refreshes made %d head lookups; want at most 3, the push's and one for each Refresh", heads)
	}
	requireNothingOwed(t, database, "the push's read and the Refreshes")
}

// A read that fails on the database writes nothing to its source's row: not the failure, not a
// failed read or a retry time, and not the give-back of its claim. The source keeps its mark, and the
// claim stays until its lease ends: a claim before then takes nothing and asks GitHub nothing, and
// the first claim after it reads the source, with no person's sync. A read that recorded nothing
// covers no push (main's test of a push whose import fails on the database). Each row makes the
// database refuse another write of the read: the write of GitHub's failure, of the installation the
// read resolved again, and of the import.
func TestAPushWhoseReadFailsOnTheDatabaseKeepsItsMarkAndLeavesItsClaimToItsLease(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, refuse string
		change       func(fake *fakeSource)
		want         string
		stored       func(recorded string, source claimedRow) bool
	}{
		{
			name: "the write of GitHub's failure",
			refuse: `create trigger refuse_the_read before update on architecture_sources
				for each row when (new.last_error is not null) execute function refuse_the_read();`,
			change: func(fake *fakeSource) { fake.branchMissing = true },
			want:   commitOne + " and GitHub's refusal of the branch",
			stored: func(recorded string, _ claimedRow) bool { return strings.HasPrefix(recorded, commitOne+" failed: ") },
		},
		{
			name: "the write of the installation the read resolved again",
			refuse: `create trigger refuse_the_read before update on architecture_sources
				for each row when (new.installation_id <> old.installation_id) execute function refuse_the_read();`,
			change: func(fake *fakeSource) { fake.installationID = 99 },
			want:   commitOne + " and installation 99",
			stored: func(recorded string, source claimedRow) bool {
				return recorded == commitOne && source.installation == 99
			},
		},
		{
			name: "the import",
			refuse: `create trigger refuse_the_read before insert on components
				for each row execute function refuse_the_read();`,
			change: func(fake *fakeSource) { fake.commit, fake.files = commitTwo, infraFiles() },
			want:   commitTwo,
			stored: func(recorded string, _ claimedRow) bool { return recorded == commitTwo },
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
				t.Fatalf("import the source: %v", err)
			}
			waitForPushWorkers(t, importer)
			if _, err := database.Pool.Exec(ctx, `
				create function refuse_the_read() returns trigger language plpgsql as $$
				begin
					raise exception 'the test refuses this write of the read';
				end $$;
			`+row.refuse); err != nil {
				t.Fatalf("make the database refuse %s: %v", row.name, err)
			}
			row.change(fake)
			if err := markPush(ctx, importer, archRepo, "main"); err != nil {
				t.Fatalf("mark the source as a push does: %v", err)
			}
			claim, err := importer.claimOwed(ctx)
			if err != nil || claim == nil {
				t.Fatalf("claim the source: %v, %v; want a claim", claim, err)
			}
			claimed := claimedRowOf(t, database)
			if claimed.claim != claim.token || claimed.claimUntil == "-" || !claimed.owed {
				t.Fatalf("after the push's mark and the claim the source holds %+v; want it owed and held by the claim %s", claimed, claim.token)
			}
			var readErr error
			importer.afterRead = func(_ *readClaim, err error) { readErr = err }
			importer.readClaimed(claim)
			importer.afterRead = nil
			if readErr == nil || !strings.Contains(readErr.Error(), "the test refuses this write of the read") {
				t.Fatalf("the read answered %v; want the database's refusal of %s", readErr, row.name)
			}
			if recorded := recordedImport(t, database); recorded != commitOne {
				t.Fatalf("after the push's read failed on the database the source records %s; want %s, the import before the push", recorded, commitOne)
			}
			if got := claimedRowOf(t, database); got != claimed {
				t.Fatalf("after the read failed on the database the source holds %+v; want the row as the claim left it, %+v: the mark kept, the claim left to its lease, no failure, no failed read and no retry time",
					got, claimed)
			}

			before := countsOf(fake)
			drainOwed(t, importer)
			if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
				t.Fatalf("a claim before the failed read's lease ended made %+v GitHub calls; want none", made)
			}
			if got := claimedRowOf(t, database); got != claimed {
				t.Fatalf("after a claim before the failed read's lease ended the source holds %+v; want %+v", got, claimed)
			}

			if _, err := database.Pool.Exec(ctx, `drop function refuse_the_read() cascade`); err != nil {
				t.Fatalf("let the database take the read's writes again: %v", err)
			}
			lapseClaims(t, database)
			before = countsOf(fake)
			drainOwed(t, importer)
			if made := countsOf(fake).since(before); made.installations != 1 || made.heads != 1 {
				t.Fatalf("the first claim after the failed read's lease made %+v GitHub calls; want 1 installation and 1 head lookup: a read that recorded nothing covers no push", made)
			}
			if recorded, source := recordedImport(t, database), claimedRowOf(t, database); !row.stored(recorded, source) {
				t.Fatalf("after the first claim after the lease the source records %s (%+v); want %s", recorded, source, row.want)
			}
			requireNothingOwed(t, database, "the first claim after the failed read's lease")
		})
	}
}

func TestAPersonsSyncIsRefusedWhileTheBackgroundReadItJoinsWaitsForAConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first, database := newImporterFixture(t, &fakeSource{t: t, files: validFiles()})
	if _, err := first.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import the source: %v", err)
	}
	waitForPushWorkers(t, first)
	bounded := storetest.WithConnectionWaits(t, database, connwait.Bounds{First: 50 * time.Millisecond, Later: 50 * time.Millisecond})
	importer := NewImporter(bounded, first.github, first.events)
	testcleanup.Add(t, importer.Close)
	if err := markPush(ctx, importer, archRepo, "main"); err != nil {
		t.Fatalf("mark the source as a push does: %v", err)
	}
	claim, err := importer.claimOwed(ctx)
	if err != nil || claim == nil {
		t.Fatalf("claim the source: %v, %v; want a claim", claim, err)
	}
	release := storetest.HoldConnections(t, bounded.Pool, 0)
	read := make(chan struct{})
	go func() {
		defer close(read)
		importer.readClaimed(claim)
	}()
	testwait.Eventually(t, "the background read to begin", func() bool {
		return importer.ended.backgroundFor(syncKey("CORE", archRepo)) != nil
	})
	accesslog.HandlerOn("/sync", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, err = importer.Sync(r.Context(), "CORE", archRepo)
	}), nil, slog.New(slog.DiscardHandler), nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/sync", nil))
	if _, refused := connwait.Refused(err); !refused {
		t.Errorf("the sync beside a background read that waits for a connection ended with %v, want a refused wait", err)
	}
	release()
	testwait.Receive(t, "the background read to end once a connection is free", read)
	if !claim.stored {
		t.Error("the background read stored nothing once a connection was free")
	}
}

func TestASyncRefusedBeforeItsFirstWriteStoresNothingOfItsSources(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	first, database := newImporterFixture(t, fake)
	addSource(t, database, fake, "legion/second", commitOne, validFiles())
	bounded := storetest.WithConnectionWaits(t, database, connwait.Bounds{First: 500 * time.Millisecond, Later: 500 * time.Millisecond})
	importer := NewImporter(bounded, first.github, first.events)
	testcleanup.Add(t, importer.Close)
	var release func()
	begun := 0
	importer.AfterCalledAtForTest(func() {
		if begun++; begun == 1 {
			release = storetest.HoldConnections(t, bounded.Pool, 0)
		}
	})
	var err error
	accesslog.HandlerOn("/sync", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, err = importer.SyncProject(r.Context(), "CORE")
	}), nil, slog.New(slog.DiscardHandler), nil).
		ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodPost, "/sync", nil))
	if refusal, refused := connwait.Refused(err); !refused || !refusal.Later {
		t.Errorf("the sync whose import got no connection for its first write ended with %v, want a refused later wait", err)
	}
	if begun != 1 {
		t.Errorf("the refused sync began %d imports, want 1", begun)
	}
	release()
	waitForPushWorkers(t, importer)
	var written int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from architecture_sources where read_marks > 0 or read_owed_at is not null or last_sync_at is not null
	`).Scan(&written); err != nil {
		t.Fatalf("read the sources: %v", err)
	}
	if written != 0 {
		t.Errorf("%d sources were written once a connection was free, after their request was told that nothing is stored", written)
	}
}
