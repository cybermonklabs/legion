package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const landingMigrations = "db/migrations"

var landingMigrationFiles = mergebot.MigrationFiles{Dir: landingMigrations, Number: `^\d{14}_`}

// numbersWorker is the git worker's answer to a landing's comparison of migration numbers: a clash
// where the request's base and a member's head have one in clashes, as the worker finds where main
// at that base holds the number the head adds; every other member is compared with no clash. It
// passes every other request, a staging build's, to the rig's builder.
type numbersWorker struct {
	*stagingBuilder
	mu      sync.Mutex
	asked   []conflicts.StageRequest
	clashes map[[2]string]conflicts.NumberClash
	old     bool
	err     error
}

func (w *numbersWorker) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if req.Numbers == nil {
		return w.stagingBuilder.Stage(ctx, req)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, req)
	switch {
	case w.err != nil:
		return conflicts.StageAnswer{}, w.err
	case w.old:
		return conflicts.StageAnswer{SHA: "numbers-sha", Tree: "numbers-tree", Commits: []string{"numbers-sha"}}, nil
	}
	answer := conflicts.StageAnswer{Numbers: &conflicts.StageNumbersAnswer{}}
	for _, m := range req.Members {
		if clash, found := w.clashes[[2]string{req.Base, m.Head}]; found {
			clash.Number = m.Number
			answer.Numbers.Clash = &clash
			return answer, nil
		}
		answer.Numbers.Compared++
	}
	answer.SHA, answer.Tree = "numbers-sha", "numbers-tree"
	return answer, nil
}

func (w *numbersWorker) requests() []conflicts.StageRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.asked)
}

// compareNumbers gives r's repository the migration setting and the worker its answers.
func compareNumbers(r *stagingRig) *numbersWorker {
	w := &numbersWorker{stagingBuilder: r.builder, clashes: map[[2]string]conflicts.NumberClash{}}
	r.b.Builder = w
	r.b.Migrations = mergebot.Migrations{stagingRepo: landingMigrationFiles}
	return w
}

func landingDepartures(t *testing.T, r *stagingRig) []mergebot.StagingLeftTold {
	t.Helper()
	s := r.first(t)
	left, err := r.s.DayStagingLeft(t.Context(), stagingRepo, s.StartedAt)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(left, func(l mergebot.StagingLeftTold) bool { return l.Staging != s.ID })
}

// TestALandingRefusesAMigrationNumberMainGainedAfterTheGroupsTest: the group [1 2 3 4] passed its
// test, #1 merged and gave main migration 20270102020000_one, and #2 adds 20270102020000_two. Git
// merges #2 cleanly, since the paths differ, so only the comparison just before #2's merge sees
// that main would then hold two migrations of one number: #2 leaves, naming both files, and the
// others land.
func TestALandingRefusesAMigrationNumberMainGainedAfterTheGroupsTest(t *testing.T) {
	r, g := newLandingRig(t)
	w := compareNumbers(r)
	clash := conflicts.NumberClash{Added: landingMigrations + "/20270102020000_two.up.sql", Held: landingMigrations + "/20270102020000_one.up.sql", Value: "20270102020000_"}
	w.clashes[[2]string{"squash-1-of-1", "head-2"}] = clash
	r.landSteps(t, g, 6)
	if got, want := g.merges(), []string{"merge #1 head-1", "merge #3 head-3", "merge #4 head-4"}; !slices.Equal(got, want) {
		t.Fatalf("merges = %v, want %v; departures=%+v calls=%v logs=%s", got, want, landingDepartures(t, r), g.calls, r.logs.String())
	}
	if !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("the landing did not finish with the others: staging=%+v failure=%q logs=%s", r.first(t), landingFailure(t, r), r.logs.String())
	}
	var left []mergebot.StagingLeftTold
	for _, l := range landingDepartures(t, r) {
		if l.Number == 2 {
			left = append(left, l)
		}
	}
	if len(left) != 1 || left[0].Reason != mergebot.LeftConflict || left[0].Head != "head-2" {
		t.Fatalf("#2's departures = %+v; want one conflict at head-2", left)
	}
	for _, part := range []string{clash.Added, clash.Held, `"20270102020000_"`, "on main", "take a new number"} {
		if !strings.Contains(left[0].Test, part) {
			t.Errorf("#2's departure %q does not name %q", left[0].Test, part)
		}
	}
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, []mergebot.Member{{Number: 2, Head: "head-2"}})
	if err != nil || !slices.Equal(excluded[2], []string{"head-2"}) {
		t.Fatalf("later groups' excluded heads of #2 = %v, %v; want head-2 held out until it changes", excluded, err)
	}
	if lines := logLines(r.logs.String(), "a member leaves its landing", clash.Added, clash.Held); len(lines) != 1 {
		t.Fatalf("log lines naming #2's departure = %q; want one\n%s", lines, r.logs.String())
	}
	var bases []string
	for _, req := range w.requests() {
		if req.Numbers == nil || *req.Numbers != (conflicts.StageNumbers{Dir: landingMigrationFiles.Dir, Pattern: landingMigrationFiles.Number}) ||
			req.Push || req.Token != "test-token" || len(req.Members) != 1 {
			t.Fatalf("a comparison request = %+v; want the repository's setting, one member and no push", req)
		}
		bases = append(bases, req.Base+" "+req.Members[0].Head)
	}
	if want := []string{"base head-1", "squash-1-of-1 head-2", "squash-1-of-1 head-3", "squash-2-of-3 head-4"}; !slices.Equal(bases, want) {
		t.Fatalf("comparisons = %q, want each member compared with main as it stood just before its merge: %q", bases, want)
	}
}

