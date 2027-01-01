//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func appendSpecVersion(t *testing.T, database *store.Store, key string, number int, markdown string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select id, $2, $3, '[]' from artifacts where issue_key = $1 and is_primary
	`, key, number, markdown); err != nil {
		t.Fatalf("write version %d of %s: %v", number, key, err)
	}
}

func awaitCounted(t *testing.T, database *store.Store, key string, done, total, version int) {
	t.Helper()
	testwait.Until(t, key+" to be counted", func() (int, bool) {
		_, _, counted := taskCount(t, database, key)
		return counted, counted == version
	})
	requireCounted(t, database, key, done, total, version)
}

func requireUncounted(t *testing.T, database *store.Store, key string) {
	t.Helper()
	if done, total, version := taskCount(t, database, key); version != -1 {
		t.Fatalf("%s counted %d/%d at version %d; want no count", key, done, total, version)
	}
	if !taskDrift(t, database, key) {
		t.Fatalf("%s holds no count and is not drift", key)
	}
}

func newTaskProgressServiceOn(t *testing.T, database *store.Store) (*Service, *clocktest.Fake) {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
	_, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service, fake
}

type taskProgressLoop struct {
	service    *Service
	owed       chan struct{}
	membership chan struct{}
	cancel     context.CancelFunc
	done       chan struct{}
}

func runTaskProgressLoop(t *testing.T, service *Service) *taskProgressLoop {
	t.Helper()
	return runTaskProgressLoopIn(t, context.Background(), service)
}

func runTaskProgressLoopIn(t *testing.T, parent context.Context, service *Service) *taskProgressLoop {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	loop := &taskProgressLoop{
		service: service, owed: make(chan struct{}, 1), membership: make(chan struct{}, 1),
		cancel: cancel, done: make(chan struct{}),
	}
	go func() {
		defer close(loop.done)
		service.RunTaskProgressReconciliation(ctx, loop.owed, loop.membership)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-loop.done
	})
	return loop
}

func taskProgressWakes(hub *hubtest.Hub) (owed, membership <-chan struct{}) {
	return hub.Wake(TaskProgressOwedChannel), hub.Wake(processes.MembershipChannel)
}

func runServedTaskProgress(t *testing.T, service *Service, owed, membership <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		service.RunTaskProgressReconciliation(ctx, owed, membership)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-done
	})
}

func (l *taskProgressLoop) awaitRounds(t *testing.T, n int, what string) {
	t.Helper()
	testwait.Until(t, what, func() (readOrError[int], bool) {
		state, err := l.service.ReadTaskProgressWorker()
		return readOrError[int]{Read: state.Rounds, Err: err}, err == nil && state.Rounds >= n
	})
}

func (l *taskProgressLoop) awaitNoDriftLeft(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		state := readWorker(t, l.service)
		return workerShape(state), state.LastRound != nil && !state.LastRound.DriftLeft
	})
}

func (l *taskProgressLoop) wake() {
	select {
	case l.owed <- struct{}{}:
	default:
	}
}

func (l *taskProgressLoop) stop(t *testing.T) {
	t.Helper()
	l.cancel()
	testwait.Receive(t, "the loop to return once its context ended", l.done)
}

type loopWait struct {
	at     time.Time
	ok     bool
	rounds int
}

func recordWaits(service *Service, waits chan<- loopWait) func(time.Time, bool) {
	return func(at time.Time, ok bool) {
		state, _ := service.ReadTaskProgressWorker()
		select {
		case waits <- loopWait{at: at, ok: ok, rounds: state.Rounds}:
		default:
		}
	}
}

func awaitRest(t *testing.T, waits <-chan loopWait, what string) loopWait {
	t.Helper()
	for {
		if wait := testwait.Receive(t, what, waits); !wait.ok {
			return wait
		}
	}
}

// A count an earlier build writes late - of the latest version, which it wrote with no count, after
// this build had counted and stamped the version before it - leaves the stamp on that earlier
// version, so the count is drift although it names the latest version. The version's commit owed
// the issue, and the earlier build's count leaves it owed: the loop, at rest until it is woken,
// counts it again on its wake and deletes the owed row.
func TestTaskProgressCountsALateOldCountOnItsWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	service, _ := hookedTaskProgressService(t, database, Deps{})
	loop := runTaskProgressLoop(t, service)
	loop.awaitRounds(t, 1, "the loop to end its boot round")
	requireCounted(t, database, key, 1, 2, 1)
	requireTaskOwed(t, database, "after the boot round,")

	appendSpecVersion(t, database, key, 2, headingBox)
	storeCount(t, database, key, 2, 3, 2)
	if !taskDrift(t, database, key) {
		t.Fatal("a count of the latest version whose stamp names the version before it is not drift")
	}
	requireTaskOwed(t, database, "after the earlier build's version and its late count,", key)
	if rounds := readWorker(t, service).Rounds; rounds != 1 {
		t.Fatalf("the loop ended %d rounds with no wake, want one", rounds)
	}
	loop.wake()
	loop.awaitRounds(t, 2, "the loop to end the round its wake ran")
	requireCounted(t, database, key, 1, 2, 2)
	requireTaskOwed(t, database, "after the round the wake ran,")
}

// The reconciliation counts on boot. Drift written after that must survive both a ten-minute
// jump on the injected clock and the first minute of Go time: the old worker used a real
// time.NewTicker and would recount both issues. Run the worker inside synctest so that ticker
// would still fire, without waiting a minute on the wall clock.
func TestTaskProgressRunsNoRoundAfterItsBootRound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	late := seedUncountedIssue(t, database, 1, oneOfTwo)
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}

	if conn, err := traced.Pool.AcquireJudged(context.Background()); err != nil {
		t.Fatalf("open the traced connection: %v", err)
	} else {
		conn.Release()
	}

	bounds := publishBoundsOff(testwait.UntilGiveUp(t))
	synctest.Test(t, func(t *testing.T) {
		fake := clocktest.New(time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC))
		_, logger := testLogger(slog.LevelInfo)
		service := New(Deps{Store: traced, Events: events.NewBroker(), Settle: time.Hour, Logger: logger, TestHooks: true, Clock: fake})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		var waited, armed bool
		service.taskProgressTest = &taskProgressTest{bounds: bounds, taskProgressSeams: taskProgressSeams{waiting: func(_ time.Time, ok bool) {
			if state, _ := service.ReadTaskProgressWorker(); state.Rounds == 0 {
				return
			}
			waited = true
			armed = armed || ok
		}}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go service.RunTaskProgressReconciliation(ctx, nil, nil)
		synctest.Wait()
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
		time.Sleep(time.Minute + 5*time.Second)
		synctest.Wait()
		if made := counter.Count() - before; made != 0 {
			t.Errorf("the reconciliation made %d statements after its boot round, want none", made)
		}
		if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:no drift"; got != want {
			t.Errorf("after the span the worker reads %s, want %s: a round ran after the boot round", got, want)
		}
		if !waited || armed {
			t.Errorf("after the boot round the worker waited=%t, armed a timer=%t; want a wait with no timer", waited, armed)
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
	})
}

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

	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "- [x] d\n"}}, alice, nil); err != nil {
		t.Fatalf("add a task item: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	settled := latest()
	if settled <= written.Version.Number {
		t.Fatalf("the settlement wrote no version past %d", written.Version.Number)
	}
	requireCounted(t, database, "DOC-1", 3, 4, settled)

	var abandoned atomic.Bool
	service.afterSettleVersionWrite = func(room string) error {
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
	service.afterSettleVersionWrite = nil
	settleCurrentGeneration(t, service, artifactID)
	requireCounted(t, database, "DOC-1", 3, 5, latest())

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

// An owed issue whose owner lock a writer holds through the boot round - its pass's own retries
// included - stays owed, and the round ends with drift left and a due time. The writer then lets
// go and writes nothing, which no notification announces: the pass at that due time counts the
// issue and deletes its owed row, with no wake. The loop then rests and runs on: it returns only
// when its context ends, since it runs for the life of the service.
func TestAnOwedIssueAWriterHoldsIsCountedOnceItsLockFrees(t *testing.T) {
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
	if err := store.LockOwner(ctx, writer, store.IssueOwner(held)); err != nil {
		t.Fatalf("hold %s: %v", held, err)
	}
	fake := clocktest.New(time.Now())
	service, _ := hookedTaskProgressService(t, database, Deps{Clock: fake, NoCompactionQueue: true})

	loop := runTaskProgressLoop(t, service)
	stepPassRetries(t, fake)
	loop.awaitRounds(t, 1, "the boot round to end with the held issue left")
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=1 last=1:boot:drift left"; got != want {
		t.Fatalf("after the boot round the worker reads %s, want %s", got, want)
	}
	requireCounted(t, database, free, 1, 2, 1)
	requireUncounted(t, database, held)
	requireTaskOwed(t, database, "while the writer holds it,", held)

	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	fake.AwaitArmedAt(t, "the due time the boot round asked for", fake.Now().Add(taskProgressRetryFirst))
	fake.Advance(taskProgressRetryFirst)
	awaitCounted(t, database, held, 2, 3, 1)
	requireTaskOwed(t, database, "once the held issue is counted,")
	loop.awaitRounds(t, 2, "the loop to end the round its due time ran")
	loop.stop(t)
}

func stepPassRetries(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	for retry := 1; retry <= taskProgressPassRetries; retry++ {
		wait := taskProgressPassBackoff.Ceiling(retry)
		fake.AwaitArmedAt(t, fmt.Sprintf("the pass's wait before its retry %d", retry), fake.Now().Add(wait))
		fake.Advance(wait)
	}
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
	rig.test.bounds = publishBoundsOff(taskProgressLimits.transaction)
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
	rig.requireFirstPublishCommitted(t)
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

func (r *lifetimeRig) requireFirstPublishCommitted(t *testing.T) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, record := range r.records {
		if record.phase == "publish" {
			if record.err != nil {
				t.Fatalf("the first publish ended with %v, want it committed", record.err)
			}
			return
		}
	}
	t.Fatal("the worker recorded no publish before its next batch")
}

// Every wait of the loop ends with its context, and none of them holds a transaction or an owner
// lock: the wait for the retry of an issue a writer held - an hour here, past any bound of the
// test - and the rest after a round that left nothing owed.
func TestTaskProgressCancellationReleasesItsWait(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	held := lockstep.HoldOwner(t, database, &lockstep.Hold{Name: keys[0] + "'s owner lock"}, store.IssueOwner(keys[0]))
	fake := clocktest.New(time.Now())
	rig := newLifetimeRigOn(t, database, fake)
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
	stepPassRetries(t, fake)
	retrying.awaitRounds(t, 1, "the boot round to give up on the held issue")
	requireHoldsNothing("while the loop waits for its retry")
	retrying.stop(t)
	requireUncounted(t, database, keys[0])
	requireCounted(t, database, keys[1], 2, 3, 1)

	held.Release()
	resting := runTaskProgressLoop(t, rig.service)
	resting.awaitRounds(t, 2, "the second loop to end its boot round")
	requireCounted(t, database, keys[0], 1, 2, 1)
	requireHoldsNothing("while the loop rests")
	resting.stop(t)
	rig.requireEndedInTime(t, "a cancelled retry wait and a cancelled rest")
}

// A count the snapshot took is discarded where, by the publish, the issue's version moved under
// a writer that counted it or another writer counted the version the snapshot read: the publish
// writes neither issue, and leaves each count and stamp as its writer wrote it.
func TestTaskProgressDiscardsACountForAChangedVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	keys := seedUncountedIssues(t, database, oneOfTwo, twoOfThree)
	moved, recounted := keys[0], keys[1]
	service, _ := taskProgressService(t, database)
	count := newParkOnce(t)
	var mu sync.Mutex
	var publishes []taskProgressTransaction
	service.taskProgressTest = &taskProgressTest{bounds: publishBoundsOff(testwait.UntilGiveUp(t)), taskProgressSeams: taskProgressSeams{
		inCount: func(context.Context, []string) { count.park(0) },
		afterTransaction: func(record taskProgressTransaction) {
			if record.phase == "publish" {
				mu.Lock()
				publishes = append(publishes, record)
				mu.Unlock()
			}
		},
	}}
	write := func(key string, version int, markdown string) {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := store.LockOwner(ctx, tx, store.IssueOwner(key)); err != nil {
			t.Fatalf("lock %s: %v", key, err)
		}
		spec := primaryDocumentOf(t, database, key)
		if version > 1 {
			if _, err := tx.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`, spec, version, markdown); err != nil {
				t.Fatalf("write version %d of %s: %v", version, key, err)
			}
		}
		if err := RecordTaskProgress(ctx, tx, spec, taskTreeOf(t, markdown)); err != nil {
			t.Fatalf("record the count of %s: %v", key, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	returned := reconcileInTheBackground(t, service)
	testwait.Receive(t, "the batch to park in its count phase", count.parked)
	write(moved, 2, threeOfAll)
	write(recounted, 1, twoOfThree)
	writers := map[string][2]string{}
	for _, key := range keys {
		writers[key] = [2]string{
			rowXmin(t, database, "issues", "key", key),
			rowXmin(t, database, "issue_task_progress_rules", "issue_key", key),
		}
	}
	count.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift once both writers had counted")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(publishes) != 1 || publishes[0].err != nil {
		t.Fatalf("the pass published %+v, want one successful publish", publishes)
	}
	requireCounted(t, database, moved, 3, 3, 2)
	requireCounted(t, database, recounted, 2, 3, 1)
	for _, key := range keys {
		after := [2]string{
			rowXmin(t, database, "issues", "key", key),
			rowXmin(t, database, "issue_task_progress_rules", "issue_key", key),
		}
		if after != writers[key] {
			t.Errorf("%s's issue row and stamp were last written by %v, want its writer's %v", key, after, writers[key])
		}
	}
}
