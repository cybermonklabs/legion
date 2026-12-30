package docs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/runlimit"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func queuedAcrossProcesses(t *testing.T, database *store.Store, artifactID string) (queued, rows int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(sum(queued), 0)::int, count(*)::int from doc_conditional_edit_queue where artifact_id = $1
	`, artifactID).Scan(&queued, &rows); err != nil {
		t.Fatalf("read the document's conditional edit queue: %v", err)
	}
	return queued, rows
}

func TestTheConditionalEditQueueIsCappedAcrossProcesses(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.runRoomSync(t)
	database, artifactID, taskA, taskB := pair.database, pair.artifactID, pair.taskA, pair.taskB
	_, first, err := taskA.LoadBeforeLock(context.Background(), artifactID, true)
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
			_, release, err := service.LoadBeforeLock(ctx, artifactID, true)
			results <- acquired{release: release, err: err}
		}()
	}
	var held []func()
	waitFor(t, roomWait(t), "32 conditional edits admitted across both processes", func() bool {
		select {
		case result := <-results:
			if result.err != nil {
				t.Fatalf("a conditional edit within the cap: %v", result.err)
			}
			held = append(held, result.release)
		default:
		}
		queued, _ := queuedAcrossProcesses(t, database, artifactID)
		return queued == maxQueuedConditionalEdits
	})
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != maxQueuedConditionalEdits || rows != 2 {
		t.Fatalf("the queue holds %d edits in %d rows, want %d in one row per process", queued, rows, maxQueuedConditionalEdits)
	}
	for name, service := range map[string]*Service{"task A": taskA, "task B": taskB} {
		if _, _, err := service.LoadBeforeLock(context.Background(), artifactID, true); !errors.Is(err, ErrPreconditionBusy) {
			t.Fatalf("the 33rd conditional edit, on %s = %v, want ErrPreconditionBusy", name, err)
		}
	}

	cancel()
	first()
	for _, release := range held {
		release()
	}
	for range maxQueuedConditionalEdits - 1 - len(held) {
		result := <-results
		if result.err == nil {
			result.release()
		} else if !errors.Is(result.err, context.Canceled) {
			t.Fatalf("a waiting conditional edit ended with %v, want its context's cancellation", result.err)
		}
	}
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
		t.Fatalf("after every edit left, the queue holds %d edits in %d rows, want none", queued, rows)
	}
	for name, service := range map[string]*Service{"task A": taskA, "task B": taskB} {
		if _, exists := service.editGates.Load(artifactID); exists {
			t.Fatalf("%s kept the document's idle edit gate", name)
		}
	}
}

func TestConditionalEditsGiveBackTheirPlacesAfterTheirRequestsLimit(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.runRoomSync(t)
	database, artifactID, taskA, taskB := pair.database, pair.artifactID, pair.taskA, pair.taskB
	start := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(start)
	request, endRequest := (runlimit.Limit{Clock: runs, Until: start.Add(10 * time.Minute)}).End(context.Background())
	defer endRequest()
	release, err := taskA.AcquireConditionalEdit(request, artifactID)
	if err != nil {
		t.Fatalf("acquire the first conditional edit on task A: %v", err)
	}
	waited := make(chan error, maxQueuedConditionalEdits-1)
	for range maxQueuedConditionalEdits - 1 {
		go func() {
			release, err := taskA.AcquireConditionalEdit(request, artifactID)
			if err == nil {
				release()
			}
			waited <- err
		}()
	}
	waitFor(t, roomWait(t), "task A's 32 conditional edits to be admitted", func() bool {
		queued, _ := queuedAcrossProcesses(t, database, artifactID)
		return queued == maxQueuedConditionalEdits
	})
	if _, err := taskB.AcquireConditionalEdit(context.Background(), artifactID); !errors.Is(err, ErrPreconditionBusy) {
		t.Fatalf("a conditional edit on task B beside task A's 32 = %v, want ErrPreconditionBusy", err)
	}

	runs.Advance(10 * time.Minute)
	for range maxQueuedConditionalEdits - 1 {
		if err := testwait.Receive(t, "a waiting conditional edit to end at its request's limit", waited); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a conditional edit that waited past its request's limit = %v, want deadline exceeded", err)
		}
	}
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 1 || rows != 1 {
		t.Fatalf("after the waiting edits ended at the limit, the queue holds %d edits in %d rows, want the held one alone", queued, rows)
	}
	release()
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
		t.Fatalf("after the held edit left past the limit, the queue holds %d edits in %d rows, want none", queued, rows)
	}
	next, err := taskB.AcquireConditionalEdit(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("a conditional edit on task B once task A's left = %v, want it admitted", err)
	}
	next()
}

func TestANonMembersConditionalEditsCountForNothingAndAreDeleted(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	pair.runRoomSync(t)
	database, artifactID, taskA, taskB := pair.database, pair.artifactID, pair.taskA, pair.taskB
	gone := uuid.NewString()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, $2, $3), ($1, $4, $5)
	`, artifactID, gone, maxQueuedConditionalEdits, taskB.ProcessID(), maxQueuedConditionalEdits-1); err != nil {
		t.Fatalf("write the queue rows: %v", err)
	}
	_, release, err := taskA.LoadBeforeLock(context.Background(), artifactID, true)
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
	if _, _, err := taskA.LoadBeforeLock(context.Background(), artifactID, true); !errors.Is(err, ErrPreconditionBusy) {
		t.Fatalf("a conditional edit with task B's 31 and task A's 1 queued = %v, want ErrPreconditionBusy", err)
	}
	release()
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != maxQueuedConditionalEdits-1 || rows != 1 {
		t.Fatalf("after task A's edit left, the queue holds %d edits in %d rows, want task B's %d alone", queued, rows, maxQueuedConditionalEdits-1)
	}
}

