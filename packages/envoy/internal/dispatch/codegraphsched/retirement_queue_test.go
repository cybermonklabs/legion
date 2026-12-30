package codegraphsched

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestInheritedRetirementQueueRequiresInitializerEvidence(t *testing.T) {
	for _, tc := range []struct {
		name               string
		prepared, terminal bool
	}{
		{name: "queued-missing"},
		{name: "queued-terminal", terminal: true},
		{name: "prepared-missing", prepared: true},
		{name: "prepared-terminal", prepared: true, terminal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			job := f.ports.jobs[initializer.Name]
			if tc.terminal {
				f.ports.finish(t, initializer, nil)
			} else {
				delete(f.ports.jobs, initializer.Name)
			}
			_, err := f.db.Exec(f.ctx, `update codegraph_attempts set finished_at = $2, outcome = 'no result' where job_name = $1`, initializer.Name, f.now)
			requireOK(t, err)
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			requireOK(t, f.scheduler().advanceRetirements(f.ctx, f.now))
			var run runRow
			requireOK(t, writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
				chain, err := readChain(tx.QueryRow(f.ctx, selectChains+` where c.test and c.chain_id = $1`, initializer.ChainID))
				if err != nil {
					return err
				}
				run, err = insertRun(f.ctx, tx, chain.request(KindRetire), "retire:"+chain.ID, f.now)
				if err != nil || !tc.prepared {
					return err
				}
				_, err = insertAttempt(f.ctx, tx, run, 1, "", f.now)
				return err
			}))
			f.restart()
			err = f.scheduler().Tick(f.ctx)
			if !tc.terminal {
				if jobs := jobsOf(f.ports, KindRetire, engineA); len(jobs) != 0 {
					t.Fatalf("inherited retirement submitted without initializer evidence: jobs=%d error=%v", len(jobs), err)
				}
				f.ports.jobs[initializer.Name] = job
				f.ports.finish(t, initializer, nil)
				f.restart()
				err = f.scheduler().Tick(f.ctx)
			}
			jobs := jobsOf(f.ports, KindRetire, engineA)
			if len(jobs) != 1 || jobs[0].RunID != run.id || err != nil {
				t.Fatalf("terminal evidence did not release the inherited retirement: run=%s jobs=%+v error=%v", run.id, jobs, err)
			}
		})
	}
}
