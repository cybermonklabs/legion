package codegraphsched

import (
	"context"
	"testing"
)

func TestInitializerCreateAdoptionKeepsTerminalEvidence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		finished bool
		want     int
	}{
		{name: "terminal", finished: true, want: 1},
		{name: "running", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.ports.indexMissing[1] = true
			var name string
			beforeCreate := f.ports.beforeCreate
			const uid = "adopted-initializer-uid"
			f.ports.beforeCreate = func(request JobRequest) {
				beforeCreate(request)
				if request.Kind == KindInitializeIndex {
					name = request.Name
					f.ports.jobs[name] = Job{UID: uid, Finished: tc.finished}
				}
			}
			f.tick()
			if name == "" || len(jobsOf(f.ports, KindInitializeIndex, engineA)) != 0 || f.storedRequest(name).JobUID != uid {
				t.Fatal("fixture did not adopt an existing initializer during create")
			}
			delete(f.ports.jobs, name)
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.restart()
			_ = f.scheduler().Tick(f.ctx)
			err := f.scheduler().Tick(f.ctx)
			if jobs := len(jobsOf(f.ports, KindRetire, engineA)); jobs != tc.want {
				t.Fatalf("terminal proof from create was lost or invented: retireJobs=%d want=%d error=%v", jobs, tc.want, err)
			}
		})
	}
}

type retirementRenamePorts struct {
	*fakePorts
	missingRepo string
}

func (p retirementRenamePorts) ReadState(ctx context.Context, chain Chain) ([2]BucketState, error) {
	state, err := p.fakePorts.ReadState(ctx, chain)
	if chain.Source.Repo == p.missingRepo {
		state[1].IndexMissing = true
	}
	return state, err
}

func TestRetirementQueueFollowsCurrentStorageAfterRename(t *testing.T) {
	for _, name := range []string{"renamed", "same-path"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			pending := &Result{Buckets: map[string]BucketResult{
				"us-west1": {Result: "ok"}, "us-central1": {Result: "unresolved"},
			}}
			_, err := f.db.Exec(f.ctx, `update codegraph_attempts set finished_at = $2, outcome = $3, result = $4,
				request = jsonb_set(request, '{InitializerTerminalVerified}', 'true') where job_name = $1`,
				initializer.Name, f.now, initializerReadbackPending, pending)
			requireOK(t, err)
			delete(f.ports.jobs, initializer.Name)
			f.ports.indexMissing[1] = false
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			requireOK(t, f.scheduler().advanceRetirements(f.ctx, f.now))
			requireOK(t, f.scheduler().scheduleMaintenance(f.ctx, f.now, func() error { return nil }))
			var oldRun string
			requireOK(t, f.db.QueryRow(f.ctx, `select run_id::text from codegraph_runs where test and kind = 'retire' and state = 'open'`).Scan(&oldRun))
			current := initializer.Source
			if name == "renamed" {
				current.Repo = "github.com/example/renamed"
				requireOK(t, f.admin.AddSource(f.ctx, current))
			}
			ports := retirementRenamePorts{fakePorts: f.ports, missingRepo: initializer.Source.Repo}
			f.current = New(f.db, ports, f.clock)
			_ = f.scheduler().Tick(f.ctx)
			err = f.scheduler().Tick(f.ctx)
			jobs := jobsOf(f.ports, KindRetire, engineA)
			if name == "renamed" {
				if len(jobs) != 1 || jobs[0].Source != current || jobs[0].RunID == oldRun {
					t.Fatalf("old queued retirement blocked current storage: retireJobs=%d error=%v", len(jobs), err)
				}
				return
			}
			if len(jobs) != 0 || err == nil {
				t.Fatalf("same-path retirement bypassed missing readback: jobs=%+v error=%v", jobs, err)
			}
		})
	}
}