func TestConditionalEditAdmissionsOfADocumentWaitOnItsQueueLockThroughOneConnection(t *testing.T) {
	t.Parallel()
	const storm = 20
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	holder, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the queue lock's holder: %v", err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(context.Background(), conditionalEditQueueLock, conditionalEditQueueLockNamespace, artifactID); err != nil {
		t.Fatalf("hold the document's conditional edit queue lock: %v", err)
	}

	type acquired struct {
		release func()
		err     error
	}
	results := make(chan acquired, storm)
	left := make(chan acquired, 1)
	var wg sync.WaitGroup
	var pendingStorm, pendingLeft int
	var heldRelease func()
	var cancelLeft context.CancelFunc
	releaseHeld := func() {
		release := heldRelease
		heldRelease = nil
		release()
	}
	testcleanup.Add(t, func() {
		if cancelLeft != nil {
			cancelLeft()
		}
		if heldRelease != nil {
			releaseHeld()
		}
		cleanupCtx := testwait.Context(t)
		for pendingStorm > 0 || pendingLeft > 0 {
			stormResults, leftResults := results, left
			if pendingStorm == 0 {
				stormResults = nil
			}
			if pendingLeft == 0 {
				leftResults = nil
			}
			select {
			case result := <-stormResults:
				pendingStorm--
				heldRelease = result.release
				if heldRelease != nil {
					releaseHeld()
				}
			case result := <-leftResults:
				pendingLeft--
				heldRelease = result.release
				if heldRelease != nil {
					releaseHeld()
				}
			case <-cleanupCtx.Done():
				t.Errorf("conditional admission cleanup could not drain all results: pendingStorm=%d, pendingLeft=%d. Outcome unknown: %v", pendingStorm, pendingLeft, cleanupCtx.Err())
				return
			}
		}
		testwait.Returns(t, "the conditional admission callers to return after all results were drained", wg.Wait)
	})
	for range storm {
		pendingStorm++
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, release, err := service.LoadBeforeLock(context.Background(), artifactID, true)
			results <- acquired{release: release, err: err}
		}()
	}
	storetest.WaitForLockWaiters(t, holder, 1)
	testwait.Until(t, "every admission of the storm to join the document's edit gate", func() (int, bool) {
		value, _ := service.editGates.Load(artifactID)
		gate, _ := value.(*editGate)
		if gate == nil {
			return 0, false
		}
		gate.mu.Lock()
		defer gate.mu.Unlock()
		return gate.users, gate.users == storm
	})
	waiting, err := storetest.LockWaiters(context.Background(), holder)
	if err != nil {
		t.Fatal(err)
	}
	if waiting != 1 {
		t.Fatalf("%d of the service's connections wait on the document's queue lock, want 1", waiting)
	}
	if inUse := service.store.Pool.Stat().AcquiredConns(); inUse != 1 {
		t.Fatalf("%d admissions hold a shared connection, want 1", inUse)
	}

	leaving, leave := context.WithCancel(context.Background())
	cancelLeft = leave
	pendingLeft++
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, release, err := service.LoadBeforeLock(leaving, artifactID, true)
		left <- acquired{release: release, err: err}
	}()
	leave()
	result := testwait.Receive(t, "an admission whose context ended to leave the document's queue lock's queue", left)
	pendingLeft--
	heldRelease = result.release
	if err := result.err; !errors.Is(err, context.Canceled) {
		t.Fatalf("an admission whose context ended while it waited = %v, want its context's cancellation", err)
	}

	if err := holder.Commit(context.Background()); err != nil {
		t.Fatalf("release the document's conditional edit queue lock: %v", err)
	}
	for range storm {
		result := testwait.Receive(t, "an admission to complete once the document's queue lock was released", results)
		pendingStorm--
		heldRelease = result.release
		if result.err != nil {
			t.Fatalf("a conditional edit within the cap: %v", result.err)
		}
		releaseHeld()
	}
	if queued, rows := queuedAcrossProcesses(t, database, artifactID); queued != 0 || rows != 0 {
		t.Fatalf("after every edit left, the queue holds %d edits in %d rows, want none", queued, rows)
	}
}

