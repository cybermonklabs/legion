package codegraphsched

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"
)

func jobsOf(ports *fakePorts, kind JobKind, hash string) []JobRequest {
	var jobs []JobRequest
	for _, job := range ports.created {
		if job.Kind == kind && (hash == "" || job.Engine.Hash == hash) {
			jobs = append(jobs, job)
		}
	}
	return jobs
}

func regionalSuccess() *Result {
	return &Result{Buckets: map[string]BucketResult{"us-west1": {Result: "ok"}, "us-central1": {Result: "ok"}}}
}

func TestWithdrawalWaitsForBothIndexMarks(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	base := f.latest()
	f.ports.publish(t, base)
	f.tick()
	generation := "8e38ed3c-89e4-49d0-9dd8-136b13c6ea31"
	entries := f.ports.indexes[base.ChainID]
	entries[0][0].Generation = generation
	if err := f.admin.Withdraw(f.ctx, "bad-generation", true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("withdrawal with an invalid generation returned %v", err)
	}
	requireOK(t, f.admin.Withdraw(f.ctx, generation, true))
	f.tick()
	withdrawals := jobsOf(f.ports, KindWithdraw, engineA)
	if len(withdrawals) != 1 || !withdrawals[0].Test || withdrawals[0].Generation != generation {
		t.Fatalf("scheduled withdrawal jobs = %+v", withdrawals)
	}
	f.ports.withdrawn[base.ChainID] = &[2][]string{{generation}, {}}
	f.ports.finish(t, withdrawals[0], regionalSuccess())
	f.tick()
	if got := f.runState(withdrawals[0].Name); got != "open" {
		t.Fatalf("one mark completed withdrawal: state=%s", got)
	}
	f.now = f.now.Add(time.Minute)
	f.tick()
	withdrawals = jobsOf(f.ports, KindWithdraw, engineA)
	if len(withdrawals) != 2 || withdrawals[1].Attempt != 2 || withdrawals[0].Name == withdrawals[1].Name {
		t.Fatalf("withdrawal did not retry with a distinct Job: %+v", withdrawals)
	}
	f.ports.withdrawn[base.ChainID][1] = []string{generation}
	f.ports.finish(t, withdrawals[1], nil)
	f.tick()
	if got := f.runState(withdrawals[0].Name); got != "open" {
		t.Fatalf("both marks completed withdrawal without a receipt: state=%s", got)
	}
	f.now = f.now.Add(2 * time.Minute)
	f.tick()
	withdrawals = jobsOf(f.ports, KindWithdraw, engineA)
	if len(withdrawals) != 3 || withdrawals[2].Attempt != 3 {
		t.Fatalf("withdrawal without a receipt did not retry: %+v", withdrawals)
	}
	f.ports.finish(t, withdrawals[2], regionalSuccess())
	f.tick()
	if got := f.runState(withdrawals[0].Name); got != "done" {
		t.Fatalf("both marks and a receipt left withdrawal in %s", got)
	}
	requireOK(t, f.admin.Withdraw(f.ctx, generation, true))
	f.tick()
	if got := jobsOf(f.ports, KindWithdraw, engineA); len(got) != 3 {
		t.Fatalf("repeated operation created extra job: %+v", got)
	}
}

