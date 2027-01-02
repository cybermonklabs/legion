//go:build testhooks

package workflow_test

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// INFRA-3663 row check-states-held: the decisions probe, scratch only, do not merge. It runs each
// path of TestAHeldReturnWaitsForTheBaseWrite on the head and on main's overlay, and logs one
// CSHD1 line per path (named dec_<path>) with the decision, the virtual time of the first settle
// that saw a decision other than pass, the branch-head reads and the request counts, and a witness
// line that the path's stimulus was made. Nothing asserts; compare the two runs' lines. The gap_
// paths put a same-base write at 3m30.12, after the head's chain step and before main's retry, which
// comes later by main's settle times; the _then_push paths add a base push that GitHub and the
// record both take at 4m10.

type cshDecPath struct {
	path       heldPath
	horizon    time.Duration
	release    bool
	passedOver func(t *testing.T, run *heldRun)
}

func newCshDecProbe(t *testing.T, path cshDecPath) (*cshD1Probe, func(*heldRun) bool) {
	t.Helper()
	held, after, fired := path.path, func(*testing.T, *heldRun) {}, func(*heldRun) bool { return false }
	if path.passedOver != nil {
		held, after, fired = cshDecPassedOver(held, path.passedOver)
	}
	run := newHeldRun(t, held)
	if path.release {
		heldServeRelease(run)
	}
	after(t, run)
	probe := &cshD1Probe{run: run, decidedAt: -1}
	probe.requests = &cshD1Requests{next: run.github.next, clock: run.clock}
	run.github.next = probe.requests
	hooks := delivery.CheckStatesSettlerHooksForTest(run.settler)
	before := *core.CheckStatesHooksAfterComputeForTest(hooks)
	*core.CheckStatesHooksAfterComputeForTest(hooks) = func(issue string) {
		if before != nil {
			before(issue)
		}
		now := run.clock()
		probe.settles = append(probe.settles, now)
		if probe.decidedAt < 0 && run.r.Decision(t) != "pass" {
			probe.decidedAt = now
		}
	}
	return probe, fired
}

