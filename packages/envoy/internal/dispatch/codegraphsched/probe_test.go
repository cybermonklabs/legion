package codegraphsched

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFetchProbeSealsBeforeCreateAndReusesAfterRestart(t *testing.T) {
	f := setup(t)
	f.add(true, engineA, engineB)
	requireOK(t, f.admin.ActivateEngine(f.ctx, engineB, true))
	job, err := f.admin.EnqueueFetchProbe(f.ctx, "Example/Source", "worker-1")
	requireOK(t, err)
	duplicate, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	if duplicate != job {
		t.Fatalf("open request got two receipts: %s, %s", job, duplicate)
	}
	status, err := f.admin.FetchProbe(f.ctx, job)
	requireOK(t, err)
	if status.Job != job || status.State != "open" || status.Outcome != "" || status.Result != nil {
		t.Fatalf("new probe status: %+v", status)
	}
	var chainID string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id::text from codegraph_chains where test and repository_id = $1 and engine_hash = $2`, testRepositoryID, engineB).Scan(&chainID))
	var runID string
	requireOK(t, f.db.QueryRow(f.ctx, `select r.run_id::text from codegraph_runs r join codegraph_attempts a using (run_id) where a.job_name = $1 and r.chain_id = $2 and r.kind = 'fetch-probe'`, job, chainID).Scan(&runID))
	beforeCreate := f.ports.beforeCreate
	f.ports.beforeCreate = func(request JobRequest) {
		beforeCreate(request)
		if request.Kind != KindFetchProbe {
			return
		}
		var stored JobRequest
		requireOK(t, f.db.QueryRow(f.ctx, `select request from codegraph_attempts where job_name = $1`, request.Name).Scan(&stored))
		// The probe reads no head: it sends no commit and fetches the default branch, as a
		// direct-route first attempt does (ruling 213 item 9).
		if stored.Name != job || stored.RunID != runID || stored.ChainID != chainID || stored.Target != "" ||
			stored.Worker != "worker-1" || stored.ComputeClass != "pinned-class" || stored.ExpectedCluster != "pinned-cluster" ||
			request.Target != "" || request.Source.DefaultBranch != "main" || request.ComputeClass != stored.ComputeClass || request.ExpectedCluster != stored.ExpectedCluster {
			t.Fatalf("manager received an unsealed or different Job: request=%+v stored=%+v", request, stored)
		}
	}
	f.ports.probePrepareErr = errStop
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("expected preparation transport error, got %v", err)
	}
	if jobs := jobsOf(f.ports, KindFetchProbe, ""); len(jobs) != 0 {
		t.Fatalf("preparation error reached the manager: %+v", jobs)
	}
	status, err = f.admin.FetchProbe(f.ctx, job)
	requireOK(t, err)
	if status.State != "open" {
		t.Fatalf("transport error closed the probe: %+v", status)
	}
	f.ports.probePrepareErr = nil
	f.ports.probeCreateErr = errStop
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("expected stop after persisting request but before manager creation, got %v", err)
	}
	f.ports.head = commitB
	f.restart()
	f.tick()
	jobs := jobsOf(f.ports, KindFetchProbe, "")
	if len(jobs) != 1 || jobs[0].Name != job || jobs[0].RunID != runID || jobs[0].Target != commitB || f.ports.probePrepareCalls != 2 {
		t.Fatalf("restart did not reuse the committed seal, or the Job did not fetch the tip: jobs=%+v preparation calls=%d", jobs, f.ports.probePrepareCalls)
	}
	result := regionalSuccess()
	result.Cluster = "pinned-cluster"
	result.KubernetesServiceAccount = "builds/example-builder"
	result.GoogleAccount = "builder@example.invalid"
	f.ports.finish(t, jobs[0], result)
	f.tick()
	status, err = f.admin.FetchProbe(f.ctx, job)
	requireOK(t, err)
	if status.State != "done" || status.Outcome != "ok" || status.Result == nil || status.Result.Cluster != "pinned-cluster" || status.Result.GoogleAccount != "builder@example.invalid" ||
		status.Result.Target != commitB || f.runTarget(job) != commitB {
		t.Fatalf("receipt did not return the finished probe evidence and the commit its Job fetched: %+v run target %q", status, f.runTarget(job))
	}
	fresh, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	if fresh == job {
		t.Fatal("a closed probe suppressed a new request")
	}
}

func TestFetchProbeRefusesUnknownWorkerAndIneligibleChain(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	if _, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a production chain qualified for a test probe: %v", err)
	}
	f.add(true)
	if _, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a test source with no eligible test engine qualified: %v", err)
	}
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineA, true)))
	job, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "unknown-worker")
	requireOK(t, err)
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, ErrJobRefused) {
		t.Fatalf("expected the inventory lookup to refuse the worker, got %v", err)
	}
	status, err := f.admin.FetchProbe(f.ctx, job)
	requireOK(t, err)
	if status.State != "failed" || status.Outcome != "refused" || status.Result == nil || !strings.Contains(status.Result.Reason, "outside the inventory") {
		t.Fatalf("receipt did not retain the terminal reason: %+v", status)
	}
	f.restart()
	f.tick()
	if len(jobsOf(f.ports, KindFetchProbe, "")) != 0 || f.ports.probePrepareCalls != 1 {
		t.Fatalf("terminal refusal was retried or created a Job: %+v calls=%d", f.ports.created, f.ports.probePrepareCalls)
	}
	if _, err := f.admin.FetchProbe(f.ctx, f.latest().Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a build was exposed as a probe: %v", err)
	}
}

func TestFetchProbeChecksSourceAgainAfterPreparation(t *testing.T) {
	for _, change := range []string{"branch moved", "source disabled"} {
		t.Run(change, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			job, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
			requireOK(t, err)
			f.ports.onProbePrepare = func() {
				if change == "source disabled" {
					requireOK(t, f.admin.RemoveSource(f.ctx, testRepo, true))
					return
				}
				requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: testRepo, RepositoryID: testRepositoryID, DefaultBranch: "another", Test: true}))
			}
			f.tick()
			status, err := f.admin.FetchProbe(f.ctx, job)
			requireOK(t, err)
			if status.State != "failed" || status.Outcome != "disabled" || len(jobsOf(f.ports, KindFetchProbe, "")) != 0 {
				t.Fatalf("source changed during preparation but probe was sent or left open: %+v", status)
			}
		})
	}
}

func TestFetchProbeDoesNotCreateAnExpiredSealedAttempt(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	job, err := f.admin.EnqueueFetchProbe(f.ctx, testRepo, "worker-1")
	requireOK(t, err)
	f.ports.probeCreateErr = errStop
	if err := f.scheduler().Tick(f.ctx); !errors.Is(err, errStop) {
		t.Fatalf("expected stop just before manager creation, got %v", err)
	}
	f.now = f.now.Add(23 * time.Hour)
	f.restart()
	f.tick()
	status, err := f.admin.FetchProbe(f.ctx, job)
	requireOK(t, err)
	if status.State != "failed" || status.Outcome != "no result" || len(jobsOf(f.ports, KindFetchProbe, "")) != 0 || f.ports.probePrepareCalls != 1 {
		t.Fatalf("aged sealed attempt restarted instead of failing: %+v", status)
	}
}
