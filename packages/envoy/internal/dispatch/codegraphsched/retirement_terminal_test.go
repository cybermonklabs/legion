package codegraphsched

import "testing"

func TestInitializerTerminalEvidenceSurvivesReceiptTrouble(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		saved, verified, degraded bool
	}{
		{name: "legacy-pending-scan-error", saved: true},
		{name: "legacy-pending-degraded-receipt", saved: true, degraded: true},
		{name: "new-terminal-scan-error"},
		{name: "verified-pending-scan-error", saved: true, verified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			initializer := startRetirementTestInitializer(t, f)
			if tc.saved {
				pending := &Result{Buckets: map[string]BucketResult{
					"us-west1": {Result: "ok"}, "us-central1": {Result: "unresolved"},
				}}
				_, err := f.db.Exec(f.ctx, `update codegraph_attempts set outcome = $2, result = $3,
					request = case when $4 then jsonb_set(request, '{InitializerTerminalVerified}', 'true') else request end
					where job_name = $1`, initializer.Name, initializerReadbackPending, pending, tc.verified)
				requireOK(t, err)
			}
			var fresh *Result
			if tc.degraded {
				fresh = &Result{Buckets: map[string]BucketResult{
					"us-west1": {Result: "ok"}, "us-central1": {Result: "upload"},
				}}
			}
			f.ports.finish(t, initializer, fresh)
			f.ports.blockingResult = !tc.degraded
			requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
			f.restart()
			err := f.scheduler().Tick(f.ctx)
			var closed bool
			requireOK(t, f.db.QueryRow(f.ctx, `select finished_at is not null from codegraph_attempts where job_name = $1`, initializer.Name).Scan(&closed))
			if closed || len(jobsOf(f.ports, KindRetire, engineA)) != 0 {
				t.Fatalf("a degraded receipt discarded pending initializer readback: closed=%t err=%v", closed, err)
			}
			delete(f.ports.jobs, initializer.Name)
			delete(f.ports.results, initializer.Name)
			f.ports.blockingResult = false
			f.ports.indexMissing[1] = false
			f.restart()
			_ = f.scheduler().Tick(f.ctx)
			err = f.scheduler().Tick(f.ctx)
			if jobs := len(jobsOf(f.ports, KindRetire, engineA)); jobs != 1 || err != nil {
				t.Fatalf("verified terminal observation was lost after receipt read trouble and Job expiry: retireJobs=%d err=%v", jobs, err)
			}
		})
	}
}