func TestRetirementWaitsForEveryBuildBeforeDailyCollection(t *testing.T) {
	f := setup(t)
	f.add(false, engineA, engineB)
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "example/another", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main"}))
	requireOK(t, f.admin.ActivateEngine(f.ctx, engineA, false))
	requireOK(t, f.admin.ActivateEngine(f.ctx, engineB, false))
	f.tick()
	old := jobsOf(f.ports, KindFull, engineA)
	if len(old) != 2 {
		t.Fatalf("need live builds of the old engine for two sources: %+v", old)
	}
	f.now = f.now.Add(7*24*time.Hour - time.Second)
	f.tick()
	if len(jobsOf(f.ports, KindRetire, engineA)) != 0 {
		t.Fatal("old engine retired before the grace interval")
	}
	for _, job := range jobsOf(f.ports, KindBucketGC, engineA) {
		f.ports.finish(t, job, regionalSuccess())
	}
	f.now = f.now.Add(time.Second)
	f.ports.publish(t, old[0])
	f.tick()
	if len(jobsOf(f.ports, KindRetire, engineA)) != 0 {
		t.Fatal("retirement overlapped the old engine's other live build")
	}
	f.ports.publish(t, old[1])
	f.tick()
	retirements := jobsOf(f.ports, KindRetire, engineA)
	if len(retirements) != 2 {
		t.Fatalf("retirement did not cover both chains: %+v", retirements)
	}
	for _, job := range retirements {
		f.ports.finish(t, job, regionalSuccess())
	}
	f.tick()
	before := len(jobsOf(f.ports, KindBucketGC, engineA))
	f.now = f.now.Add(24*time.Hour - time.Second)
	f.tick()
	if got := len(jobsOf(f.ports, KindBucketGC, engineA)); got != before {
		t.Fatalf("retired index collected too early: %d jobs before, %d now", before, got)
	}
	f.now = f.now.Add(time.Second)
	f.tick()
	collections := jobsOf(f.ports, KindBucketGC, engineA)[before:]
	if len(collections) != 2 {
		t.Fatalf("daily collection did not cover retired chains: %+v", collections)
	}
	for _, job := range collections {
		delete(f.ports.indexes, job.ChainID)
		f.ports.finish(t, job, regionalSuccess())
	}
	f.tick()
	f.now = f.now.Add(24 * time.Hour)
	f.tick()
	if got := len(jobsOf(f.ports, KindBucketGC, engineA)); got != before+2 {
		t.Fatalf("retired chain with no objects collected again: %d jobs", got)
	}
}

