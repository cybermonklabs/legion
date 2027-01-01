package codegraphsched

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

// A withdraw run has no chain until the scheduler finds the index that holds its generation,
// and the scheduler starts no run without a chain. A list run covers every source and has none.
func TestSchedulerStartsNoRunWithoutAChain(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	f.ports.publish(t, f.latest())
	f.tick()
	const generation = "8e38ed3c-89e4-49d0-9dd8-136b13c6ea31"
	var runID string
	requireOK(t, f.db.QueryRow(f.ctx, `insert into codegraph_runs (test, work_key, kind, request, created_at, next_attempt_at)
		values (true, $1, 'withdraw', $2, $3, $3) returning run_id::text`,
		"withdraw:"+generation, JobRequest{Kind: KindWithdraw, Test: true, Generation: generation}, f.now).Scan(&runID))
	var errs []error
	for range 3 {
		f.now = f.now.Add(10 * time.Minute)
		errs = append(errs, f.scheduler().Tick(f.ctx))
	}
	var attempts int
	var state string
	requireOK(t, f.db.QueryRow(f.ctx, `select (select count(*) from codegraph_attempts where run_id = $1), state
		from codegraph_runs where run_id = $1`, runID).Scan(&attempts, &state))
	if withdrawals := jobsOf(f.ports, KindWithdraw, ""); attempts != 0 || state != "open" || len(withdrawals) != 0 {
		t.Fatalf("the scheduler started the withdraw run that has no chain: attempts=%d state=%s Jobs=%+v ticks=%v",
			attempts, state, withdrawals, errors.Join(errs...))
	}
	if lists := jobsOf(f.ports, KindList, ""); len(lists) == 0 {
		t.Fatal("the scheduler started no list run, which has no chain")
	}
}

// A withdrawal names a generation, not a repository, so its run has neither a chain nor a
// repository until the scheduler finds the index that holds the generation. A run with a
// chain still needs its repository.
func TestInsertRunTakesAWithdrawRequestWithoutARepository(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	const generation = "8e38ed3c-89e4-49d0-9dd8-136b13c6ea31"
	var run runRow
	requireOK(t, writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
		var err error
		run, err = insertRun(f.ctx, tx, JobRequest{Kind: KindWithdraw, Test: true, Generation: generation}, "withdraw:"+generation, f.now)
		return err
	}))
	var chained bool
	var kind, key string
	requireOK(t, f.db.QueryRow(f.ctx, `select chain_id is not null, kind, work_key from codegraph_runs where run_id = $1`, run.id).
		Scan(&chained, &kind, &key))
	if chained || kind != string(KindWithdraw) || key != "withdraw:"+generation {
		t.Fatalf("withdraw run = chained %t, kind %s, key %s; want kind withdraw, key withdraw:%s, no chain", chained, kind, key, generation)
	}
	err := writeTenant(f.ctx, f.db, true, func(tx pgx.Tx) error {
		_, err := insertRun(f.ctx, tx, JobRequest{Kind: KindWithdraw, Test: true, ChainID: f.latest().ChainID, Generation: generation},
			"withdraw-chained:"+generation, f.now)
		return err
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("a withdraw run with a chain and no repository returned %v; want ErrInvalid", err)
	}
}