// TestCshProbeDecisions runs every path of TestAHeldReturnWaitsForTheBaseWrite to its horizon and
// logs its decision.
func TestCshProbeDecisions(t *testing.T) {
	t.Parallel()
	revertAndWrite := func(t *testing.T, run *heldRun) {
		heldTip(0)(t, run)
		heldReconcile(t, run)
	}
	var locked atomic.Int64
	move := func(commit, holdWaits bool) func(t *testing.T, run *heldRun) {
		return func(t *testing.T, run *heldRun) {
			waits := apitest.CountRows(t, run.r.f.Database, `select count(*) from (select 1) s where to_regclass('check_states_base_waits') is not null`)
			if !holdWaits || waits == 0 {
				heldMoveToRelease(t, run, commit)
				return
			}
			tx, err := run.r.f.Database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			tag, err := tx.Exec(t.Context(), `select from check_states_owed o where o.issue_key = $1
				and exists (select from check_states_base_waits w where w.mark = o.id) for update`, run.r.f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			locked.Store(tag.RowsAffected())
			heldMoveToRelease(t, run, commit)
		}
	}
	unstamp := func(t *testing.T, run *heldRun) {
		run.r.h.Exec(`update check_state_sets set verification_serial = null where issue_key = $1`, run.r.f.Issue.Key)
	}
	push := func(t *testing.T, run *heldRun) {
		heldTip(1)(t, run)
		heldBasePush(1)(t, run)
	}
	gap := 3*time.Minute + 30*time.Second + 120*time.Millisecond
	otherBase := func(t *testing.T, run *heldRun) {
		apitest.WriteHeadOnBase(t, run.r.f.Database, mergewindowtest.Repo, apitest.SettlementPull+1, run.r.base, "open", run.r.f.Issue.Key, "release")
	}
	for _, path := range []cshDecPath{
		{path: heldPath{name: "nothing_moves", events: []heldEvent{{2 * time.Minute, heldOwe}}}, horizon: 3 * time.Hour},
		{path: heldPath{name: "other_owed_states_publish", events: []heldEvent{{5 * time.Minute, unstamp}}}, horizon: 9 * time.Minute},
		{path: heldPath{name: "moved_to_another_base", ownCommit: true, events: []heldEvent{{2 * time.Minute, move(true, false)}}}, horizon: 4 * time.Minute, release: true},
		{path: heldPath{name: "moved_to_another_base_alone", ownCommit: true, events: []heldEvent{{2 * time.Minute, move(false, false)}}}, horizon: 13 * time.Minute, release: true},
		{path: heldPath{name: "moved_while_another_wake_holds_the_mark", ownCommit: true, events: []heldEvent{{2 * time.Minute, move(true, true)}}}, horizon: 4 * time.Minute, release: true},
		{path: heldPath{name: "moved_while_the_wait_is_stored", ownCommit: true, whileHeld: func(t *testing.T, run *heldRun) { heldMoveToRelease(t, run, false) }}, horizon: time.Minute, release: true},
		{path: heldPath{name: "pushed_to_another_base", events: []heldEvent{{time.Minute, otherBase}, {3 * time.Minute, heldPush("topic")}, {5 * time.Minute, heldPush("release")}}}, horizon: 10 * time.Minute},
		{path: heldPath{name: "pushed_while_the_wait_is_stored", events: []heldEvent{{0, otherBase}}, whileHeld: heldPush("release")}, horizon: time.Minute},
		{path: heldPath{name: "base_push_returns", ownCommit: true, events: []heldEvent{{5 * time.Minute, heldBasePush(1)}}}, horizon: 10 * time.Minute},
		{path: heldPath{name: "recheck_while_held", ownCommit: true, rechecks: 1, events: []heldEvent{{time.Minute, heldBasePush(1)}}}, horizon: 2 * time.Minute},
		{path: heldPath{name: "same_base_after_revert", events: []heldEvent{{3 * time.Minute, heldTip(0)}, {5 * time.Minute, heldReconcile}}}, horizon: 10 * time.Minute},
		{path: heldPath{name: "owed_then_same_base_after_revert", events: []heldEvent{{2 * time.Minute, heldOwe}, {16 * time.Minute, revertAndWrite}}}, horizon: 20 * time.Minute},
		{path: heldPath{name: "base_write_before_the_wait_is_stored", ownCommit: true, whileHeld: heldBasePush(1)}, horizon: 2 * time.Minute},
		{path: heldPath{name: "same_base_written_while_passed_over", events: []heldEvent{{2 * time.Minute, heldOwe}}}, horizon: 5 * time.Minute, passedOver: revertAndWrite},
		{path: heldPath{name: "write_just_after_a_step", events: []heldEvent{{3*time.Minute + 30*time.Second + 500*time.Millisecond, revertAndWrite}}}, horizon: 9 * time.Minute},
		{path: heldPath{name: "gap_write", events: []heldEvent{{gap, revertAndWrite}}}, horizon: 9 * time.Minute},
		{path: heldPath{name: "gap_write_then_push", events: []heldEvent{{gap, revertAndWrite}, {4*time.Minute + 10*time.Second, push}}}, horizon: 9 * time.Minute},
		{path: heldPath{name: "write_after_both_steps_then_push", events: []heldEvent{{3*time.Minute + 30*time.Second + 500*time.Millisecond, revertAndWrite}, {4*time.Minute + 10*time.Second, push}}}, horizon: 9 * time.Minute},
	} {
		t.Run(path.path.name, func(t *testing.T) {
			t.Parallel()
			probe, fired := newCshDecProbe(t, path)
			probe.run.until(t, path.horizon)
			probe.log(t, "dec_"+path.path.name)
			t.Logf("CSHD1 dec_%s witness: events %d of %d, while held %t, passed over %t, locked %d", path.path.name,
				probe.run.next, len(path.path.events), probe.run.wroteWhileHeld, fired(probe.run), locked.Load())
		})
	}
}
