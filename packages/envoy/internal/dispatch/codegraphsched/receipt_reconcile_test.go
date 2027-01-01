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
	f.ports.results[job.Name] = regionalSuccess()
	f.restart()
	f.tick()
	var finished *time.Time
	requireOK(t, f.db.QueryRow(f.ctx, `select finished_at from codegraph_attempts where job_name = $1`, job.Name).Scan(&finished))
	if finished != nil {
		t.Fatalf("unfinished manager Job closed despite still running: finished_at=%v", finished)
	}
	delete(f.ports.jobs, job.Name)
	delete(f.ports.results, job.Name)
	f.restart()
	f.tick()
	var outcome string
	requireOK(t, f.db.QueryRow(f.ctx, `select outcome from codegraph_attempts where job_name = $1`, job.Name).Scan(&outcome))
	if outcome != "no result" || f.runState(job.Name) != "open" {
		t.Fatalf("missing manager Job with no receipts: attempt=%q run=%q", outcome, f.runState(job.Name))
	}
}

func TestReceiptReconcilePersistsRegionalEvidenceAcrossRestarts(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	job := f.latest()
	const object = "gs://proof-test-west/runs/v1/github.com/example/source/repositories/2617/engine/job/pod.json"
	// A direct-route Job's result names the commit its own fetch found (job.Target, the Job's view).
	result := &Result{
		Receipts: map[string]int64{object: 17},
		Buckets: map[string]BucketResult{
			"us-west1":    {Result: "ok", Entry: "39f5d31e-c451-4505-9db8-94d3638ecd2e", Receipt: object},
			"us-central1": {Result: "unresolved"},
		},
		Target: job.Target,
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

func TestRetirementSeparatesChainsWithPendingInitializers(t *testing.T) {
	for _, reason := range []string{"waiting-for-readback", "still-running", "manager-read-unknown", "manager-not-found", "missing-after-uncertain-create"} {
		t.Run(reason, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.ports.indexMissing[1] = true
			f.tick()
			initializers := jobsOf(f.ports, KindInitializeIndex, engineA)
			if len(initializers) != 1 || f.storedRequest(initializers[0].Name).JobUID == "" {
				t.Fatalf("want one recorded initializer, got %+v", initializers)
			}
			initializer := initializers[0]
			switch reason {
			case "waiting-for-readback":
				f.ports.finish(t, initializer, &Result{Buckets: map[string]BucketResult{
					"us-west1":    {Result: "ok"},
					"us-central1": {Result: "unresolved", InitializerReportedOK: true},
				}})
				if err := f.scheduler().Tick(f.ctx); err == nil || f.runState(initializer.Name) != "open" {
					t.Fatalf("want an initializer awaiting Central readback: error=%v", err)
				}
				delete(f.ports.jobs, initializer.Name)
				delete(f.ports.results, initializer.Name)
			case "manager-read-unknown":
				f.ports.adoptHook = func(request JobRequest) error {
					if request.Name == initializer.Name {
						return errors.New("manager Job read refused")
					}
					return nil
				}
			case "manager-not-found":
				delete(f.ports.jobs, initializer.Name)
			case "missing-after-uncertain-create":
				delete(f.ports.jobs, initializer.Name)
				_, err := f.db.Exec(f.ctx, `update codegraph_attempts set job_created_at = null, job_create_started_at = $2,
					request = request - 'JobUID' where job_name = $1`, initializer.Name, f.now)
				requireOK(t, err)
				f.now = f.now.Add(uncreatedLimit + time.Minute)
			}
			requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "github.com/example/other", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main", Test: true}))
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.restart()
			_ = f.scheduler().Tick(f.ctx)
			f.now = f.now.Add(time.Minute)
			f.restart()
			_ = f.scheduler().Tick(f.ctx)

			countRetirements := func(repositoryID int64) int {
				count := 0
				for _, job := range jobsOf(f.ports, KindRetire, engineA) {
					if job.Source.RepositoryID == repositoryID {
						count++
					}
				}
				return count
			}
			t.Run("other-chain", func(t *testing.T) {
				if count := countRetirements(anotherTestRepositoryID); count != 1 {
					t.Fatalf("pending initializer blocked unrelated retirement: retireJobs=%d", count)
				}
			})
			t.Run("own-chain", func(t *testing.T) {
				state := f.runState(initializer.Name)
				if count := countRetirements(testRepositoryID); count != 0 || state != "open" {
					t.Fatalf("retirement crossed an unsettled initializer: state=%q retireJobs=%d", state, count)
				}
				if reason == "waiting-for-readback" {
					var saved *Result
					requireOK(t, f.db.QueryRow(f.ctx, `select result from codegraph_attempts where job_name = $1`, initializer.Name).Scan(&saved))
					if saved == nil || saved.Buckets["us-central1"].Result != "unresolved" {
						t.Fatalf("waiting initializer lost its verified receipt: %+v", saved)
					}
				}
			})
			if reason == "waiting-for-readback" {
				t.Run("own-chain-after-readback", func(t *testing.T) {
					f.ports.indexMissing[1] = false
					f.tick()
					state := f.runState(initializer.Name)
					if count := countRetirements(testRepositoryID); count != 1 || state != "done" {
						t.Fatalf("confirmed readback did not release own retirement: state=%q retireJobs=%d", state, count)
					}
				})
			}
		})
	}
}