// A withdrawal is one run of codegraph_runs, with the key withdraw:<generation>: Admin.Withdraw
// makes it without a chain, the scheduler gives it the chain whose index holds the generation and
// starts it, and a done run with the key means that the generation is withdrawn.
func TestAWithdrawalIsOneRunOfCodegraphRuns(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	base := f.latest()
	f.ports.publish(t, base)
	f.tick()
	// West's index lists generation; both indexes know marked only by its withdrawal mark.
	const generation, marked = "8e38ed3c-89e4-49d0-9dd8-136b13c6ea31", "9f49fe4d-9af9-4ae1-8ee9-247c24d7fb42"
	f.ports.indexes[base.ChainID][0][0].Generation = generation
	type run struct{ ID, Chain, State string }
	runs := func(generation string) []run {
		t.Helper()
		rows, err := f.db.Query(f.ctx, `select run_id::text, coalesce(chain_id::text, ''), state from codegraph_runs
			where test and kind = 'withdraw' and work_key = $1 order by created_at, run_id`, "withdraw:"+generation)
		requireOK(t, err)
		found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[run])
		requireOK(t, err)
		return found
	}
	var table *string
	requireOK(t, f.db.QueryRow(f.ctx, `select to_regclass('public.codegraph_withdrawals')::text`).Scan(&table))
	if table != nil {
		t.Errorf("the schema still has %s; a withdrawal is a run of codegraph_runs", *table)
	}

	requireOK(t, f.admin.Withdraw(f.ctx, generation, true))
	requested := runs(generation)
	if len(requested) != 1 || requested[0].Chain != "" || requested[0].State != "open" {
		t.Fatalf("Admin.Withdraw made withdraw runs %+v; want one open run without a chain", requested)
	}
	f.tick()
	jobs := jobsOf(f.ports, KindWithdraw, engineA)
	if got := runs(generation); len(got) != 1 || got[0] != (run{requested[0].ID, base.ChainID, "open"}) ||
		len(jobs) != 1 || jobs[0].RunID != requested[0].ID || jobs[0].Generation != generation {
		t.Fatalf("after a tick the withdraw runs are %+v and its Jobs %+v; want run %s with chain %s and one Job of that run",
			got, jobs, requested[0].ID, base.ChainID)
	}
	f.ports.withdrawn[base.ChainID] = &[2][]string{{generation, marked}, {generation, marked}}
	f.ports.finish(t, jobs[0], regionalSuccess())
	f.tick()
	if got := runs(generation); len(got) != 1 || got[0].State != "done" {
		t.Fatalf("both marks and a receipt left the withdraw runs %+v; want the one run done", got)
	}
	requireOK(t, f.admin.Withdraw(f.ctx, generation, true))
	f.tick()
	if got := runs(generation); len(got) != 1 || len(jobsOf(f.ports, KindWithdraw, engineA)) != 1 {
		t.Fatalf("a repeated withdrawal of a withdrawn generation made runs %+v and Jobs %+v", got, jobsOf(f.ports, KindWithdraw, engineA))
	}

	requireOK(t, f.admin.Withdraw(f.ctx, marked, true))
	f.tick()
	if got := runs(marked); len(got) != 1 || got[0].Chain != base.ChainID || got[0].State != "done" ||
		len(jobsOf(f.ports, KindWithdraw, engineA)) != 1 {
		t.Fatalf("a generation that both indexes mark left withdraw runs %+v and Jobs %+v; want one done run with chain %s and no Job",
			got, jobsOf(f.ports, KindWithdraw, engineA), base.ChainID)
	}
}

// refusingPorts makes the manager refuse the next withdraw Jobs it is asked to create.
type refusingPorts struct {
	*fakePorts
	refusals int
}

func (p *refusingPorts) CreateJob(ctx context.Context, request JobRequest, ownsLease func() error) (Job, error) {
	if request.Kind == KindWithdraw && p.refusals > 0 {
		p.refusals--
		return Job{}, fmt.Errorf("%w: the manager refuses withdraw Job %s", ErrJobRefused, request.Name)
	}
	return p.fakePorts.CreateJob(ctx, request, ownsLease)
}