// TestALandingWhoseEveryMemberClashesEnds: each member of the group adds a migration whose number
// main already holds; each leaves, and the landing ends with no merge.
func TestALandingWhoseEveryMemberClashesEnds(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	w := compareNumbers(r)
	w.clashes[[2]string{"base", "head-1"}] = conflicts.NumberClash{Added: landingMigrations + "/20270102020000_one.up.sql", Held: landingMigrations + "/20270102020000_main.up.sql", Value: "20270102020000_"}
	w.clashes[[2]string{"base", "head-2"}] = conflicts.NumberClash{Added: landingMigrations + "/20270102020000_two.up.sql", Held: landingMigrations + "/20270102020000_main.up.sql", Value: "20270102020000_"}
	r.landSteps(t, g, 4)
	if got := g.merges(); len(got) != 0 {
		t.Fatalf("merges = %v, want none", got)
	}
	if failure := landingFailure(t, r); !strings.Contains(failure, "every member left the landing") {
		t.Fatalf("landing failure = %q, want every member gone; departures=%+v logs=%s", failure, landingDepartures(t, r), r.logs.String())
	}
	if got := len(landingDepartures(t, r)); got != 2 {
		t.Fatalf("departures = %+v, want both members", landingDepartures(t, r))
	}
}

// TestALandingMergesNothingWithoutAComparisonOfItsMigrationNumbers: a worker that answers with no
// comparison (older than it), one that fails, and git that cannot merge the member all keep the
// merge from happening; only an answer that compared the member lets it merge.
func TestALandingMergesNothingWithoutAComparisonOfItsMigrationNumbers(t *testing.T) {
	t.Run("a worker older than the comparison", func(t *testing.T) {
		r, g := newLandingRig(t)
		w := compareNumbers(r)
		w.old = true
		r.landSteps(t, g, 2)
		if got := g.merges(); len(got) != 0 || len(w.requests()) == 0 {
			t.Fatalf("merges = %v after %d comparisons; want none while the worker compares nothing", got, len(w.requests()))
		}
		if failure := landingFailure(t, r); failure != "" {
			t.Fatalf("the landing failed: %q; want it to wait for a worker that compares", failure)
		}
		w.mu.Lock()
		w.old = false
		w.mu.Unlock()
		r.landSteps(t, g, 6)
		if got := g.merges(); len(got) != 4 || !landed(t, r) {
			t.Fatalf("after the worker compared, merges = %v landed=%t logs=%s", got, landed(t, r), r.logs.String())
		}
	})
	t.Run("a worker that fails", func(t *testing.T) {
		r, g := newLandingRig(t)
		w := compareNumbers(r)
		w.err = errors.New("worker 503")
		r.landSteps(t, g, 2)
		if got := g.merges(); len(got) != 0 || landingFailure(t, r) != "" {
			t.Fatalf("merges = %v failure = %q; want none and a landing that waits", got, landingFailure(t, r))
		}
	})
	t.Run("git that cannot merge the member", func(t *testing.T) {
		r, g := newLandingRig(t)
		r.b.Builder = conflictingNumbers{compareNumbers(r)}
		r.landSteps(t, g, 2)
		if got := g.merges(); len(got) != 0 {
			t.Fatalf("merges = %v, want none", got)
		}
		if failure := landingFailure(t, r); !strings.Contains(failure, "cannot compare its migration numbers") {
			t.Fatalf("landing failure = %q, want the comparison named", failure)
		}
	})
}

type conflictingNumbers struct{ *numbersWorker }

func (c conflictingNumbers) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	answer, err := c.numbersWorker.Stage(ctx, req)
	if req.Numbers != nil && err == nil {
		answer = conflicts.StageAnswer{Conflict: &conflicts.StageConflict{Number: req.Members[0].Number, Files: []string{"f"}, FileCount: 1}, Numbers: &conflicts.StageNumbersAnswer{}}
	}
	return answer, err
}

// TestALandingWithNoMigrationSettingAsksNoComparison: a repository the setting does not name lands
// as before, and the worker is asked nothing at its merges.
func TestALandingWithNoMigrationSettingAsksNoComparison(t *testing.T) {
	r, g := newLandingRig(t)
	w := compareNumbers(r)
	r.b.Migrations = mergebot.Migrations{"acme/other": landingMigrationFiles}
	r.landSteps(t, g, 6)
	if got := g.merges(); len(got) != 4 || !landed(t, r) || len(w.requests()) != 0 {
		t.Fatalf("merges = %v landed=%t comparisons=%d; want the landing of before and no comparison", got, landed(t, r), len(w.requests()))
	}
}

// TestALandingComparesAStackUnitOnItsLayerBelow: the comparison of a stack's unit carries each
// layer on the one below it, as the staging build merged it.
func TestALandingComparesAStackUnitOnItsLayerBelow(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	w := compareNumbers(r)
	r.landSteps(t, g, 6)
	var unit []conflicts.StageMember
	for _, req := range w.requests() {
		if len(req.Members) > 1 {
			unit = req.Members
		}
	}
	want := []conflicts.StageMember{{Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3", Below: "head-2"}}
	if !slices.Equal(unit, want) {
		t.Fatalf("the stack unit's comparison = %+v, want %+v; requests=%+v", unit, want, w.requests())
	}
	if !landed(t, r) {
		t.Fatalf("the stack's landing did not finish: %+v logs=%s", r.first(t), r.logs.String())
	}
}
