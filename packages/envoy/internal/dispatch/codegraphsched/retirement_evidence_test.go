package codegraphsched

import (
	"context"
	"errors"
	"testing"
)

func startRetirementTestInitializer(t *testing.T, f *fixture) JobRequest {
	t.Helper()
	f.add(true, engineA)
	f.ports.indexMissing[1] = true
	f.tick()
	initializers := jobsOf(f.ports, KindInitializeIndex, engineA)
	if len(initializers) != 1 {
		t.Fatalf("want one initializer, got %d", len(initializers))
	}
	job := f.storedRequest(initializers[0].Name)
	if job.JobUID == "" || len(job.JobManifest) == 0 || f.ports.jobs[job.Name].Finished {
		t.Fatalf("want an admitted, unfinished initializer with a sealed request: %+v", job)
	}
	return job
}

func TestRetirementNeedsPositiveInitializerEvidenceBeforeEngineRetires(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		terminal, provisional bool
	}{
		{name: "manager-missing"},
		{name: "manager-missing-with-provisional-receipt", provisional: true},
		{name: "verified-terminal-job", terminal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			if tc.terminal {
				f.ports.finish(t, initializer, nil)
			} else {
				delete(f.ports.jobs, initializer.Name)
			}
			if tc.provisional {
				f.ports.results[initializer.Name] = &Result{Buckets: map[string]BucketResult{
					"us-west1": {Result: "ok"}, "us-central1": {Result: "unresolved", InitializerReportedOK: true},
				}}
			}
			activeErr := f.scheduler().Tick(f.ctx)
			var finishedWhileActive bool
			requireOK(t, f.db.QueryRow(f.ctx, `select finished_at is not null from codegraph_attempts where job_name = $1`, initializer.Name).Scan(&finishedWhileActive))
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			if tc.provisional {
				f.ports.indexMissing[1] = false
			}
			f.restart()
			retirementErr := f.scheduler().Tick(f.ctx)
			f.restart()
			_ = f.scheduler().Tick(f.ctx)
			retirements := len(jobsOf(f.ports, KindRetire, engineA))
			if tc.terminal {
				if !finishedWhileActive || retirements != 1 || activeErr != nil || retirementErr != nil {
					t.Fatalf("verified terminal Job did not permit retirement: finished=%t retireJobs=%d active=%v retired=%v", finishedWhileActive, retirements, activeErr, retirementErr)
				}
				return
			}
			if finishedWhileActive || retirements != 0 || f.runState(initializer.Name) != "open" {
				t.Fatalf("retirement lost an initializer without a terminal observation: finished=%t retireJobs=%d active=%v retired=%v", finishedWhileActive, retirements, activeErr, retirementErr)
			}
		})
	}
}

func TestRetirementKeepsInitializerReadbackAcrossRenameBack(t *testing.T) {
	for _, tc := range []struct {
		name            string
		restored        bool
		wantRetirements int
	}{
		{"central-missing", false, 0},
		{"central-restored", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			f.ports.finish(t, initializer, &Result{Buckets: map[string]BucketResult{
				"us-west1": {Result: "ok"}, "us-central1": {Result: "unresolved", InitializerReportedOK: true},
			}})
			if err := f.scheduler().Tick(f.ctx); err == nil || f.runState(initializer.Name) != "open" {
				t.Fatalf("fixture did not leave the initializer waiting for Central: %v", err)
			}
			delete(f.ports.jobs, initializer.Name)
			delete(f.ports.results, initializer.Name)
			renamed := initializer.Source
			renamed.Repo = "github.com/example/renamed"
			requireOK(t, f.admin.AddSource(f.ctx, renamed))
			requireOK(t, f.admin.RemoveSource(f.ctx, renamed.Repo, true))
			f.restart()
			f.tick()
			var saved *Result
			requireOK(t, f.db.QueryRow(f.ctx, `select result from codegraph_attempts where job_name = $1`, initializer.Name).Scan(&saved))
			if state := f.runState(initializer.Name); state != "superseded" || saved == nil || saved.Buckets["us-central1"].Result != "unresolved" {
				t.Fatalf("fixture did not retain unresolved historical readback: state=%q result=%+v", state, saved)
			}
			requireOK(t, f.admin.AddSource(f.ctx, initializer.Source))
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.ports.indexMissing[1] = !tc.restored
			f.restart()
			err := f.scheduler().Tick(f.ctx)
			retirements := jobsOf(f.ports, KindRetire, engineA)
			if len(retirements) != tc.wantRetirements {
				t.Fatalf("retirement ignored saved initializer readback after rename-back: restored=%t retireJobs=%d want=%d error=%v", tc.restored, len(retirements), tc.wantRetirements, err)
			}
			if tc.restored && (err != nil || retirements[0].Source != initializer.Source) {
				t.Fatalf("verified restoration did not release the original repository: jobs=%+v error=%v", retirements, err)
			}
		})
	}
}

func TestRetirementUsesMatchingTerminalObservationAfterMismatch(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mismatch bool
	}{
		{"matching-terminal-job", false},
		{"matching-terminal-job-after-mismatch", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			if tc.mismatch {
				mismatch := &JobSpecMismatch{UID: initializer.JobUID, ExpectedHash: engineA, ObservedHash: engineB}
				f.ports.adoptHook = func(request JobRequest) error {
					if request.Name == initializer.Name {
						return mismatch
					}
					return nil
				}
				f.ports.deleteMismatch = func(context.Context, JobRequest) error { return errStop }
				if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) || f.storedRequest(initializer.Name).JobMismatch == nil {
					t.Fatalf("fixture lost the mismatch or did not interrupt deletion: %v", err)
				}
				f.ports.adoptHook = nil
				f.ports.deleteMismatch = func(context.Context, JobRequest) error { return nil }
			}
			f.ports.indexMissing[1] = false
			f.ports.finish(t, initializer, regionalSuccess())
			f.restart()
			err := f.scheduler().Tick(f.ctx)
			if state, retirements := f.runState(initializer.Name), len(jobsOf(f.ports, KindRetire, engineA)); state != "done" || retirements != 1 {
				t.Fatalf("a recorded mismatch hid a verified terminal Job: state=%q retireJobs=%d error=%v", state, retirements, err)
			}
		})
	}
}