// The withdraw run is the only record of a withdrawal, so a refused try waits and tries again,
// and the run ends only when both indexes hold the mark.
func TestARefusedWithdrawRunWaits(t *testing.T) {
	f := setup(t)
	f.add(true, engineA)
	f.tick()
	base := f.latest()
	f.ports.publish(t, base)
	f.tick()
	const generation = "8e38ed3c-89e4-49d0-9dd8-136b13c6ea31"
	f.ports.indexes[base.ChainID][0][0].Generation = generation
	f.current = New(f.db, &refusingPorts{fakePorts: f.ports, refusals: 1}, f.clock)
	requireOK(t, f.admin.Withdraw(f.ctx, generation, true))
	tickErr := f.scheduler().Tick(f.ctx)
	var state, outcome string
	var tries int
	read := func() {
		t.Helper()
		requireOK(t, f.db.QueryRow(f.ctx, `select r.state, r.outcome, (select count(*) from codegraph_attempts a where a.run_id = r.run_id)
			from codegraph_runs r where r.test and r.work_key = $1`, "withdraw:"+generation).Scan(&state, &outcome, &tries))
	}
	read()
	if state != "open" || outcome != "refused" || tries != 1 {
		t.Fatalf("a refused withdraw Job left the run %s with outcome %q after %d tries; want it open and waiting (tick: %v)", state, outcome, tries, tickErr)
	}
	f.now = f.now.Add(time.Minute)
	f.tick()
	jobs := jobsOf(f.ports, KindWithdraw, engineA)
	if read(); len(jobs) != 1 || jobs[0].Attempt != 2 || state != "open" || tries != 2 {
		t.Fatalf("after the wait the run is %s after %d tries with Jobs %+v; want the second try's Job", state, tries, jobs)
	}
	f.ports.withdrawn[base.ChainID] = &[2][]string{{generation}, {generation}}
	f.ports.finish(t, jobs[0], regionalSuccess())
	f.tick()
	if read(); state != "done" {
		t.Fatalf("both marks and a receipt left the withdraw run %s (%q)", state, outcome)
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
	for _, tc := range []struct {
		name    string
		outcome string
		outage  bool
	}{
		{"parent-missing", "parent-missing", true},
		{"invariant", "invariant", true},
		{"readable-control", "invariant", false},
		{"missing-initialized-index", "invariant", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(true, engineA)
			f.tick()
			for _, target := range []string{commitA, commitB, commitC, commitD, commitE} {
				if target != commitA {
					f.push(target)
					f.tick()
				}
				if target == commitC {
					f.ports.failWrites = [2]bool{true, true}
				}
				f.ports.publish(t, f.latest())
				f.tick()
			}
			if tc.outcome == "invariant" {
				requireOK(t, f.admin.SetFault(f.ctx, testRepo, Fault{Kind: "invariant"}))
			}
			f.push(commitF)
			f.tick()
			update := f.latest()
			var issued int64
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where test and chain_id = $1`, update.ChainID).Scan(&issued))
			state, err := f.ports.ReadState(f.ctx, Chain{ID: update.ChainID})
			requireOK(t, err)
			if issued != 6 || update.RunSequence != 6 || update.Kind != KindUpdate || update.Target != commitF ||
				state[0].HighestRunSequence != 2 || state[1].HighestRunSequence != 2 || state[0].Newest == nil ||
				update.Predecessor != state[0].Newest.Generation {
				t.Fatalf("fallback fixture needs issued=6 and listed=2 in both regions: issued=%d indexes=%+v update=%+v", issued, state, update)
			}
			f.ports.failWrites = [2]bool{}
			f.ports.blind[1] = tc.outage
			f.ports.indexReadErrors[1] = errors.New("Central index read denied")
			f.push(commitA)
			if tc.outcome == "parent-missing" {
				for _, entry := range f.ports.indexes[update.ChainID][0] {
					f.ports.missing[entry.Generation] = true
				}
				if result := f.ports.publish(t, update); result.Outcome != "parent-missing" {
					t.Fatalf("removing all West parent objects did not reproduce parent-missing: %+v", result)
				}
			} else {
				if update.Fault.Kind != "invariant" {
					t.Fatalf("scheduler did not send the injected invariant fault: %+v", update)
				}
				f.ports.finish(t, update, &Result{Outcome: "invariant"})
			}

			if tc.name == "missing-initialized-index" {
				f.ports.indexMissing[1] = true
				err := f.scheduler().Tick(f.ctx)
				requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where test and chain_id = $1`, update.ChainID).Scan(&issued))
				if issued != 6 || f.latest().Name != update.Name || f.runState(update.Name) != "open" ||
					err == nil || !strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "us-central1") {
					t.Fatalf("missing initialized Central index must block fallback: sequence=%d latest=%s error=%v", issued, f.latest().Name, err)
				}
				return
			}
			tickErr := f.scheduler().Tick(f.ctx)
			full := f.latest()
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains where test and chain_id = $1`, update.ChainID).Scan(&issued))
			if full.Kind != KindFull || full.Target != commitF || full.Predecessor != update.Predecessor ||
				full.RunSequence != 7 || full.Attempt != 1 || issued != 7 || f.runState(update.Name) != "fallback" {
				t.Fatalf("fallback must issue 7 from the chain row at 6: jobSequence=%d persisted=%d kind=%s target=%s predecessor=%q updateState=%s error=%v",
					full.RunSequence, issued, full.Kind, full.Target, full.Predecessor, f.runState(update.Name), tickErr)
			}
			if result := f.ports.publish(t, full); result.Buckets[regions[0]].Result != "ok" {
				t.Fatalf("West did not publish full fallback at sequence 7: %+v", result)
			}
			f.ports.blind[1] = false
			f.tick()
			if got := f.latest(); got.Kind != KindUpdate || got.Target != commitA || got.RunSequence != 8 || got.Predecessor == update.Predecessor {
				t.Fatalf("newer push did not continue from the full fallback: %+v", got)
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
			if name == "regional-floor" {
				f.ports.retired[1] = []Entry{{Generation: "central-retired", Commit: commitA, RunSequence: 7}}
				checkSequenceQuarantine(t, f, update.ChainID, 2)
				return
			}
			_, err := f.db.Exec(f.ctx, `update codegraph_attempts set outcome = $2, result = $3 where job_name = $1`,
				update.Name, "parent-missing", f.ports.results[update.Name])
			requireOK(t, err)
			delete(f.ports.jobs, update.Name)
			delete(f.ports.results, update.Name)
			f.now = f.now.Add(25 * time.Hour)
			f.restart()
			f.ports.blind[1] = true
			f.ports.indexReadErrors[1] = errors.New("Central index read denied")
			tickErr := f.scheduler().Tick(f.ctx)
			got := f.latest()
			if got.Kind != KindFull || got.Target != commitB || got.Predecessor != update.Predecessor || got.RunSequence != 3 {
				t.Fatalf("saved fallback must survive Job and receipt expiry with Central unreadable: kind=%s target=%s sequence=%d error=%v",
					got.Kind, got.Target, got.RunSequence, tickErr)
			}
		})
	}
}

func TestEstablishedChainProtectsPersistedSequence(t *testing.T) {
	for _, tc := range []struct {
		name     string
		observed int64
		outage   bool
	}{
		{"higher-readable", 7, false},
		{"higher-with-central-unreadable", 7, true},
		{"equal-readable-control", 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.add(false, engineA)
			f.tick()
			base := f.latest()
			f.ports.publish(t, base)
			f.tick()
			observed := Entry{Generation: "west-observed", Commit: commitC, RunSequence: tc.observed}
			if tc.name == "higher-readable" {
				entries := f.ports.indexes[base.ChainID]
				entries[0] = append(entries[0], observed)
			} else {
				f.ports.retired[0] = []Entry{observed}
			}
			f.ports.blind[1] = tc.outage
			f.ports.indexReadErrors[1] = errors.New("Central index read denied")
			f.push(commitB)
			if tc.observed > 1 {
				checkSequenceQuarantine(t, f, base.ChainID, 1)
				return
			}
			f.tick()
			if got := f.latest(); got.Kind != KindUpdate || got.Target != commitB || got.RunSequence != 2 || len(f.ports.failures) != 0 {
				t.Fatalf("equal observed sequence must allow the next publication without an alert: job=%+v alerts=%v", got, f.ports.failures)
			}
			if result := f.ports.publish(t, f.latest()); result.Buckets[regions[0]].Result != "ok" || result.Buckets[regions[1]].Result != "ok" {
				t.Fatalf("equal observed sequence did not publish in both regions: %+v", result)
			}
		})
	}
}

func checkSequenceQuarantine(t *testing.T, f *fixture, chainID string, want int64) {
	t.Helper()
	before := len(f.ports.created)
	var earlierRuns int
	requireOK(t, f.db.QueryRow(f.ctx, `select count(*) from codegraph_runs where chain_id = $1 and kind in ('full', 'update')`, chainID).Scan(&earlierRuns))
	if earlierRuns == 0 || len(f.ports.failures) != 0 {
		t.Fatalf("invalid sequence quarantine fixture: runs=%d alerts=%v", earlierRuns, f.ports.failures)
	}
	for _, phase := range []string{"first observation", "repeat tick", "restart"} {
		if phase == "restart" {
			f.restart()
		}
		tickErr := f.scheduler().Tick(f.ctx)
		var sequence int64
		var runs int
		requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence,
			(select count(*) from codegraph_runs r where r.test = c.test and r.chain_id = c.chain_id and r.kind in ('full', 'update'))
			from codegraph_chains c where chain_id = $1`, chainID).Scan(&sequence, &runs))
		if sequence != want || runs != earlierRuns || len(f.ports.created) != before {
			t.Errorf("bucket ahead of persisted sequence must stop all publication: phase=%s sequence=%d want=%d newRuns=%d newJobs=%d error=%v",
				phase, sequence, want, runs-earlierRuns, len(f.ports.created)-before, tickErr)
		}
		if len(f.ports.failures) != 1 || f.ports.failures[0] == "" {
			t.Errorf("bucket ahead of persisted sequence must emit exactly one alert: phase=%s alerts=%v error=%v", phase, f.ports.failures, tickErr)
		}
		f.now = f.now.Add(TickInterval)
	}
}

