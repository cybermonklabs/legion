//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"log/slog"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every production writer of a count writes its stamp in the same statement, so the version, the
// count and the stamp commit together, and a transaction that rolls back commits none of them: an
// upload's or a create's write of a document's text, queued after its version (WriteDocumentText,
// RecordTaskProgress of the tree it stored); a settlement's version (writeVersionTx,
// RecordTaskProgress); and the count a caller records in a transaction of its own after inserting
// the version row itself (RecordTaskProgress of that version's tree, as the seed hook records it).
// A document that is no issue's primary records nothing.
func TestTaskProgressCountsAndRuleCommitTogether(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	artifactID := createIssueDocument(t, database, 1, noneOfOne)
	if _, err := database.Pool.Exec(ctx, `update artifacts set is_primary = true where id = $1`, artifactID); err != nil {
		t.Fatalf("make the document DOC-1's spec: %v", err)
	}
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, noneOfOne)
	latest := func() int {
		t.Helper()
		var number int
		if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
			t.Fatalf("read the spec's latest version: %v", err)
		}
		return number
	}

	// The write of a document's text, which queues the count after its own version.
	var written WrittenText
	precondition := liveDocumentToken(t, service, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		written, err = WriteDocumentText(ctx, service, artifactID, twoOfThree, alice, nil, false, precondition)
		return err
	}); err != nil {
		t.Fatalf("write the spec's text: %v", err)
	}
	if written.Version.Number != latest() {
		t.Fatalf("the write stored version %d, and the spec's latest is %d", written.Version.Number, latest())
	}
	requireCounted(t, database, "DOC-1", 2, 3, written.Version.Number)

	// The same write rolled back: no version, and the count and its stamp as they were.
	errAbandoned := errors.New("the test abandons the write")
	precondition = liveDocumentToken(t, service, artifactID)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := WriteDocumentText(ctx, service, artifactID, noneOfOne, alice, nil, false, precondition); err != nil {
			return err
		}
		return errAbandoned
	}); !errors.Is(err, errAbandoned) {
		t.Fatalf("the abandoned write answered %v, want the test's own error", err)
	}
	if number := latest(); number != written.Version.Number {
		t.Fatalf("the abandoned write left version %d, want %d", number, written.Version.Number)
	}
	requireCounted(t, database, "DOC-1", 2, 3, written.Version.Number)

	// A settlement's version, with a box the edit adds.
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "- [x] d\n"}}, alice, nil); err != nil {
		t.Fatalf("add a task item: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	settled := latest()
	if settled <= written.Version.Number {
		t.Fatalf("the settlement wrote no version past %d", written.Version.Number)
	}
	requireCounted(t, database, "DOC-1", 3, 4, settled)

	// A settlement that fails after its version write rolls the version, the count and the
	// stamp back together.
	var abandoned atomic.Bool
	service.settleSeams.afterSettleVersionWrite = func(room string) error {
		if room == artifactID && abandoned.CompareAndSwap(false, true) {
			return errAbandoned
		}
		return nil
	}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "- [ ] e\n"}}, alice, nil); err != nil {
		t.Fatalf("add another task item: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	if !abandoned.Load() {
		t.Fatal("the settlement never reached the window after its version write")
	}
	if number := latest(); number != settled {
		t.Fatalf("the abandoned settlement left version %d, want %d", number, settled)
	}
	requireCounted(t, database, "DOC-1", 3, 4, settled)
	service.settleSeams.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireCounted(t, database, "DOC-1", 3, 5, latest())

	// A caller that inserts the version row itself and records the count of its tree, in one
	// transaction under the issue's owner lock: rolled back, then committed.
	key := seedUncountedIssue(t, database, 1, noneOfOne)
	spec := primaryDocumentOf(t, database, key)
	record := func(commit bool) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
			t.Fatalf("lock %s: %v", key, err)
		}
		if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 2, $2, '[]')`, spec, threeOfAll); err != nil {
			t.Fatalf("write version 2 of %s: %v", key, err)
		}
		if err := RecordTaskProgress(ctx, tx, spec, taskTreeOf(t, threeOfAll)); err != nil {
			t.Fatalf("record the count of %s: %v", key, err)
		}
		var inside string
		if err := tx.QueryRow(ctx, `
			select i.tasks_done || '/' || i.tasks_total || '@' || i.tasks_version || ' ' || r.counted_version || ' ' || r.rule
			from issues i join issue_task_progress_rules r on r.issue_key = i.key where i.key = $1
		`, key).Scan(&inside); err != nil {
			t.Fatalf("read the count inside its transaction: %v", err)
		}
		if want := "3/3@2 2 " + TaskProgressRule; inside != want {
			t.Fatalf("inside its transaction %s counts %q, want %q", key, inside, want)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	record(false)
	requireUncounted(t, database, key)
	if stamped, rule := taskStamp(t, database, key); stamped != -1 {
		t.Fatalf("a rolled back count left a stamp of version %d by %q", stamped, rule)
	}
	record(true)
	requireCounted(t, database, key, 3, 3, 2)

	// A document that is no issue's primary owns no issue row: its count records nothing.
	other := createIssueDocument(t, database, 2, threeOfAll)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := RecordTaskProgress(ctx, tx, other, taskTreeOf(t, threeOfAll)); err != nil {
		t.Fatalf("record the count of a document that is no spec: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if done, total, version := taskCount(t, database, "DOC-2"); version != -1 {
		t.Fatalf("DOC-2, whose document is no spec, counted %d/%d at version %d", done, total, version)
	}
	if stamped, _ := taskStamp(t, database, "DOC-2"); stamped != -1 {
		t.Fatalf("DOC-2, whose document is no spec, holds a stamp of version %d", stamped)
	}
}

// noneOfOne is a task list of one item, unchecked: this build's reader counts it none of one.
const noneOfOne = "- [ ] a\n"

// appendSpecVersion writes version number of issue key's primary document, holding markdown, and
// nothing else: the version write of a build that records no count, or an earlier build's.
func appendSpecVersion(t *testing.T, database *store.Store, key string, number int, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, $2, $3, '[]' from artifacts where issue_key = $1 and is_primary
	`, key, number, markdown); err != nil {
		t.Fatalf("write version %d of %s: %v", number, key, err)
	}
}

