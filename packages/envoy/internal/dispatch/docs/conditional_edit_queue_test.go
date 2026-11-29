package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The cap on a document's queued conditional edits holds across envoy-dispatch processes (plan D9,
// migration 20261101181502): each process writes how many it has admitted to
// doc_conditional_edit_queue, and an admission sums the counts of the member processes under the
// document's queue lock. The tests here run two services on one database, each on a pool of its
// own and each with its room sync running, so each is a member, as two envoy-dispatch processes
// are.

// queuedAcrossProcesses is the sum of every process's row of artifactID's queue.
func queuedAcrossProcesses(t *testing.T, database *store.Store, artifactID string) (queued, rows int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(sum(queued), 0)::int, count(*)::int from doc_conditional_edit_queue where artifact_id = $1
	`, artifactID).Scan(&queued, &rows); err != nil {
		t.Fatalf("read the document's conditional edit queue: %v", err)
	}
	return queued, rows
}

// admissionFrame is how a goroutine's trace (goroutinetest.Traces) names admitConditionalEdit's
// frame.
const admissionFrame = "github.com/sjawhar/envoy/internal/dispatch/docs.(*Service).admitConditionalEdit("

// admissionsWaitingInMemory counts the goroutines the calling goroutine started that wait in
// admitConditionalEdit's select for their document's admission token (gate.admit). It reads every
// goroutine's trace (goroutinetest.Traces) and counts one whose state is select and whose first
// frame outside package runtime is admitConditionalEdit, whose one select is that wait. It is how a
// test reads that an admission holds no connection: one counted has begun no transaction, and
// leaves the select only once the token comes back or its context ends. Only the caller's own
// goroutines count, by the "created by ... in goroutine <caller>" line their traces end with, since
// the package's tests run in parallel and the others park admissions of their own in the same
// select.
func admissionsWaitingInMemory() int {
	startedByCaller := fmt.Sprintf(" in goroutine %d\n", goroutinetest.ID())
	count := 0
	for _, stack := range goroutinetest.Traces() {
		header, frames, _ := strings.Cut(stack, "\n")
		_, state, _ := strings.Cut(header, " [")
		if !strings.HasPrefix(state, "select") || !strings.Contains(stack, startedByCaller) {
			continue
		}
		for _, line := range strings.Split(frames, "\n") {
			if strings.HasPrefix(line, "\t") || strings.HasPrefix(line, "runtime.") {
				continue
			}
			if strings.HasPrefix(line, admissionFrame) {
				count++
			}
			break
		}
	}
	return count
}

// 32 conditional edits admitted across two processes fill the document's queue: the first holds
// task A's turn, and the other 31, alternating between task A and task B, are admitted and wait
// (task B's first holds its own turn). The 33rd is refused on either process, though neither
// process's own queue is near 32. Once every edit has left, no row remains.
func TestTheConditionalEditQueueIsCappedAcrossProcesses(t *testing.T) {
	t.Parallel()
	// Both processes run on a fake nothing moves, so the bound on a release's write of the rows
	// read below (conditionalEditReleaseTimeout) never ends it.
	pair := newProcessPairOnClock(t, nil, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)))
	// Each listener hub runs on a clock that nothing moves, so its idle wait and ping never end the
	// connection the room sync carries (INFRA-3149's ruling on pglisten's bounds).
	pair.runRoomSyncOnClock(t, clocktest.Held())
	database, artifactID, taskA, taskB := pair.database, pair.artifactID, pair.taskA, pair.taskB
	first, err := taskA.AcquireConditionalEdit(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("acquire the first conditional edit on task A: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type acquired struct {
		release func()
		err     error
	}
	results := make(chan acquired, maxQueuedConditionalEdits-1)
	for index := range maxQueuedConditionalEdits - 1 {
		service := taskA
		if index%2 == 0 {
			service = taskB
		}
		go func() {
			release, err := service.AcquireConditionalEdit(ctx, artifactID)
			results <- acquired{release: release, err: err}
		}()
	}
	var held []func()
	testwait.Until(t, "32 conditional edits admitted across both processes (the queued count last read)", func() (int, bool) {
		select {
		case result := <-results:
			// Task B's first edit takes its turn at once; every other one waits for a turn.
			if result.err != nil {
				t.Fatalf("a conditional edit within the cap: %v", result.err)
			}
			held = append(held, result.release)
		default:
		}
		queued, _ := queuedAcrossProcesses(t, database, artifactID)
		return queued, queued == maxQueuedConditionalEdits
	})
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != maxQueuedConditionalEdits || rows != 2 {
		t.Fatalf("the queue holds %d edits in %d rows, want %d in one row per process", queued, rows, maxQueuedConditionalEdits)
	}
	for name, service := range map[string]*Service{"task A": taskA, "task B": taskB} {
		if _, err := service.AcquireConditionalEdit(context.Background(), artifactID); !errors.Is(err, ErrPreconditionBusy) {
			t.Fatalf("the 33rd conditional edit, on %s = %v, want ErrPreconditionBusy", name, err)
		}
	}

	cancel()
	first()
	for _, release := range held {
		release()
	}
	for range maxQueuedConditionalEdits - 1 - len(held) {
		result := testwait.Receive(t, "a waiting conditional edit to end once its context was cancelled", results)
		if result.err == nil {
			// A waiter whose turn came as its context ended may take the turn.
			result.release()
		} else if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("a waiting conditional edit ended with %v, want its context's cancellation", result.err)
		}
	}
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
		t.Fatalf("after every edit left, the queue holds %d edits in %d rows, want none", queued, rows)
	}
	for name, service := range map[string]*Service{"task A": taskA, "task B": taskB} {
		if _, exists := service.conditionalGates.Load(artifactID); exists {
			t.Fatalf("%s kept the document's idle conditional edit gate", name)
		}
	}
}

// A row of a process that holds no room-sync connection - one that died, or whose listener is
// down - counts for nothing: a full queue written by such a process does not refuse an edit, and
// the admission deletes its row. A member's row counts.
func TestANonMembersConditionalEditsCountForNothingAndAreDeleted(t *testing.T) {
	t.Parallel()
	// Both processes run on a fake nothing moves, so the bound on a release's write of the rows
	// read below (conditionalEditReleaseTimeout) never ends it.
	pair := newProcessPairOnClock(t, nil, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)))
	// Each listener hub runs on a clock that nothing moves, so its idle wait and ping never end the
	// connection the room sync carries (INFRA-3149's ruling on pglisten's bounds).
	pair.runRoomSyncOnClock(t, clocktest.Held())
	database, artifactID, taskA, taskB := pair.database, pair.artifactID, pair.taskA, pair.taskB
	gone := uuid.NewString()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, $2, $3), ($1, $4, $5)
	`, artifactID, gone, maxQueuedConditionalEdits, taskB.ProcessID(), maxQueuedConditionalEdits-1); err != nil {
		t.Fatalf("write the queue rows: %v", err)
	}
	release, err := taskA.AcquireConditionalEdit(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("a conditional edit beside a dead process's full queue and 31 of task B's = %v, want it admitted", err)
	}
	var left int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from doc_conditional_edit_queue where artifact_id = $1 and process_id = $2
	`, artifactID, gone).Scan(&left); err != nil {
		t.Fatalf("read the dead process's row: %v", err)
	}
	if left != 0 {
		t.Fatal("the admission left the dead process's row in place")
	}
	if _, err := taskA.AcquireConditionalEdit(context.Background(), artifactID); !errors.Is(err, ErrPreconditionBusy) {
		t.Fatalf("a conditional edit with task B's 31 and task A's 1 queued = %v, want ErrPreconditionBusy", err)
	}
	release()
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != maxQueuedConditionalEdits-1 || rows != 1 {
		t.Fatalf("after task A's edit left, the queue holds %d edits in %d rows, want task B's %d alone", queued, rows, maxQueuedConditionalEdits-1)
	}
}

// A retry storm on one document holds one of the process's shared connections, not one per
// request: while another session holds the document's queue lock, twenty admissions on one
// process wait for it through one connection, the rest waiting in memory, and an admission whose
// context ends while it waits there leaves. Once the lock is released every admission completes.
func TestConditionalEditAdmissionsOfADocumentWaitOnItsQueueLockThroughOneConnection(t *testing.T) {
	t.Parallel()
	const storm = 20
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	// The service's pool is its own, so its acquired connections are the admissions' alone. It
	// runs on a fake nothing moves, so the bound on a release's write of the rows read below
	// (conditionalEditReleaseTimeout) never ends it.
	service, _ := newTestServiceInstanceOnClock(t, storetest.SecondProcess(t, database), nil, clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)))
	type acquired struct {
		release func()
		err     error
	}
	results := make(chan acquired, storm)
	// owed is how many of the storm's results the test has not received. A test that fails before
	// it receives them all leaves the admissions behind it waiting for a turn nobody releases, and
	// they keep the service reachable past its shutdown, which the package's leak report then waits
	// out. Cleanups run after the deferred rollback has released the queue lock, and last in first
	// out, so this one runs before the service shuts down: it receives each result still owed and
	// releases each admitted edit, which hands the turn on, so every admission ends.
	owed := 0
	testcleanup.Add(t, func() {
		for ; owed > 0; owed-- {
			if result := testwait.Receive(t, "an admission the test left behind to end", results); result.err == nil {
				result.release()
			}
		}
	})
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the queue lock's holder: %v", err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(context.Background(), conditionalEditQueueLock, conditionalEditQueueLockNamespace, artifactID); err != nil {
		t.Fatalf("hold the document's conditional edit queue lock: %v", err)
	}

	for range storm {
		owed++
		go func() {
			release, err := service.AcquireConditionalEdit(context.Background(), artifactID)
			results <- acquired{release: release, err: err}
		}()
	}
	storetest.WaitForLockWaiters(t, holder, 1)
	// Each admission takes its gate's one admission token before it begins a transaction, and
	// waits for it in memory (admitConditionalEdit). The token's holder now waits on the lock the
	// test holds and gives the token back only once its transaction ends, and these admissions'
	// contexts never end, so once the other storm-1 wait for the token in memory, no admission can
	// take another connection or queue on the lock while the test holds it: the state read then is
	// final, and no span needs to pass for a late one to show. A gate that let each admission take
	// a connection queues a second backend on the lock instead, which ends the wait too, and the
	// reading that ended it fails the checks below.
	type pileUp struct{ lockWaiters, inMemory int }
	state := testwait.Until(t, "a second backend to queue on the document's queue lock, or the other admissions to wait for their admission in memory (the counts last read)", func() (pileUp, bool) {
		count, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		state := pileUp{lockWaiters: count, inMemory: admissionsWaitingInMemory()}
		return state, state.lockWaiters > 1 || state.inMemory == storm-1
	})
	if state.lockWaiters != 1 {
		t.Fatalf("%d of the service's connections wait on the document's queue lock, want 1", state.lockWaiters)
	}
	if state.inMemory != storm-1 {
		t.Fatalf("%d admissions wait in memory for the document's admission, want %d, every one but the lock's waiter", state.inMemory, storm-1)
	}
	if inUse := service.store.Pool.Stat().AcquiredConns(); inUse != 1 {
		t.Fatalf("%d admissions hold a shared connection, want 1", inUse)
	}

	leaving, leave := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() {
		_, err := service.AcquireConditionalEdit(leaving, artifactID)
		left <- err
	}()
	leave()
	if err := testwait.Receive(t, "an admission whose context ended while it waited to leave the document's queue", left); !errors.Is(err, context.Canceled) {
		t.Fatalf("an admission whose context ended while it waited = %v, want its context's cancellation", err)
	}

	if err := holder.Commit(context.Background()); err != nil {
		t.Fatalf("release the document's conditional edit queue lock: %v", err)
	}
	for range storm {
		result := testwait.Receive(t, "an admission to complete once the document's queue lock was released", results)
		owed--
		if result.err != nil {
			t.Fatalf("a conditional edit within the cap: %v", result.err)
		}
		result.release()
	}
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
		t.Fatalf("after every edit left, the queue holds %d edits in %d rows, want none", queued, rows)
	}
}
