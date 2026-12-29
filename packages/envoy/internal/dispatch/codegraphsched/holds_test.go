package codegraphsched

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const holdRepoID = 711

func enrollHoldSource(t *testing.T, f *fixture, id int64, repo string, test bool) {
	t.Helper()
	requireOK(t, f.admin.AddSource(f.ctx, Source{RepositoryID: id, Repo: repo, DefaultBranch: "main", Test: test}))
}

func TestReplacementHoldScopeAndExpiry(t *testing.T) {
	f := setup(t)
	enrollHoldSource(t, f, holdRepoID, testRepo, true)
	enrollHoldSource(t, f, 722, "example/another", true)
	enrollHoldSource(t, f, holdRepoID, testRepo, false)
	for _, e := range []Engine{engine(engineA, true), engine(engineB, true), engine(engineA, false)} {
		requireOK(t, f.admin.AddEngine(f.ctx, e))
	}
	expiry := f.now.Add(time.Minute)
	_, err := f.db.Exec(f.ctx, `update codegraph_chains set replacement_hold_until = $1 where test and repository_id = 711 and engine_hash = $2`, expiry, engineA)
	requireOK(t, err)
	f.tick()
	if got := len(f.ports.builds()); got != 4 {
		t.Fatalf("created %d builds, want both other test sources/engines and the production twin to produce four", got)
	}
	for _, job := range f.ports.builds() {
		if job.Test && job.Source.RepositoryID == holdRepoID && job.Engine.Hash == engineA {
			t.Fatalf("held pair was submitted: %s", job.Name)
		}
	}
	var testRevisions, productionRevisions []int64
	for _, job := range jobsOf(f.ports, KindList, "") {
		if job.Test {
			testRevisions = append(testRevisions, job.List.Revision)
		} else {
			productionRevisions = append(productionRevisions, job.List.Revision)
		}
	}
	slices.Sort(testRevisions)
	if !slices.Equal(testRevisions, []int64{1, 2}) || !slices.Equal(productionRevisions, []int64{1}) {
		t.Fatalf("hold interrupted list publication: test revisions %v and production revisions %v", testRevisions, productionRevisions)
	}
	f.now = expiry
	f.tick()
	if got := f.latest(); !got.Test || got.Source.RepositoryID != holdRepoID || got.Engine.Hash != engineA || got.Kind != KindFull || got.Fault.Kind != "" {
		t.Fatalf("held full build did not resume at expiry: %+v", got)
	}
}

func TestReplacementHoldBlocksRepairAndPreservesAnAdmittedRetry(t *testing.T) {
	f := setup(t)
	enrollHoldSource(t, f, holdRepoID, testRepo, true)
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineA, true)))
	f.tick()
	base := f.latest()
	f.ports.publish(t, base)
	f.tick()
	f.ports.head = commitB
	scope := HoldScope{Kind: HoldReplacement, Test: true, RepositoryID: holdRepoID, EngineHash: engineA}
	requireOK(t, f.admin.SetHold(f.ctx, scope, 3600, false))
	f.repair()
	f.tick()
	if got := len(f.ports.builds()); got != 1 {
		t.Fatalf("repair started an update while held: %d builds", got)
	}
	requireOK(t, f.admin.ClearHold(f.ctx, scope))
	f.repair()
	f.tick()
	update := f.latest()
	if update.Kind != KindUpdate || update.Target != commitB {
		t.Fatalf("repair did not resume after clear: %+v", update)
	}
	requireOK(t, f.admin.SetHold(f.ctx, scope, 3600, false))
	status, err := f.admin.InspectHold(f.ctx, scope)
	requireOK(t, err)
	if !status.Active || status.Drained || len(status.WriterJobs) != 1 || status.WriterJobs[0] != update.Name {
		t.Fatalf("inspect missed the admitted writer: %+v", status)
	}
	f.ports.finish(t, update, &Result{Outcome: "source"})
	f.tick()
	f.now = f.now.Add(time.Minute)
	f.repair()
	f.tick()
	if got := len(f.ports.builds()); got != 2 {
		t.Fatalf("retry was submitted while held: %d builds", got)
	}
	status, err = f.admin.InspectHold(f.ctx, scope)
	requireOK(t, err)
	if !status.Active || !status.Drained || len(status.WriterJobs) != 0 {
		t.Fatalf("finished attempt did not drain: %+v", status)
	}
	requireOK(t, f.admin.ClearHold(f.ctx, scope))
	f.tick()
	if retry := f.latest(); retry.RunID != update.RunID || retry.Attempt != 2 || retry.Name == update.Name {
		t.Fatalf("clear lost the original update's retry: %+v", retry)
	}
}