// awaitCounted waits until issue key holds a count at version, then requires it is done of total
// at that version (requireCounted).
func awaitCounted(t *testing.T, database *store.Store, key string, done, total, version int) {
	t.Helper()
	testwait.Until(t, key+" to be counted", func() (int, bool) {
		_, _, counted := taskCount(t, database, key)
		return counted, counted == version
	})
	requireCounted(t, database, key, done, total, version)
}

// requireUncounted fails unless issue key holds no count and is drift.
func requireUncounted(t *testing.T, database *store.Store, key string) {
	t.Helper()
	if done, total, version := taskCount(t, database, key); version != -1 {
		t.Fatalf("%s counted %d/%d at version %d; want no count", key, done, total, version)
	}
	if !taskDrift(t, database, key) {
		t.Fatalf("%s holds no count and is not drift", key)
	}
}

// taskProgressLoop is a service's reconciliation (RunTaskProgressReconciliation), run as a server
// runs it: its boot round, then its rest until its context ends. The test hooks' worker counts the
// rounds it has ended.
type taskProgressLoop struct {
	service *Service
	cancel  context.CancelFunc
	done    chan struct{}
}

// runTaskProgressLoop starts service's reconciliation and stops it when the test ends.
func runTaskProgressLoop(t *testing.T, service *Service) *taskProgressLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	loop := &taskProgressLoop{service: service, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(loop.done)
		service.RunTaskProgressReconciliation(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-loop.done
	})
	return loop
}

// stop cancels the loop's context and waits for it to return.
func (l *taskProgressLoop) stop(t *testing.T) {
	t.Helper()
	l.cancel()
	testwait.Receive(t, "the loop to return once its context ended", l.done)
}

// awaitRounds waits until the worker has ended n rounds.
func (l *taskProgressLoop) awaitRounds(t *testing.T, n int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		rounds := readWorker(t, l.service).Rounds
		return rounds, rounds >= n
	})
}

// perMinuteTaskProgressTick is the period of the round main ran every minute after the boot round
// before this build, which does not run it: main's reconciliation ticked on a time.NewTicker of a
// minute, created as it started, on the real clock and not on Deps.Clock.
const perMinuteTaskProgressTick = time.Minute

