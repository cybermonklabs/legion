package hostedci

import (
	"testing"
	"time"
)

const exampleRepo = "example-org/example-repo"

func TestARunMovesOnlyToAHigherStatus(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	seed(t, db,
		at(runMessage(t, "d-queued", exampleRepo, exampleRun(30000001, 1, "queued", "")), morning),
		at(runMessage(t, "d-completed", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(time.Minute)),
		at(runMessage(t, "d-late", exampleRepo, exampleRun(30000001, 1, "in_progress", "")), morning.Add(2*time.Minute)),
	)
	row, found := readRun(t, db, exampleRepo, 30000001, 1)
	if !found {
		t.Fatal("no run row")
	}
	if row.Status != "completed" || row.Conclusion != "success" || row.DeliveryID != "d-completed" || row.Conflict {
		t.Errorf("the run row is %+v, want the completed delivery's, untouched by the later in_progress one", row)
	}
	if !row.FirstReceived.Equal(morning) || !row.LastReceived.Equal(morning.Add(2*time.Minute)) {
		t.Errorf("the run row was received first at %s and last at %s, want %s and %s", row.FirstReceived, row.LastReceived, morning, morning.Add(2*time.Minute))
	}
}

func TestAnEqualRankCompletedRunWithAnotherConclusionSetsConflictForGood(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	seed(t, db,
		at(runMessage(t, "d-success", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning),
		at(runMessage(t, "d-same", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(time.Second)),
	)
	if row, _ := readRun(t, db, exampleRepo, 30000001, 1); row.Conflict {
		t.Fatal("control: two completed deliveries that agree set conflict")
	}
	seed(t, db,
		at(runMessage(t, "d-failure", exampleRepo, exampleRun(30000001, 1, "completed", "failure")), morning.Add(time.Minute)),
		at(runMessage(t, "d-success-again", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(2*time.Minute)),
	)
	row, _ := readRun(t, db, exampleRepo, 30000001, 1)
	if !row.Conflict {
		t.Fatalf("the run row is %+v, want conflict after a completed delivery with another conclusion", row)
	}
	if row.Conclusion != "success" || row.DeliveryID != "d-success" {
		t.Errorf("the run row is %+v, want the first completed delivery's conclusion kept", row)
	}
}

func TestARedeliveredRunMessageChangesNothing(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	message := runMessage(t, "d-once", exampleRepo, exampleRun(30000001, 1, "in_progress", ""))
	seed(t, db, at(message, morning))
	before, _ := readRun(t, db, exampleRepo, 30000001, 1)
	seed(t, db, at(message, morning.Add(time.Hour)))
	after, _ := readRun(t, db, exampleRepo, 30000001, 1)
	if after != before {
		t.Errorf("a redelivery changed the run row from %+v to %+v", before, after)
	}
}

func TestTheEarliestReceiptOfARunIsKept(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	seed(t, db,
		at(runMessage(t, "d-completed", exampleRepo, exampleRun(30000001, 1, "completed", "success")), morning.Add(time.Minute)),
		at(runMessage(t, "d-queued", exampleRepo, exampleRun(30000001, 1, "queued", "")), morning),
	)
	row, _ := readRun(t, db, exampleRepo, 30000001, 1)
	if !row.FirstReceived.Equal(morning) || row.Status != "completed" {
		t.Errorf("the run row is %+v, want completed and first received at %s", row, morning)
	}
}

func TestEachAttemptOfARunIsItsOwnRow(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	seed(t, db,
		at(runMessage(t, "d-first", exampleRepo, exampleRun(30000001, 1, "completed", "failure")), morning),
		at(runMessage(t, "d-second", exampleRepo, exampleRun(30000001, 2, "queued", "")), morning.Add(time.Minute)),
	)
	first, _ := readRun(t, db, exampleRepo, 30000001, 1)
	second, _ := readRun(t, db, exampleRepo, 30000001, 2)
	if first.Conclusion != "failure" || second.Status != "queued" || countRows(t, db, "hosted_ci_runs") != 2 {
		t.Errorf("attempts 1 and 2 are %+v and %+v, want two rows", first, second)
	}
}

func TestAJobFollowsTheSameOrderingRule(t *testing.T) {
	t.Parallel()
	db := openPool(t)
	seed(t, db,
		at(jobMessage(t, "j-queued", exampleRepo, exampleJob(40000001, 30000001, 1, "queued", "")), morning),
		at(jobMessage(t, "j-completed", exampleRepo, exampleJob(40000001, 30000001, 1, "completed", "success")), morning.Add(time.Minute)),
		at(jobMessage(t, "j-late", exampleRepo, exampleJob(40000001, 30000001, 1, "in_progress", "")), morning.Add(2*time.Minute)),
	)
	row, found := readJob(t, db, exampleRepo, 30000001, 1, 40000001)
	if !found || row.Status != "completed" || row.Conclusion != "success" || row.DeliveryID != "j-completed" || row.Conflict {
		t.Fatalf("the job row is %+v (found %v), want the completed delivery's", row, found)
	}
	seed(t, db, at(jobMessage(t, "j-cancelled", exampleRepo, exampleJob(40000001, 30000001, 1, "completed", "cancelled")), morning.Add(3*time.Minute)))
	row, _ = readJob(t, db, exampleRepo, 30000001, 1, 40000001)
	if !row.Conflict || row.Conclusion != "success" {
		t.Errorf("the job row is %+v, want conflict with the first conclusion kept", row)
	}
}
