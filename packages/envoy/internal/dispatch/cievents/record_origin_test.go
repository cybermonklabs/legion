package cievents

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func originOf(t *testing.T, pool *store.Pool, sha, reason, name string) Gap {
	t.Helper()
	head := laneHead(t, pool, sha)
	for _, gap := range head.Missing {
		if gap.Reason == reason && (name == "" || gap.Name == name) {
			return gap
		}
	}
	t.Fatalf("Read at %.12s answers no %s gap of %q: %+v", sha, reason, name, head.Missing)
	return Gap{}
}

// The record keeps every gap a commit status holds, and marks each one whose only evidence is a
// commit status (Gap.FromStatus), so the check selection can leave it out (Head.Checks) while the
// merge window and the backfill read it: a status made before the lane's activation, the head held
// as a whole by that status alone or by a hold the intake wrote when a status replaced one made
// before, a status context stored from a marker, a status older than a recorded lane gap at an open
// pull request's head, and a status whose repair gave up. A run made before the activation, or a
// hold of another kind, holds the head for its own sake and stays unmarked. A head whose only facts
// are commit statuses reads known (Head.Known) and status-only (Head.StatusOnly) until the record
// holds a check run, a check suite or a workflow run of it.
//
// Mutants: no gap marked (every status gap reads as a check's); the head gap marked whatever held
// it (the run made before reads as a status's); the intake's hold read whatever its cause (the
// check-run hold reads as a status's); StatusOnly kept after a check run arrives, or not set by a
// status alone.
func TestTheRecordMarksEachGapACommitStatusAloneHolds(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	early, late := activated.Add(-time.Hour), activated.Add(time.Hour)

	statusOnly := headSHA(70)
	statusAt(t, pool, statusOnly, "ci/early", 700, early, 2)
	head := laneHead(t, pool, statusOnly)
	if !head.Known || !head.StatusOnly {
		t.Errorf("a head whose only fact is a status reads known %t and status-only %t, want both", head.Known, head.StatusOnly)
	}
	if gap := originOf(t, pool, statusOnly, GapBeforeActivation, "ci/early"); !gap.FromStatus {
		t.Errorf("the hold of a status made before the activation is not marked a status's: %+v", gap)
	}
	if gap := originOf(t, pool, statusOnly, GapHeadBeforeActivation, ""); !gap.FromStatus {
		t.Errorf("the head held by a status alone is not marked a status's: %+v", gap)
	}
	applyEach(t, pool, runAt(t, testRun{id: 710, suite: 7100, sha: statusOnly, repo: testRepo}, late, late, 3))
	if head := laneHead(t, pool, statusOnly); head.StatusOnly {
		t.Errorf("a head with a check run beside its status reads status-only")
	}
	if gap := originOf(t, pool, statusOnly, GapHeadBeforeActivation, ""); !gap.FromStatus {
		t.Errorf("a run made after the activation turned the status's head hold into a check's: %+v", gap)
	}

	byRun := headSHA(72)
	applyEach(t, pool, runAt(t, testRun{id: 720, suite: 7200, sha: byRun, repo: testRepo}, early, early, 4))
	statusAt(t, pool, byRun, "ci/late", 721, late, 5)
	if gap := originOf(t, pool, byRun, GapHeadBeforeActivation, ""); gap.FromStatus {
		t.Errorf("the head held by a run made before the activation is marked a status's: %+v", gap)
	}
	for _, gap := range laneHead(t, pool, byRun).Missing {
		if gap.Reason == GapBeforeActivation && gap.FromStatus {
			t.Errorf("a gap of the run made before the activation is marked a status's: %+v", gap)
		}
	}

	held := headSHA(73)
	applyEach(t, pool, runAt(t, testRun{id: 730, suite: 7300, sha: held, repo: testRepo}, late, late, 6))
	if _, err := pool.Exec(t.Context(), `insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
		values (1, lower($1), $2, now(), $3, 'replaced-status')`, testRepo, held, contracts.GithubStatusKind); err != nil {
		t.Fatal(err)
	}
	if gap := originOf(t, pool, held, GapHeadBeforeActivation, ""); !gap.FromStatus {
		t.Errorf("the head held by the hold a status's replacement wrote is not marked a status's: %+v", gap)
	}
	if _, err := pool.Exec(t.Context(), `update ci_lane_head_holds set cause_kind = $2 where head_sha = $1`, held, contracts.GithubCheckRun); err != nil {
		t.Fatal(err)
	}
	if gap := originOf(t, pool, held, GapHeadBeforeActivation, ""); gap.FromStatus {
		t.Errorf("the head held by a check run's hold is marked a status's: %+v", gap)
	}

	marked := headSHA(74)
	w := &world{t: t, pool: pool}
	w.statusMarker(marked, "ci/marked", late)
	if gap := originOf(t, pool, marked, GapBodyOmitted, "ci/marked"); !gap.FromStatus {
		t.Errorf("a status context stored from a marker is not marked a status's: %+v", gap)
	}

	behindGap := headSHA(75)
	insertPullRequest(t, pool, 75, behindGap, "open")
	statusAt(t, pool, behindGap, "ci/behind", 750, late, 7)
	insertLaneGap(t, pool, time.Now().Add(time.Hour))
	if gap := originOf(t, pool, behindGap, GapStatusBeforeLaneGap, "ci/behind"); !gap.FromStatus {
		t.Errorf("a status older than a lane gap is not marked a status's: %+v", gap)
	}

	gaveUp := headSHA(76)
	w.openHead(testRepo, 76, gaveUp)
	w.statusMarker(gaveUp, "ci/gave-up", mins(0))
	w.readStatus(gaveUp, "ci/gave-up", mins(1), 502)
	if gap := originOf(t, pool, gaveUp, GapRepairGaveUp, "ci/gave-up"); !gap.FromStatus {
		t.Errorf("a status whose repair gave up is not marked a status's: %+v", gap)
	}
}

