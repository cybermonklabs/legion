//go:build testhooks

package architecture

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	receiveBeforeTheDeadline(t, "the starter's flight to end",
		rig.process.syncs.DoChan(syncKey("CORE", archRepo), func() (any, error) { return nil, nil }))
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

// A push whose import records a refusal of the notes is covered by that import, also when the
// importer begins to close as the import ends: the process names no push as uncovered, and the
// source is not due, since that import's record of the refusal clears the push's mark.
//
//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault, through capturePushLogs).
func TestAPushWhoseImportRefusesTheNotesAsTheImporterClosesIsCovered(t *testing.T) {
	fake := &fakeSource{t: t, files: unparsableFiles()}
	importer, database := newImporterFixture(t, fake)
	holdPushIntake(t, database, false)
	importer.afterPushSync = importer.abandon
	logged := capturePushLogs(t)

	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, "duplicate component id") {
		t.Fatalf("after the push the source records %s; want the parse failure", recorded)
	}
	if uncovered := logged.Lines(pushesUncoveredMessage); uncovered != "" {
		t.Fatalf("the log names pushes no import covered; want none, since the import that refused the notes covered the push:\n%s", uncovered)
	}
	sources, err := importer.scheduledSources(context.Background())
	if err != nil || len(sources) != 1 || sources[0].due {
		t.Fatalf("after the push the schedule is %+v (err %v); want the source not due, since its import covered the push", sources, err)
	}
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
			earlier := beginHolder(t, window.database)
			if _, err := earlier.Exec(t.Context(), `select 1 from architecture_sources where project_key = 'CORE' for update`); err != nil {
				t.Fatalf("lock the source as the earlier build does: %v", err)
			}
			answered := window.start(t.Context(), window.sync)
			testwait.Until(t, "the import to wait for its source", func() (int, bool) {
				waiting := window.importer.store.Pool.WritersInMemoryForTest()
				return waiting, waiting == 1
			})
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
	projectionB := storetest.NewRunningStatements(store.OwnerLockStatement)
	a, b := NewImporter(database, client, events.NewBroker()), NewImporter(storetest.TracedStore(t, database, projectionB), client, events.NewBroker())
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	held := make(chan pgx.Tx, 1)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var dropped atomic.Int64
	var locks atomic.Int32
	for _, process := range []*Importer{a, b} {
		process.afterFailureSuperseded = func() { dropped.Add(1) }
		process.afterSourcesLocked = func(tx pgx.Tx) {
			if locks.Add(1) == 1 {
				held <- tx
			}
			<-release
		}
	}

	answeredA := syncInBackground(a)
	holder := testwait.Receive(t, "process A's projection to hold the project's lock", held)
	answeredB := syncInBackground(b)
	met := testwait.Until(t, "process B's projection to queue behind A's lock of the project (what was last read)", func() (string, bool) {
		select {
		case answer := <-answeredB:
			t.Fatalf("process B's sync answered %+v (err %v) while A held the project's lock; want it queued behind that lock",
				answer.source, answer.err)
		default:
		}
		if locks.Load() >= 2 {
			t.Fatalf("process B's projection passed the project's lock while A held it: the projection takes no lock")
		}
		pid, queued, err := storetest.RunningQueuedBehind(ctx, holder, projectionB)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			return fmt.Sprintf("B's projection's backend %d queued behind A's lock", pid), true
		}
		return fmt.Sprintf("B's projection runs its lock of the project on backends %v, none queued behind A's lock", projectionB.Backends()), false
	})
	t.Logf("as A held the project's lock: %s", met)
	letGo()
	answerA := waitForSync(t, answeredA, "process A's sync")
	answerB := waitForSync(t, answeredB, "process B's sync")
	if answerA.err != nil || answerB.err != nil {
		t.Fatalf("process A answered err %v, process B err %v; want both syncs to succeed", answerA.err, answerB.err)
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
	if got := dropped.Load(); got != 0 {
		t.Fatalf("%d failures were dropped as superseded: a projection failed under a sync the other process committed, which the project's lock is there to prevent; want none", got)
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
