package codegraphsched

import (
	"testing"
	"time"
)

// Ruling 213 items 2 and 9: a run's target is the branch tip that its first attempt's fetch finds,
// recorded before the build (on the bundle route, before the bundle is written), and each later
// attempt of the run builds that commit. A push event only wakes the chain.

func (f *fixture) runTarget(name string) string {
	f.t.Helper()
	var target string
	requireOK(f.t, f.db.QueryRow(f.ctx, `select coalesce(r.request->>'Target', '') from codegraph_runs r join codegraph_attempts a using (run_id) where a.job_name = $1`, name).Scan(&target))
	return target
}

func (f *fixture) runOutcome(name string) (state, outcome string) {
	f.t.Helper()
	requireOK(f.t, f.db.QueryRow(f.ctx, `select r.state, coalesce(r.outcome, '') from codegraph_runs r join codegraph_attempts a using (run_id) where a.job_name = $1`, name).Scan(&state, &outcome))
	return state, outcome
}

func failBoth() *Result {
	return &Result{Buckets: map[string]BucketResult{"us-west1": {Result: "upload"}, "us-central1": {Result: "upload"}}}
}

// skippedBoth is a result that ends its run with no new entry.
func skippedBoth() *Result {
	return &Result{Buckets: map[string]BucketResult{"us-west1": {Result: "skipped"}, "us-central1": {Result: "skipped"}}}
}

func (f *fixture) chainVersions(chain string) (due, covered int64) {
	f.t.Helper()
	requireOK(f.t, f.db.QueryRow(f.ctx, `select due_version, covered_version from codegraph_chains where chain_id = $1`, chain).Scan(&due, &covered))
	return due, covered
}

// A due mark while a run is open marks the chain due again, and nothing else (ruling 213 item 1):
// it neither supersedes nor restarts the open run, with or without a recorded target. The open run
// builds its own target to its end, its close wakes the role while the chain is due, and the next
// run fetches the tip again.
func TestRunTargetADueMarkLeavesTheOpenRunToFinishAndTheNextRunFetchesTheTipAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *Result
	}{
		{name: "the open run has recorded its target", result: failBoth()},
		{name: "the open run has no target yet", result: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.ports.head = commitA
			f.tick()
			first := f.latest()
			f.ports.finish(t, first, tc.result)
			f.tick()
			if got, want := f.runTarget(first.Name) != "", tc.result != nil; got != want {
				t.Fatalf("fixture: run target recorded = %t, want %t", got, want)
			}
			f.push(commitB)
			f.tick()
			if len(f.ports.sent) != 1 || f.runState(first.Name) != "open" {
				t.Fatalf("a due mark replaced the open run: sent %d builds, open run state %s", len(f.ports.sent), f.runState(first.Name))
			}
			if due, covered := f.chainVersions(first.ChainID); covered >= due {
				t.Fatalf("the open run absorbed the due mark: due %d covered %d; the chain must stay due", due, covered)
			}
			f.now = f.now.Add(time.Minute)
			f.tick()
			if len(f.ports.sent) != 2 || f.ports.sent[1].RunID != first.RunID || f.ports.sent[1].Attempt != 2 || f.ports.sent[1].Target != commitA {
				t.Fatalf("the open run did not retry its own target: %+v", f.ports.sent)
			}
			listener := listenDue(t, f)
			f.ports.publish(t, f.latest())
			requireOK(t, f.scheduler().ReconcileOwned(f.ctx, nil))
			if state := f.runState(first.Name); state != "done" || len(f.ports.sent) != 2 {
				t.Fatalf("the open run did not close by itself in a timed pass: state %s, sent %d builds", state, len(f.ports.sent))
			}
			if !listener.heard(5 * time.Second) {
				t.Fatal("the close of the open run did not wake the role while the chain was due")
			}
			f.tick()
			if len(f.ports.sent) != 3 || f.ports.sent[2].RunID == first.RunID || f.ports.sent[2].Attempt != 1 || f.ports.sent[2].Target != "" || f.latest().Target != commitB {
				t.Fatalf("the next run did not fetch the tip again: sent %+v, the Job fetched %q", f.ports.sent[2:], f.latest().Target)
			}
		})
	}
}

