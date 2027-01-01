//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An owed row of an issue that is gone - task_progress_owed has no foreign key, so nothing deletes
// a row with its issue - is deleted by the round a wake runs, which then ends with nothing left and
// rests with no due time. The row is written after the loop's boot round, and the loop runs on
// wakes of the test's own.
func TestAnOwedRowOfAGoneIssueIsDeletedAndTheLoopRests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service, _ := hookedTaskProgressService(t, database, Deps{})
	waits := make(chan loopWait, 64)
	service.taskProgressTest = &taskProgressTest{taskProgressSeams: taskProgressSeams{waiting: recordWaits(service, waits)}}
	loop := runTaskProgressLoop(t, service)
	if rested := awaitRest(t, waits, "the loop to rest after its boot round"); rested.rounds != 1 {
		t.Fatalf("the loop first rested after %d rounds, want its boot round alone", rested.rounds)
	}
	const gone = "GONE-1"
	oweAgain(t, database, gone)
	requireTaskOwed(t, database, "once a row owes an issue no issue row holds,", gone)

	loop.wake()
	if rested := awaitRest(t, waits, "the loop to rest after the round its wake ran"); rested.rounds != 2 {
		t.Fatalf("once woken the loop rested after %d rounds, want its boot round and the woken one", rested.rounds)
	}
	if got, want := workerShape(readWorker(t, service)), "boot_done=true pause=running rounds=2 last=2:owed:no drift"; got != want {
		t.Fatalf("after the woken round the worker reads %s, want %s", got, want)
	}
	requireTaskOwed(t, database, "once the woken round has ended,")
}

// An issue owed twice is counted once, and the batch that counts it deletes both rows it read,
// and no row that committed after its snapshot. The issue, its spec and the spec's version are
// written with no count in one transaction, as a build that records no count writes them, so the
// commit runs both owing triggers, the issue insert's and the version insert's, and each appends a
// row. The batch parks in its count phase, where a third row owing the issue commits, as another
// process's step that owes the stamps of another rule appends one. The first publish leaves that
// third row alone; the pass then finds the issue current in its next batch, writes nothing, and
// deletes the third row.
func TestAnIssueOwedTwiceIsCountedOnceAndBothRowsGo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	key := seedUncountedIssue(t, database, 1, oneOfTwo)
	read, err := taskOwedRowsOf(ctx, database, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 2 {
		t.Fatalf("%s is owed by rows %v, want the issue insert's and the version insert's", key, read)
	}
	service, _ := taskProgressService(t, database)
	count := newParkOnce(t)
	var mu sync.Mutex
	var snapshots [][]string
	var afterPublish [][]int64
	var issueWriter []string
	var failures []error
	service.taskProgressTest = &taskProgressTest{taskProgressSeams: taskProgressSeams{
		inCount: func(_ context.Context, keys []string) {
			mu.Lock()
			snapshots = append(snapshots, keys)
			mu.Unlock()
			count.park(0)
		},
		afterTransaction: func(record taskProgressTransaction) {
			if record.phase != "publish" {
				return
			}
			left, err := taskOwedRowsOf(context.Background(), database, key)
			var xmin string
			if err == nil {
				err = database.Pool.QueryRow(context.Background(), `select xmin::text from issues where key = $1`, key).Scan(&xmin)
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil || record.err != nil {
				failures = append(failures, fmt.Errorf("publish: %v; read after it: %v", record.err, err))
				return
			}
			afterPublish = append(afterPublish, left)
			issueWriter = append(issueWriter, xmin)
		},
	}}
	returned := reconcileInTheBackground(t, service)
	testwait.Receive(t, "the batch to park in its count phase", count.parked)
	later := oweAgain(t, database, key)
	count.free()
	if left := testwait.Receive(t, "the pass to return", returned); left {
		t.Fatal("the pass left drift with nothing held")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(failures) > 0 {
		t.Fatalf("the publishes failed: %v", failures)
	}
	if len(snapshots) == 0 || !slices.Equal(snapshots[0], []string{key}) {
		t.Fatalf("the batches' snapshots read %v, want the first to read %s once, both its rows in one issue", snapshots, key)
	}
	if len(afterPublish) == 0 || !slices.Equal(afterPublish[0], []int64{later}) {
		t.Fatalf("after each publish %s is owed by rows %v, want the first to leave only row %d, which committed after its snapshot, of rows %v and %d",
			key, afterPublish, later, read, later)
	}
	requireCounted(t, database, key, 1, 2, 1)
	requireTaskOwed(t, database, "once the pass has ended,")
	if final := rowXmin(t, database, "issues", "key", key); final != issueWriter[0] {
		t.Errorf("%s's row was last written by transaction %s, want the first publish's %s: the later batch found the count current and wrote nothing",
			key, final, issueWriter[0])
	}
}