func TestSequenceAllocationWaitsForUnjoinedSeedReceipt(t *testing.T) {
	for _, path := range []struct {
		name          string
		wantKind      JobKind
		priorSequence int64
		priorOutcome  string
		joinedState   string
	}{
		{"ordinary", KindUpdate, 1, "ok", "done"},
		{"update-to-full", KindFull, 2, "invariant", "fallback"},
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

					const reserved = "c03ee8c9-3326-432b-8951-543fdcbfbf3b"
					indexes := f.ports.indexes[base.ChainID]
					for i, region := range regions {
						prefix := fmt.Sprintf("gs://test-%s/v1/%s/repositories/%d/engines/%s/seed-receipts/", region, testRepo, testRepositoryID, engineA)
						indexed := indexes[i][0].Generation
						receipts := map[string]string{prefix + indexed + ".json": indexed}
						if !inventory.joined && i < inventory.receiptRegions {
							receipts[prefix+reserved+".json"] = reserved
						}
						f.ports.seedReceipts[i] = receipts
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
					wantParent := indexes[0][0].Generation
					if path.wantKind == KindFull {
						wantParent = prior.Predecessor
					}
					got := f.latest()
					want := path.priorSequence + 1
					if sequence != want || runs != before+1 || builds != before+1 || state != path.joinedState || outcome != path.priorOutcome ||
						got.RunSequence != want || got.Kind != path.wantKind || got.Target != commitB || got.Predecessor != wantParent || err != nil {
						t.Fatalf("initialized chain must allocate from its row despite seed receipt inventory: sequence=%d want=%d jobSequence=%d kind=%s target=%s predecessor=%q state=%q outcome=%q runs=%d builds=%d error=%v",
							sequence, want, got.RunSequence, got.Kind, got.Target, got.Predecessor, state, outcome, runs, builds, err)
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
			if name == "fallback" {
				f.tick()
				f.ports.finish(t, f.latest(), &Result{Outcome: "parent-missing"})
			}
			_, err := f.db.Exec(f.ctx, `update codegraph_chains set last_run_sequence = $1 where chain_id = $2`, int64(math.MaxInt64), f.latest().ChainID)
			requireOK(t, err)
			before := len(f.ports.builds())
			err = f.scheduler().Tick(f.ctx)
			var sequence int64
			requireOK(t, f.db.QueryRow(f.ctx, `select last_run_sequence from codegraph_chains`).Scan(&sequence))
			if sequence != math.MaxInt64 || len(f.ports.builds()) != before || err == nil ||
				!strings.Contains(err.Error(), "UNKNOWN") || !strings.Contains(err.Error(), "sequence exhausted") {
				t.Fatalf("unrepresentable next sequence was not refused: sequence=%d error=%v", sequence, err)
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