func TestRunTargetBundleFetchRecordsTheTipBeforeTheBundleAndLaterAttemptsBuildIt(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.ports.head = commitA
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	first := onlyStagedSourceBundle(t, bundles)
	if len(bundles.fetched) != 1 || bundles.fetched[0] != commitA || first.Target != commitA {
		t.Fatalf("the first attempt's bundle fetch did not take the default branch: branch fetches %v, bundled target %q", bundles.fetched, first.Target)
	}
	if got := f.runTarget(first.Name); got != commitA {
		t.Fatalf("the run's target is %q after the fetch, want the tip it found, %s", got, commitA)
	}
	f.ports.head = commitB
	f.tick()
	job := f.latest()
	if job.Name != first.Name || job.Target != commitA || job.Bundle == nil || job.Bundle.Object != SourceBundleObjectName(job) {
		t.Fatalf("the first Job does not build the fetched tip: %+v", job)
	}
	f.ports.finish(t, job, failBoth())
	f.tick()
	f.now = f.now.Add(time.Minute)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	retry := f.latest()
	if retry.Attempt != 2 || retry.Target != commitA || len(bundles.fetched) != 1 {
		t.Fatalf("the later attempt did not build the run's target: attempt %d target %q, branch fetches %v", retry.Attempt, retry.Target, bundles.fetched)
	}
	if staged := bundles.stagedRequests(); len(staged) != 2 || staged[1].Target != commitA {
		t.Fatalf("the later attempt's bundle fetch did not name the recorded commit: %+v", staged)
	}
}

func TestRunTargetBundleRunWhoseNewestEntryNamesTheTipClosesSkippedWithNoJob(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	bundles := &fakeSourceBundles{fixture: f, objects: make(map[SourceBundle]BundleObject)}
	f.scheduler().WithSourceBundles(bundles)
	t.Cleanup(f.scheduler().StopBundleStage)
	f.ports.head = commitA
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	f.ports.publish(t, f.latest())
	f.tick()
	f.push(commitA)
	f.tick()
	awaitSourceBundleSignal(t, f.scheduler().BundleStageDone())
	f.tick()
	staged := bundles.stagedRequests()
	if len(staged) != 2 {
		t.Fatalf("the redelivered push staged %d bundles, want a second run's fetch", len(staged))
	}
	if builds := f.ports.builds(); len(builds) != 1 {
		t.Fatalf("a run whose newest entry already names the tip created a Job: %d builds", len(builds))
	}
	if state, outcome := f.runOutcome(staged[1].Name); state != "done" || outcome != "skipped" {
		t.Fatalf("the second run closed %s/%s, want done/skipped", state, outcome)
	}
}

func TestRunTargetDirectRouteFirstAttemptSendsNoCommitAndLaterAttemptsTheRecordedOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result func(JobRequest) *Result
	}{
		{name: "the failed attempt's result names the target", result: func(JobRequest) *Result { return failBoth() }},
		{name: "the failed attempt left no result", result: func(JobRequest) *Result { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.ports.head = commitA
			f.tick()
			if len(f.ports.sent) != 1 || f.ports.sent[0].Target != "" || f.ports.sent[0].Source.DefaultBranch != "main" {
				t.Fatalf("the first attempt did not send the default branch and no commit: %+v", f.ports.sent)
			}
			first := f.latest()
			f.ports.head = commitB
			f.ports.finish(t, first, tc.result(first))
			f.tick()
			f.now = f.now.Add(time.Minute)
			f.tick()
			if len(f.ports.sent) != 2 || f.ports.sent[1].Attempt != 2 || f.ports.sent[1].Target != commitA {
				t.Fatalf("the later attempt did not send the commit the first attempt's Job recorded: %+v", f.ports.sent)
			}
			if got := f.runTarget(first.Name); got != commitA {
				t.Fatalf("the run's target is %q, want %s", got, commitA)
			}
		})
	}
}

func TestRunTargetDirectRouteFailsClosedOnARecordForAnotherBranchRepositoryOrRun(t *testing.T) {
	for _, tc := range []struct {
		name  string
		alter func(*SourceTarget)
	}{
		{name: "branch", alter: func(record *SourceTarget) { record.DefaultBranch = "release" }},
		{name: "repository", alter: func(record *SourceTarget) { record.RepositoryID++ }},
		{name: "run", alter: func(record *SourceTarget) { record.Run = "00000000-0000-4000-8000-000000000000" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.ports.head = commitA
			f.tick()
			first := f.latest()
			f.ports.finish(t, first, nil)
			record := f.ports.sourceTargets[first.RunID]
			tc.alter(&record)
			f.ports.sourceTargets[first.RunID] = record
			f.tick()
			f.now = f.now.Add(time.Minute)
			_ = f.scheduler().Tick(f.ctx)
			if len(f.ports.sent) != 1 {
				t.Fatalf("a record for another %s reached the manager: %+v", tc.name, f.ports.sent)
			}
			if got := f.runTarget(first.Name); got != "" {
				t.Fatalf("a record for another %s became the run's target %q", tc.name, got)
			}
		})
	}
}
