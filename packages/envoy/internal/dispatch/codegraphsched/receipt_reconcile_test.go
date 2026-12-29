package codegraphsched

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestReceiptReconcileRequiresAnObservedTerminalManagerJob(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	job := f.latest()
	f.ports.finish(t, job, regionalSuccess())
	delete(f.ports.jobs, job.Name)
	f.restart()
	f.tick()
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&outcome))
	if outcome != "no result" || f.runState(job.Name) != "open" {
		t.Fatalf("missing manager Job closed from receipts: attempt=%q run=%q", outcome, f.runState(job.Name))
	}
}

func TestReceiptReconcilePersistsRegionalEvidenceAcrossRestarts(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	job := f.latest()
	const object = "gs://proof-test-west/runs/v1/github.com/example/source/repositories/2617/engine/job/pod.json"
	result := &Result{
		Receipts: map[string]int64{object: 17},
		Buckets: map[string]BucketResult{
			"us-west1":    {Result: "ok", Entry: "39f5d31e-c451-4505-9db8-94d3638ecd2e", Receipt: object},
			"us-central1": {Result: "unresolved"},
		},
	}
	f.ports.finish(t, job, result)
	stopped := errors.New("lease changed before receipt closure")
	if err := f.scheduler().TickOwned(f.ctx, func(context.Context) error { return stopped }); !errors.Is(err, stopped) {
		t.Fatalf("closure without the lease returned %v", err)
	}
	readClosure := func() (*time.Time, *string, *Result) {
		t.Helper()
		var finished *time.Time
		var outcome *string
		var receipt *Result
		requireOK(t, f.db.QueryRow(f.ctx, `select finished_at, outcome, result from codegraph_attempts where job_name = $1`, job.Name).Scan(&finished, &outcome, &receipt))
		return finished, outcome, receipt
	}
	if finished, _, stored := readClosure(); finished != nil || stored != nil {
		t.Fatalf("lease loss wrote receipt closure: finished=%v result=%+v", finished, stored)
	}
	f.restart()
	f.tick()
	finished, outcome, stored := readClosure()
	if finished == nil || outcome == nil || *outcome != "upload" || !reflect.DeepEqual(stored, result) || f.runState(job.Name) != "open" {
		t.Fatalf("joined closure = (%v, %v, %+v), run=%q", finished, outcome, stored, f.runState(job.Name))
	}
	f.ports.results[job.Name] = regionalSuccess()
	f.restart()
	f.tick()
	later, _, stored := readClosure()
	if later == nil || !later.Equal(*finished) || !reflect.DeepEqual(stored, result) {
		t.Fatalf("restart after commit rewrote closure: %v, %+v", later, stored)
	}
	f.now = f.now.Add(time.Minute)
	f.tick()
	retry := f.latest()
	if retry.Name == job.Name || retry.RunID != job.RunID || retry.Attempt != job.Attempt+1 || retry.Target != job.Target {
		t.Fatalf("retry = %+v, want a new attempt of %s at %s", retry, job.RunID, job.Target)
	}
}