func TestUpdateFallbackPreservesTargetAndPredecessor(t *testing.T) {
	for _, outcome := range []string{"parent-missing", "invariant"} {
		t.Run(outcome, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			f.ports.publish(t, f.latest())
			f.tick()
			f.push(commitB)
			f.tick()
			update := f.latest()
			if update.Kind != KindUpdate || update.Predecessor == "" {
				t.Fatalf("expected an update with a parent candidate: %+v", update)
			}
			f.push(commitC)
			f.ports.finish(t, update, &Result{Outcome: outcome})
			f.ports.indexMissing[1] = true
			err := f.scheduler().Tick(f.ctx)
			if got := f.latest(); got.Name != update.Name || err == nil || !strings.Contains(err.Error(), "UNKNOWN") ||
				!strings.Contains(err.Error(), "us-central1") {
				t.Fatalf("fallback advanced with a missing Central index: job=%s error=%v", got.Name, err)
			}
			f.ports.indexMissing[1] = false
			f.ports.blind[1] = true
			f.ports.indexReadErrors[1] = errors.New("Central index read denied")
			err = f.scheduler().Tick(f.ctx)
			var sequence int64
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains`).Scan(&sequence))
			if got := f.latest(); got.Name != update.Name || sequence != update.RunSequence || f.runState(update.Name) != "open" {
				t.Fatalf("fallback allocated with Central unreadable: sequence=%d latest=%s error=%v", sequence, got.Name, err)
			}
			if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
				t.Fatalf("unreadable Central index did not block fallback with UNKNOWN: %v", err)
			}
			f.ports.blind[1] = false
			f.ports.indexReadErrors[1] = nil
			f.tick()
			full := f.latest()
			if full.Kind != KindFull || full.Target != commitB || full.Predecessor != update.Predecessor || full.RunSequence != 3 || full.Attempt != 1 {
				t.Fatalf("full fallback lost original target or predecessor: %+v", full)
			}
			f.ports.publish(t, full)
			f.tick()
			if got := f.latest(); got.Kind != KindUpdate || got.Target != commitC || got.RunSequence != 4 || got.Predecessor == update.Predecessor {
				t.Fatalf("push did not continue from the full fallback: %+v", got)
			}
		})
	}
}

func TestUpdateFallbackRetainsVerifiedTargetAndUsesRegionalSequenceFloor(t *testing.T) {
	for _, name := range []string{"expired-job", "regional-floor"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			f.ports.publish(t, f.latest())
			f.tick()
			f.push(commitB)
			f.tick()
			update := f.latest()
			f.push(commitC)
			f.ports.finish(t, update, &Result{Outcome: "parent-missing"})
			wantSequence := int64(3)
			if name == "expired-job" {
				f.ports.blind[1] = true
				err := f.scheduler().Tick(f.ctx)
				if err == nil || !strings.Contains(err.Error(), "UNKNOWN") || f.runState(update.Name) != "open" {
					t.Fatalf("fallback did not remain pending while Central was unreadable: %v", err)
				}
				delete(f.ports.jobs, update.Name)
				delete(f.ports.results, update.Name)
				f.now = f.now.Add(25 * time.Hour)
				f.restart()
				f.ports.blind[1] = false
			} else {
				f.ports.retired[1] = []Entry{{Generation: "central-retired", Commit: commitA, RunSequence: 7}}
				wantSequence = 8
			}
			f.tick()
			got := f.latest()
			if got.Kind != KindFull || got.Target != commitB || got.Predecessor != update.Predecessor || got.RunSequence != wantSequence {
				t.Fatalf("fallback did not keep target, predecessor and regional floor: kind=%s target=%s sequence=%d want=%d", got.Kind, got.Target, got.RunSequence, wantSequence)
			}
		})
	}
}

func TestSequenceAllocationWaitsForUnjoinedSeedReceipt(t *testing.T) {
	for _, path := range []struct {
		name          string
		wantKind      JobKind
		priorSequence int64
		priorOutcome  string
		blockedState  string
		joinedState   string
	}{
		{"ordinary", KindUpdate, 1, "ok", "done", "done"},
		{"update-to-full", KindFull, 2, "invariant", "open", "fallback"},
	} {
		t.Run(path.name, func(t *testing.T) {
			for _, inventory := range []struct {
				name           string
				receiptRegions int
				joined         bool
			}{
				{"mirrored", 2, false},
				{"west-only", 1, false},
				{"joined", 2, true},
			} {
				t.Run(inventory.name, func(t *testing.T) {
					f := setup(t)
					f.add(true, engineA)
					f.tick()
					base := f.latest()
					if base.Kind != KindFull || base.RunSequence != 1 {
						t.Fatalf("need a full build at sequence 1: kind=%s sequence=%d", base.Kind, base.RunSequence)
					}
					f.ports.publish(t, base)
					f.tick()
					f.push(commitB)
					prior := base
					if path.wantKind == KindFull {
						f.tick()
						prior = f.latest()
						if prior.Kind != KindUpdate || prior.RunSequence != 2 || prior.Predecessor == "" {
							t.Fatalf("need an update at sequence 2: kind=%s sequence=%d predecessor=%q", prior.Kind, prior.RunSequence, prior.Predecessor)
						}
						f.ports.finish(t, prior, &Result{Outcome: "invariant"})
					}

					indexed := Entry{Generation: "8c4476c4-c498-450e-ae26-900d2a755e5b", Commit: commitC, RunSequence: 2}
					reserved := Entry{Generation: "c03ee8c9-3326-432b-8951-543fdcbfbf3b", Commit: commitD, RunSequence: 3}
					indexes := f.ports.indexes[base.ChainID]
					for i, region := range regions {
						prefix := fmt.Sprintf("gs://test-%s/v1/%s/repositories/%d/engines/%s/seed-receipts/", region, testRepo, testRepositoryID, engineA)
						receipts := map[string]string{prefix + indexed.Generation + ".json": indexed.Generation}
						indexes[i] = append(indexes[i], indexed)
						if i < inventory.receiptRegions {
							receipts[prefix+reserved.Generation+".json"] = reserved.Generation
						}
						f.ports.seedReceipts[i] = receipts
						if inventory.joined {
							indexes[i] = append(indexes[i], reserved)
						}
					}

					before := len(f.ports.builds())
					err := f.scheduler().Tick(f.ctx)
					var sequence int64
					var state, outcome string
					var runs int
					requireOK(t, f.db.QueryRow(f.ctx, `
						select c.last_run_sequence, r.state, a.outcome,
						       (select count(*) from codegraph_runs b
						        where b.test = c.test and b.chain_id = c.chain_id and b.kind in ('full', 'update'))
						from codegraph_chains c
						join codegraph_runs r using (test, chain_id)
						join codegraph_attempts a using (run_id)
						where a.job_name = $1`, prior.Name).Scan(&sequence, &state, &outcome, &runs))
					builds := len(f.ports.builds())
					if !inventory.joined {
						if sequence != path.priorSequence || runs != before || builds != before || state != path.blockedState ||
							outcome != path.priorOutcome || err == nil || !strings.Contains(err.Error(), "seed-receipt-unjoined") ||
							!strings.Contains(err.Error(), reserved.Generation) {
							t.Fatalf("unjoined seed receipt must block sequence allocation: sequence=%d want=%d state=%q outcome=%q runs=%d builds=%d error=%v",
								sequence, path.priorSequence, state, outcome, runs, builds, err)
						}
						return
					}
					wantParent := reserved.Generation
					if path.wantKind == KindFull {
						wantParent = prior.Predecessor
					}
					got := f.latest()
					if sequence != 4 || runs != before+1 || builds != before+1 || state != path.joinedState || outcome != path.priorOutcome ||
						got.RunSequence != 4 || got.Kind != path.wantKind || got.Target != commitB || got.Predecessor != wantParent || err != nil {
						t.Fatalf("joined seed receipt must allow sequence 4: sequence=%d jobSequence=%d kind=%s target=%s predecessor=%q state=%q outcome=%q runs=%d builds=%d error=%v",
							sequence, got.RunSequence, got.Kind, got.Target, got.Predecessor, state, outcome, runs, builds, err)
					}
				})
			}
		})
	}
}

func TestSequenceAllocationRefusesExhaustedRegionalFloor(t *testing.T) {
	for _, name := range []string{"ordinary", "fallback"} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			f.ports.publish(t, f.latest())
			f.tick()
			f.push(commitB)
			wantSequence := int64(1)
			if name == "fallback" {
				f.tick()
				f.ports.finish(t, f.latest(), &Result{Outcome: "parent-missing"})
				wantSequence = 2
			}
			f.ports.retired[1] = []Entry{{Generation: "central-retired", Commit: commitA, RunSequence: math.MaxInt64}}
			before := len(f.ports.builds())
			err := f.scheduler().Tick(f.ctx)
			var sequence int64
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains`).Scan(&sequence))
			if sequence != wantSequence || len(f.ports.builds()) != before || err == nil ||
				!strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "sequence exhausted") {
				t.Fatalf("unrepresentable next sequence was not refused: sequence=%d want=%d error=%v", sequence, wantSequence, err)
			}
		})
	}
}