// The reconciliation runs its boot round and then no round, however much time passes. Once the
// boot round has counted the issue there is, two counts are made drift that main's per-minute
// round would count again and no writer of this build stamps: an earlier build's late count, of a
// version 2 written with no count, which stamps nothing, so the stamp still names version 1; and
// a second issue's count with no stamp, as an earlier build's boot pass or the offline seed on an
// older schema writes one. The service's clock (Deps.Clock) then moves ten minutes on, past any
// wait the reconciliation could arm on it, and the test holds the real clock past the first tick
// main's ticker would make, a minute after the reconciliation started, and a margin. Over all of
// that the reconciliation makes no statement and ends no second round, both counts stay drift as
// they were written, and the worker names the boot round as its last and no maintenance period.
//
// Negative control: with RunTaskProgressReconciliation ticking every perMinuteTaskProgressTick
// after its boot round, as main's did, the first tick's round counts both issues again inside the
// span, and this test fails on its statements, its rounds and both counts.
func TestTaskProgressRunsNoRoundAfterItsBootRound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	late := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, counter, fake := tracedTaskProgressService(t, database)

	started := time.Now()
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the reconciliation to end its boot round")
	requireCounted(t, database, late, 1, 2, 1)

	appendSpecVersion(t, database, late, 2, headingBox)
	storeCount(t, database, late, 2, 3, 2)
	unstamped := seedUncountedIssue(t, database, 2, headingBox)
	storeCount(t, database, unstamped, 2, 3, 1)
	for _, key := range []string{late, unstamped} {
		if !taskDrift(t, database, key) {
			t.Fatalf("%s's count, which no stamp of this rule vouches for, is not drift", key)
		}
	}

	before := counter.Count()
	fake.Advance(10 * time.Minute)
	testwait.Span(t, time.Until(started.Add(perMinuteTaskProgressTick+5*time.Second)),
		"no round leaves a state to wait on; main's ticker ran on the real clock, which neither "+
			"Deps.Clock nor synctest.Wait reaches, the reconciliation talking to Postgres; and no later "+
			"action of the test shows a round that was not run")
	if made := counter.Count() - before; made != 0 {
		t.Errorf("the reconciliation made %d statements after its boot round, over ten minutes of its clock and %v of the real one, want none",
			made, time.Since(started).Round(time.Second))
	}
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
		t.Errorf("after the span the worker reads %s, want %s: a round ran after the boot round", got, want)
	}
	if maintenance := readWorker(t, service).Maintenance; maintenance != "" {
		t.Errorf("the worker names maintenance period %q, want none", maintenance)
	}
	for _, count := range []struct {
		key                  string
		done, total, version int
	}{{late, 2, 3, 2}, {unstamped, 2, 3, 1}} {
		if done, total, version := taskCount(t, database, count.key); [3]int{done, total, version} != [3]int{count.done, count.total, count.version} {
			t.Errorf("%s counted %d/%d at version %d after the span, want the drift as written, %d/%d at version %d",
				count.key, done, total, version, count.done, count.total, count.version)
		}
		if !taskDrift(t, database, count.key) {
			t.Errorf("%s is no longer drift after the span: a round counted it again", count.key)
		}
	}
}

// A row another writer holds through the boot round's first pass - that pass's own retries
// included - is left to the round's retries after it, and the first of those after the writer
// lets go counts it. The reconciliation then comes to rest: it returns only when its context ends,
// since it runs for the life of the service.
func TestTaskProgressLockedThroughTheBootPassIsCountedByARetry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	free := seedUncountedIssue(t, database, 1, oneOfTwo)
	held := seedUncountedIssue(t, database, 2, twoOfThree)
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.Background()) }()
	// The pass tries each issue's owner lock rather than its row (store.TryLockOwners), so a
	// writer holds an issue out of a pass by holding that lock, as every writer of the issue does.
	if err := store.LockOwner(ctx, writer, store.IssueOwner(held)); err != nil {
		t.Fatalf("hold %s: %v", held, err)
	}
	service, logs := hookedTaskProgressService(t, database, Deps{})

	loop := runTaskProgressLoop(t, service)
	waitFor(t, 20*time.Second, "the boot pass to give up on the held row", func() bool {
		return strings.Contains(logs.String(), "issue task progress reconciliation pass left drift")
	})
	requireCounted(t, database, free, 1, 2, 1)
	if _, _, version := taskCount(t, database, held); version != -1 {
		t.Fatalf("%s counted at version %d while held; want no count", held, version)
	}
	if rounds := readWorker(t, service).Rounds; rounds != 0 {
		t.Fatalf("the loop ended %d rounds with a held row still uncounted, want its round still retrying", rounds)
	}

	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	awaitCounted(t, database, held, 2, 3, 1)
	loop.awaitRounds(t, 1, "the loop to end its round once no drift was left")
	loop.stop(t)
}

