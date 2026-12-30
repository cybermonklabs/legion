package codegraphsched

import (
	"context"
	"testing"
	"time"
)

func TestRetirementStateStaysWithVerifiedStorage(t *testing.T) {
	for _, name := range []string{"same-path", "rename-after-collection-stops", "collection-receipt-after-rename"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.tick()
			retirements := jobsOf(f.ports, KindRetire, engineA)
			if len(retirements) != 1 {
				t.Fatalf("want one original retirement, got %d", len(retirements))
			}
			original := retirements[0]
			retired := func() (bool, bool) {
				t.Helper()
				var completed, stopped bool
				requireOK(t, f.db.QueryRow(f.ctx, `select retired_at is not null, gc_stopped from codegraph_chains where test and chain_id = $1`, original.ChainID).Scan(&completed, &stopped))
				return completed, stopped
			}
			f.ports.finish(t, original, regionalSuccess())
			f.tick()
			f.now = f.now.Add(gcInterval + time.Minute)
			f.tick()
			collections := jobsOf(f.ports, KindBucketGC, engineA)
			if len(collections) != 1 || collections[0].Source != original.Source {
				t.Fatalf("want one collection of the retired original storage, got %+v", collections)
			}
			current := original.Source
			current.Repo = "github.com/example/current"
			if name == "collection-receipt-after-rename" {
				requireOK(t, f.admin.AddSource(f.ctx, current))
				_, err := f.db.Exec(f.ctx, `update codegraph_chains set retired_at = null where test and chain_id = $1`, original.ChainID)
				requireOK(t, err)
				f.tick()
				retirements = jobsOf(f.ports, KindRetire, engineA)
				if len(retirements) != 2 || retirements[1].Source != current {
					t.Fatalf("fixture did not start retirement on the current storage: %+v", retirements)
				}
				f.ports.finish(t, retirements[1], regionalSuccess())
				f.tick()
			}
			f.ports.finish(t, collections[0], regionalSuccess())
			f.tick()
			completed, stopped := retired()
			if name == "collection-receipt-after-rename" {
				if !completed || stopped {
					t.Fatalf("old collection receipt changed current retirement state: retired=%t gcStopped=%t", completed, stopped)
				}
				return
			}
			if !completed || !stopped {
				t.Fatalf("matching collection did not settle known retirement: retired=%t gcStopped=%t", completed, stopped)
			}
			if name == "rename-after-collection-stops" {
				requireOK(t, f.admin.AddSource(f.ctx, current))
			}
			f.restart()
			f.tick()
			retirements = jobsOf(f.ports, KindRetire, engineA)
			if name == "same-path" {
				if len(retirements) != 1 {
					t.Fatalf("matching storage retired again: retireJobs=%d", len(retirements))
				}
				return
			}
			if len(retirements) != 2 || retirements[1].Source != current {
				t.Fatalf("old retirement state followed a renamed repository to new storage: retireJobs=%d current=%s", len(retirements), current.Repo)
			}
		})
	}
}

func TestRetirementChecksInheritedInitializerClosure(t *testing.T) {
	for _, tc := range []struct {
		name            string
		hasTerminalJob  bool
		wantRetirements int
	}{
		{"missing-manager-job", false, 0},
		{"verified-terminal-manager-job", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			if tc.hasTerminalJob {
				f.ports.finish(t, initializer, nil)
			} else {
				delete(f.ports.jobs, initializer.Name)
			}
			_, err := f.db.Exec(f.ctx, `update codegraph_attempts set finished_at = $2, outcome = 'no result' where job_name = $1`, initializer.Name, f.now)
			requireOK(t, err)
			_, err = f.db.Exec(f.ctx, `update codegraph_runs set next_attempt_at = $2, outcome = 'no result' where test and run_id = $1`, initializer.RunID, f.now.Add(retryWait[0]))
			requireOK(t, err)
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.restart()
			err = f.scheduler().Tick(f.ctx)
			if count := len(jobsOf(f.ports, KindRetire, engineA)); count != tc.wantRetirements {
				t.Fatalf("retirement trusted an inherited closure without terminal evidence: retireJobs=%d want=%d error=%v", count, tc.wantRetirements, err)
			}
		})
	}
}

func TestInitializerMismatchDeletionPermitsRetryWithoutProvingRetirement(t *testing.T) {
	for _, name := range []string{"active-retry", "active-delete-then-retire", "retired-delete"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			if name == "retired-delete" {
				requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			}
			f.ports.adoptHook = func(request JobRequest) error {
				if request.Name == initializer.Name {
					return &JobSpecMismatch{UID: initializer.JobUID, ExpectedHash: engineA, ObservedHash: engineB}
				}
				return nil
			}
			f.ports.deleteMismatch = func(_ context.Context, request JobRequest) error {
				delete(f.ports.jobs, request.Name)
				return nil
			}
			err := f.scheduler().Tick(f.ctx)
			var finished bool
			var outcome string
			requireOK(t, f.db.QueryRow(f.ctx, `select finished_at is not null, outcome from codegraph_attempts where job_name = $1`, initializer.Name).Scan(&finished, &outcome))
			if name == "retired-delete" {
				if finished || len(jobsOf(f.ports, KindRetire, engineA)) != 0 {
					t.Fatalf("background deletion established retirement completion: finished=%t outcome=%q error=%v", finished, outcome, err)
				}
				return
			}
			if !finished || outcome != jobSpecMismatchOutcome {
				t.Fatalf("background deletion stranded active mismatch handling: finished=%t outcome=%q error=%v", finished, outcome, err)
			}
			if name == "active-delete-then-retire" {
				requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
				f.restart()
				_ = f.scheduler().Tick(f.ctx)
				if retirements := jobsOf(f.ports, KindRetire, engineA); len(retirements) != 0 {
					t.Fatalf("an active mismatch closure released retirement without terminal evidence: retireJobs=%d", len(retirements))
				}
				return
			}
			f.now = f.now.Add(retryWait[0])
			f.restart()
			f.tick()
			jobs := jobsOf(f.ports, KindInitializeIndex, engineA)
			if len(jobs) != 2 || jobs[1].RunID != initializer.RunID || jobs[1].Attempt != initializer.Attempt+1 {
				t.Fatalf("active mismatch deletion did not permit a new attempt of the original initializer: %+v", jobs)
			}
		})
	}
}