func TestReplacementHoldBlocksAnExistingUnsubmittedAttempt(t *testing.T) {
	f := setup(t)
	enrollHoldSource(t, f, holdRepoID, testRepo, true)
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineA, true)))
	requireOK(t, f.scheduler().startDue(f.ctx, f.now))
	attempts, err := f.scheduler().queuedAttempts(f.ctx, f.now)
	requireOK(t, err)
	attempts = slices.DeleteFunc(attempts, func(attempt attemptRow) bool { return !buildKind(attempt.request.Kind) })
	if len(attempts) != 1 || attempts[0].request.Kind != KindFull {
		t.Fatalf("need one pending attempt before arming the hold: %+v", attempts)
	}
	scope := HoldScope{Kind: HoldReplacement, Test: true, RepositoryID: holdRepoID, EngineHash: engineA}
	requireOK(t, f.admin.SetHold(f.ctx, scope, 3600, false))
	f.restart()
	f.tick()
	if got := len(f.ports.builds()); got != 0 {
		t.Fatalf("recovered pending attempt created a writer during the hold: %+v", f.ports.builds())
	}
	status, err := f.admin.InspectHold(f.ctx, scope)
	requireOK(t, err)
	if !status.Active || !status.Drained {
		t.Fatalf("unsubmitted attempt appeared to be an active writer: %+v", status)
	}
	requireOK(t, f.admin.ClearHold(f.ctx, scope))
	f.tick()
	if got := f.latest().Name; got != attempts[0].request.Name {
		t.Fatalf("clear did not resume the pending attempt: got %s, want %s", got, attempts[0].request.Name)
	}
}

func TestRetirementHoldPreservesRowTransitionAndBlocksPhysicalJobs(t *testing.T) {
	f := setup(t)
	enrollHoldSource(t, f, holdRepoID, testRepo, true)
	for _, hash := range []string{engineA, engineB} {
		requireOK(t, f.admin.AddEngine(f.ctx, engine(hash, true)))
	}
	requireOK(t, f.admin.ActivateEngine(f.ctx, engineA, true))
	f.tick()
	for _, job := range f.ports.builds() {
		f.ports.publish(t, job)
	}
	f.tick()
	f.now = f.now.Add(24 * time.Hour)
	chainRows, err := readChains(f.ctx, f.db, `where c.test and c.engine_hash = $1`, engineA)
	requireOK(t, err)
	if len(chainRows) != 1 {
		t.Fatalf("need a single target chain: %+v", chainRows)
	}
	requireOK(t, writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
		return scheduleRetirementHoldControl(f, tx, chainRows[0])
	}))
	scope := HoldScope{Kind: HoldRetirement, Test: true, EngineHash: engineA}
	requireOK(t, f.admin.SetHold(f.ctx, scope, 3600, true))
	f.tick()
	if len(jobsOf(f.ports, KindBucketGC, engineA)) != 0 || len(jobsOf(f.ports, KindBucketGC, engineB)) != 1 {
		t.Fatalf("retirement hold did not distinguish already queued collection from another engine: %+v", f.ports.created)
	}
	requireOK(t, f.admin.RetireEngine(f.ctx, engineA, true))
	f.tick()
	status, err := f.admin.InspectHold(f.ctx, scope)
	requireOK(t, err)
	if !status.Active || !status.Drained || status.EngineState != Retired || len(jobsOf(f.ports, KindRetire, engineA)) != 0 {
		t.Fatalf("row retirement and physical retirement did not separate: %+v", status)
	}
	f.now = f.now.Add(time.Hour)
	f.tick()
	if len(jobsOf(f.ports, KindRetire, engineA)) != 1 {
		t.Fatal("physical retirement did not resume at expiry")
	}
}

func scheduleRetirementHoldControl(f *fixture, tx pgx.Tx, chain chainState) error {
	_, err := enqueueAuxiliary(f.ctx, tx, chain.request(KindBucketGC), "bucket-gc:"+chain.ID, f.now)
	return err
}

func TestHoldsRefuseProductionAndUnknownTestTargets(t *testing.T) {
	f := setup(t)
	enrollHoldSource(t, f, holdRepoID, testRepo, false)
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineA, false)))
	for _, tc := range []struct {
		scope      HoldScope
		disposable bool
		want       error
	}{
		{HoldScope{Kind: HoldReplacement, RepositoryID: holdRepoID, EngineHash: engineA}, false, ErrInvalid},
		{HoldScope{Kind: HoldReplacement, Test: true, RepositoryID: holdRepoID, EngineHash: engineA}, false, ErrNotFound},
		{HoldScope{Kind: HoldRetirement, Test: true, EngineHash: engineA}, true, ErrNotFound},
	} {
		if err := f.admin.SetHold(f.ctx, tc.scope, 60, tc.disposable); !errors.Is(err, tc.want) {
			t.Fatalf("arm %+v: got %v, want %v", tc.scope, err, tc.want)
		}
	}
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineA, true)))
	requireOK(t, f.admin.AddEngine(f.ctx, engine(engineB, true)))
	if err := f.admin.SetHold(f.ctx, HoldScope{Kind: HoldRetirement, Test: true, EngineHash: engineA}, 60, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("retirement accepted a hash enrolled in production: %v", err)
	}
	if err := f.admin.SetHold(f.ctx, HoldScope{Kind: HoldRetirement, Test: true, EngineHash: engineB}, 60, false); !errors.Is(err, ErrInvalid) {
		t.Fatalf("retirement accepted an engine without a disposable designation: %v", err)
	}
	f.tick()
	if got := f.latest(); got.Test || got.Engine.Hash != engineA {
		t.Fatalf("refused holds interfered with the production builder: %+v", got)
	}
}