func TestEngineRetryIgnoresOlderEngineVerdict(t *testing.T) {
	f := setup(t)
	f.add(false, engineA)
	requireOK(t, f.admin.AddSource(f.ctx, Source{Repo: "example/another", RepositoryID: anotherTestRepositoryID, DefaultBranch: "main"}))
	f.tick()
	builds := f.ports.builds()
	if len(builds) != 2 {
		t.Fatalf("need two open builds, got %d", len(builds))
	}
	f.ports.finish(t, builds[0], &Result{Outcome: "engine-mismatch"})
	f.tick()
	e, err := f.admin.ListEngines(f.ctx, false)
	requireOK(t, err)
	if len(e) != 1 || e[0].State != Broken || len(f.ports.failures) != 1 {
		t.Fatalf("first engine mismatch left engines %+v, alerts %v", e, f.ports.failures)
	}
	requireOK(t, f.admin.RetryEngine(f.ctx, engineA, false))
	f.ports.finish(t, builds[1], &Result{Outcome: "engine-mismatch"})
	f.tick()
	e, err = f.admin.ListEngines(f.ctx, false)
	requireOK(t, err)
	if len(e) != 1 || e[0].State != Preparing || len(f.ports.failures) != 1 {
		t.Fatalf("old engine verdict changed retried engine %+v, alerts %v", e, f.ports.failures)
	}
	created := f.ports.builds()
	if len(created) != 4 || !slices.ContainsFunc(created[2:], func(job JobRequest) bool { return job.Source.Repo == testRepo }) {
		t.Fatalf("retry did not start fresh runs of both chains: %+v", created)
	}
}
