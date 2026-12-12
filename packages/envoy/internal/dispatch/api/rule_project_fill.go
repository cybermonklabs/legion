package api

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ruleProjectFillLease names the lease each pass of the copied-project fill runs
// under (store.FillRuleProjects, plan section 6): one process of a roll makes a pass, since two
// would each walk every row of R1's class behind the other's commits, and a pass that holds its
// batches' locks beside another's would only meet its refusals. Lower case and hyphenated, saying
// what the pass does, as every lease name is (store.LeasePoolSize's comment lists them).
const ruleProjectFillLease = "rule-project-fill"

// ruleProjectFillRetry is the leased fill's retry: how long a process waits before it tries for
// the lease again after a try that found it held, or before it reads the fleet again while an
// earlier build may serve; and how often the watcher reads the switch. A minute: what a private
// project's readers pay while the copies are off is #6138's cost for each row, which lasts until a
// full pass ends, so the watcher reads often; each read is one row of three one-row tables, a
// round trip a minute per process.
//
// It runs on the caller's clock (runRuleProjectFillOn), so a test moves a fake to the next try.
const ruleProjectFillRetry = time.Minute

// RunRuleProjectFill runs the pass this start of Dispatch owes R1's copies under
// ruleProjectFillLease, and then watches the switch for as long as ctx lasts. The boot starts it
// in the background (cmd/dispatch/startup_store_loops.go), so neither the pass nor the watch holds the process's
// readiness or its start.
//
// The pass is store.FillRuleProjects': a full pass where no full pass has ended since the copies
// were last turned off, which waits while a build without the copies may serve, turns writing on,
// waits for every transaction older than its switch, sets every copy and turns reading on;
// otherwise the pass at start, which sets each empty copy whose lookup now answers a project. A
// process that starts while another's pass holds the lease keeps its own pending, retrying the
// lease every ruleProjectFillRetry, and runs it once the holder returns: each process holds one
// pending pass at most, and loses it where it ends first. The loop is runLeasedFill's
// (api/leased_fill.go), which says why it tries again rather than once.
//
// Once its pass has run, the watcher, outside the lease, reads the switch every
// ruleProjectFillRetry (store.Store.RuleProjectFillState): a generation past the one the newest
// full pass recorded, or writing off, means an earlier build arrived or the last graceful
// deregistration turned the copies off (a stalled peer read as gone among them), and it takes the
// lease and runs a full pass once the fleet is one build. The pass's and the watcher's lines carry
// commit, the process's build.
//
// It is the server's own work, so it marks ctx as such (store.WithSystemWork): its statements run
// on the system pool as the owner.
func RunRuleProjectFill(ctx context.Context, database *store.Store, leases duty.Leases, commit string) {
	ctx = store.WithSystemWork(ctx)
	runRuleProjectFillOn(ctx, clock.Real(), database, leases, store.RuleProjectFill{Commit: commit}, database.RuleProjectFillState)
}

// runRuleProjectFillOn is RunRuleProjectFill with its waits on c, the fill's settings fill, and
// the watcher's read of the switch state, so a test moves a fake clock to the next try, runs the
// fill with a smaller batch and its own logger, and takes the watcher's read out for its negative
// control.
func runRuleProjectFillOn(ctx context.Context, c clock.Clock, database *store.Store, leases duty.Leases, fill store.RuleProjectFill,
	state func(context.Context) (store.RuleProjectFillState, error)) {
	log := fill.Logger
	if log == nil {
		log = slog.Default()
	}
	pass := fillLoop{
		// A pass that finds a build without the copies may still serve answers
		// ErrRuleProjectFleetNotOneBuild (waits): the loop gives the lease back and tries again at
		// the retry, so the wait holds no lease.
		fill:  func(ctx context.Context) (int64, error) { return fill.Run(ctx, database) },
		waits: store.ErrRuleProjectFleetNotOneBuild,
		// This process's pass is pending until it has run, whatever another process's pass did, so
		// the read of done answers false; it reads the record only so that a record gone stops the
		// loop (progressRowGone).
		done: func(ctx context.Context) (bool, error) {
			_, err := database.RuleProjectFillState(ctx)
			return false, err
		},
		retry:          ruleProjectFillRetry,
		gone:           store.ErrRuleProjectFillGone,
		table:          "rule_project_fill",
		failedLine:     "dispatch: the rule project fill failed",
		doneFailedLine: "dispatch: reading the rule project fill's record failed",
		goneLine:       "dispatch: the rule project fill has no record to read, so this process will not fill the copied projects again",
	}
	runLeasedFill(ctx, c, leases, ruleProjectFillLease, pass)
	full := pass
	// A full pass the watcher starts is done once the switch reads no full pass owed, whichever
	// process ended it.
	full.done = func(ctx context.Context) (bool, error) {
		st, err := database.RuleProjectFillState(ctx)
		return err == nil && !st.Due(), err
	}
	for {
		if c.Sleep(ctx, duty.Jittered(ruleProjectFillRetry)) != nil {
			return
		}
		st, err := state(ctx)
		if err != nil {
			if ctx.Err() != nil || pass.progressRowGone(err) {
				return
			}
			log.Error("dispatch: the rule project fill's watcher could not read the switch", "error", err, "commit", fill.Commit)
			continue
		}
		if !st.Due() {
			continue
		}
		if st.Moved() {
			log.Info("dispatch: the rule project fill saw an earlier build turn the copies off",
				"generation", st.Generation, "arrived_commit", st.ArrivedCommit, "commit", fill.Commit)
		}
		runLeasedFill(ctx, c, leases, ruleProjectFillLease, full)
	}
}