// A commit status of a check that Dispatch's or Legion's own processes post is no evidence of any
// check (spec R32), so one made before the lane's activation holds its own context alone: it does
// not hold the head as a whole, so no head gap touches the name of a run made after the activation,
// and a newer status that replaces it writes no hold of the head either. A status of an ordinary
// context does both (the control).
// Mutants: a status of one of the six held as a whole head gap's cause; the replacement of one of
// the six writing a hold.
func TestAStatusOfASelfPostedCheckMadeBeforeTheActivationHoldsNoOtherName(t *testing.T) {
	pool, _ := bareTestPool(t)
	if err := control(t, pool, contracts.LaneActivate, 1, "first", 1); err != nil {
		t.Fatal(err)
	}
	activated := latestActivation(t, pool)
	early, late := activated.Add(-time.Hour), activated.Add(time.Hour)
	seq := uint64(1)
	next := func() uint64 { seq++; return seq }
	headGap := func(gaps []Gap) bool {
		return slices.ContainsFunc(gaps, func(gap Gap) bool { return gap.Reason == GapHeadBeforeActivation })
	}
	for i, row := range []struct {
		context string
		held    bool
	}{
		{checknames.DispatchVerificationCheck, false},
		{checknames.LegionVerificationCheck, false},
		{checknames.LegionVerdictCheck, false},
		{checknames.MergeOrderCheck, false},
		{checknames.MergeWindowCheck, false},
		{checknames.MergeBotCheck, false},
		{"ci/early", true},
	} {
		sha := headSHA(90 + i)
		run := testRun{id: int64(900 + 10*i), suite: int64(9000 + 100*i), sha: sha, repo: testRepo}
		applyEach(t, pool, runAt(t, run, late, late, next()))
		name := storedName(t, pool, run.id)
		statusAt(t, pool, sha, row.context, int64(901+10*i), early, next())
		if !nameHeld(t, pool, sha, row.context) {
			t.Errorf("%s: its status made before the activation does not hold its own context: %v", row.context, reasonsAt(t, pool, sha))
		}
		if got := headGap(laneHead(t, pool, sha).Touching(name)); got != row.held {
			t.Errorf("%s: a status made before the activation holds the run %q by the head gap %t, want %t", row.context, name, got, row.held)
		}
		statusAt(t, pool, sha, row.context, int64(902+10*i), late, next())
		var holds int
		if err := pool.QueryRow(t.Context(), `select count(*) from ci_lane_head_holds where head_sha = $1`, sha).Scan(&holds); err != nil {
			t.Fatal(err)
		}
		if (holds != 0) != row.held || headHeld(t, pool, sha) != row.held {
			t.Errorf("%s: its replacement wrote %d holds and holds the head %t, want held %t", row.context, holds, headHeld(t, pool, sha), row.held)
		}
	}
}