// Every wait of the reconciliation ends with its context, and none of them holds a transaction or
// an owner lock: the wait for the boot round's retry, which a held issue starts - an hour here,
// past any bound of the test - and the rest after the boot round.
func TestTaskProgressCancellationReleasesItsWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	held := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: keys[0] + "'s owner lock"}, store.IssueOwner(keys[0]))
	rig := newLifetimeRig(t, database)
	requireHoldsNothing := func(what string) {
		t.Helper()
		var open, locks int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(*) from pg_stat_activity
			        where datname = current_database() and application_name = $1 and xact_start is not null),
			       (select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
			        where l.database = (select oid from pg_database where datname = current_database())
			          and a.application_name = $1 and l.locktype = 'advisory')
		`, workerApplication).Scan(&open, &locks); err != nil {
			t.Fatalf("read what the worker holds %s: %v", what, err)
		}
		if open != 0 || locks != 0 {
			t.Fatalf("%s the worker holds %d transactions and %d advisory locks, want none", what, open, locks)
		}
	}

	rig.test.firstRetry = time.Hour
	retrying := runTaskProgressLoop(t, rig.service)
	waitFor(t, 20*time.Second, "the round's first pass to give up on the held issue", func() bool {
		return strings.Contains(rig.logs.String(), "issue task progress reconciliation pass left drift")
	})
	requireHoldsNothing("while the round waits for its retry")
	retrying.stop(t)
	requireUncounted(t, database, keys[0])
	requireCounted(t, database, keys[1], 2, 3, 1)

	held.Release()
	resting := runTaskProgressLoop(t, rig.service)
	resting.awaitRounds(t, 1, "the loop to end its boot round")
	requireCounted(t, database, keys[0], 1, 2, 1)
	requireHoldsNothing("while the loop rests")
	resting.stop(t)
	rig.requireEndedInTime(t, "a cancelled retry wait and a cancelled rest")
}

// tracedTaskProgressService is a document service with the test hooks on a pool of database's
// own, every statement of which the counter it answers counts, and on the fake clock it answers
// (Deps.Clock), shut down when the test ends. Only the service is given that pool, so every
// statement counted is the service's.
func tracedTaskProgressService(t *testing.T, database *store.Store) (*Service, *storetest.StatementCounter, *clocktest.Fake) {
	t.Helper()
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: TestHooks{Enabled: true}, Clock: fake})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	return service, counter, fake
}

// A batch's count phase holds nothing: while it counts - parked there, as a parse that takes long
// would hold it - its backends hold no transaction and no advisory lock. A version written in the
// meanwhile makes the count it took stale, and the publish discards it: the issue's count stays
// drift, and the pass counts the new version.
func TestTaskProgressParsingHoldsNoTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	moved, kept := keys[0], keys[1]
	rig := newLifetimeRig(t, database)
	count, nextCount := newParkOnce(t), newParkOnce(t)
	calls := 0
	rig.test.inCount = func(context.Context, []string) {
		calls++
		switch calls {
		case 1:
			count.park(0)
		case 2:
			nextCount.park(0)
		}
	}

	returned := reconcileInTheBackground(t, rig.service)
	testwait.Receive(t, "the batch to park in its count phase", count.parked)
	var open, advisory int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from pg_stat_activity
		        where datname = current_database() and application_name = $1 and xact_start is not null),
		       (select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
		        where l.locktype = 'advisory' and l.database = (select oid from pg_database where datname = current_database())
		          and a.application_name = $1)
	`, workerApplication).Scan(&open, &advisory); err != nil {
		t.Fatalf("read what the worker holds while it counts: %v", err)
	}
	if open != 0 || advisory != 0 {
		t.Fatalf("while it counts the worker holds %d transactions and %d advisory locks, want none", open, advisory)
	}
	appendSpecVersion(t, database, moved, 2, threeOfAll)
	count.free()
	testwait.Receive(t, "the next batch to park after the first publish", nextCount.parked)
	requireUncounted(t, database, moved)
	requireCounted(t, database, kept, 2, 3, 1)
	nextCount.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift once nothing was held")
	}

	rig.requireEndedInTime(t, "a parked count")
	requireCounted(t, database, moved, 3, 3, 2)
	requireCounted(t, database, kept, 2, 3, 1)
}