func TestABurstOfEditsWithoutAPreconditionIsNeverRefusedAsBusy(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	ctx := context.Background()
	_, first, err := service.LoadBeforeLock(ctx, artifactID, false)
	if err != nil {
		t.Fatalf("take the first turn: %v", err)
	}
	held := sync.OnceFunc(first)
	testcleanup.Add(t, held)
	const burst = maxQueuedConditionalEdits + 8
	answers := make(chan error, burst+1)
	var answered atomic.Int64
	take := func(conditional bool) {
		_, release, err := service.LoadBeforeLock(ctx, artifactID, conditional)
		if err == nil {
			release()
		}
		answered.Add(1)
		answers <- err
	}
	for range burst {
		go take(false)
	}
	waitForEditGateUsers(t, service, artifactID, &answered, burst+1)
	if queued := queuedConditionalEdits(service, artifactID); queued != 0 {
		t.Fatalf("%d edits without a precondition hold %d places in the conditional edit queue, want none", burst+1, queued)
	}
	go take(true)
	waitForEditGateUsers(t, service, artifactID, &answered, burst+2)
	testwait.Until(t, "the conditional edit's place in the queue", func() (int, bool) {
		queued := queuedConditionalEdits(service, artifactID)
		return queued, queued == 1 || answered.Load() > 0
	})
	held()
	for range burst + 1 {
		if err := testwait.Receive(t, "an edit's turn", answers); err != nil {
			t.Fatalf("an edit beside %d edits without a precondition = %v, want its turn: an edit without one holds no place in the conditional edit queue", burst, err)
		}
	}
}

func waitForEditGateUsers(t *testing.T, service *Service, artifactID string, answered *atomic.Int64, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d edits to wait at the document's gate or answer", want), func() (int, bool) {
		users := int(answered.Load())
		if value, ok := service.editGates.Load(artifactID); ok {
			gate := value.(*editGate)
			gate.mu.Lock()
			users += gate.users
			gate.mu.Unlock()
		}
		return users, users == want
	})
}

func queuedConditionalEdits(service *Service, artifactID string) int {
	value, ok := service.editGates.Load(artifactID)
	if !ok {
		return 0
	}
	gate := value.(*editGate)
	gate.mu.Lock()
	defer gate.mu.Unlock()
	return gate.queued
}
