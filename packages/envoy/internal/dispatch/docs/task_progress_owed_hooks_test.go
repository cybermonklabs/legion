//go:build testhooks

package docs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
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
	service.taskProgressTest = &taskProgressTest{waiting: recordWaits(service, waits)}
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
