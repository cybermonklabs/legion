package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const landingMigrations = "db/migrations"

var landingMigrationFiles = mergebot.MigrationFiles{Dir: landingMigrations, Number: `^\d{14}_`}

type numbersWorker struct {
	*stagingBuilder
	mu        sync.Mutex
	asked     []conflicts.StageRequest
	clashes   map[[2]string]conflicts.NumberClash
	old       bool
	short     bool
	err       error
	deadlines []time.Duration
}

func (w *numbersWorker) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if req.Numbers == nil {
		return w.stagingBuilder.Stage(ctx, req)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.asked = append(w.asked, req)
	if deadline, bounded := ctx.Deadline(); bounded {
		w.deadlines = append(w.deadlines, time.Until(deadline))
	}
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
	if w.short && len(req.Members) > 1 {
		answer.Numbers.Compared--
	}
	answer.SHA, answer.Tree = "numbers-sha", "numbers-tree"
	return answer, nil
}

func (w *numbersWorker) requests() []conflicts.StageRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.asked)
}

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
	if posts := g.posts(); slices.Contains(posts, "post #2 head-2 success") {
		t.Fatalf("posts = %v; want no success check on #2, which leaves before its merge", posts)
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
		if posts := g.posts(); slices.ContainsFunc(posts, func(p string) bool { return strings.HasSuffix(p, " success") }) {
			t.Fatalf("posts = %v while the landing waits for a comparison; want no success", posts)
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
		if got := g.merges(); len(got) != 0 || landingFailure(t, r) != "" || len(w.requests()) == 0 {
			t.Fatalf("merges = %v failure = %q after %d comparisons; want none and a landing that waits", got, landingFailure(t, r), len(w.requests()))
		}
		if posts := g.posts(); slices.ContainsFunc(posts, func(p string) bool { return strings.HasSuffix(p, " success") }) {
			t.Fatalf("posts = %v while the landing waits for a comparison; want no success", posts)
		}
		w.mu.Lock()
		w.err = nil
		w.mu.Unlock()
		r.landSteps(t, g, 6)
		if got := g.merges(); len(got) != 4 || !landed(t, r) {
			t.Fatalf("after the worker answered, merges = %v landed=%t logs=%s", got, landed(t, r), r.logs.String())
		}
	})
	t.Run("a worker that compares fewer layers than the stack unit holds", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3)
		w := compareNumbers(r)
		w.short = true
		r.landSteps(t, g, 4)
		stack := slices.ContainsFunc(w.requests(), func(req conflicts.StageRequest) bool { return len(req.Members) == 2 })
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landingFailure(t, r) != "" || !stack {
			t.Fatalf("merges = %v failure = %q stack compared=%t; want #1 alone merged and the stack waiting", got, landingFailure(t, r), stack)
		}
		if posts := g.posts(); slices.ContainsFunc(posts, func(p string) bool {
			return strings.HasSuffix(p, "head-2 success") || strings.HasSuffix(p, "head-3 success")
		}) {
			t.Fatalf("posts = %v while the stack waits for a whole comparison; want no success on its heads", posts)
		}
		w.mu.Lock()
		w.short = false
		w.mu.Unlock()
		r.landSteps(t, g, 6)
		if got := g.merges(); !slices.Contains(got, "merge #4 head-4") || !landed(t, r) {
			t.Fatalf("after the worker compared each layer, merges = %v landed=%t logs=%s", got, landed(t, r), r.logs.String())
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
		g.mu.Lock()
		prepares := len(g.prepares)
		g.mu.Unlock()
		if prepares != 0 {
			t.Fatalf("the landing prepared %d merges after it failed; want its pass to stop at the failure", prepares)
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

// TestALandingIgnoresAMigrationClashFromThePreviousMain: main moves while the worker compares #1
// with it, and the worker finds a clash on the main that was. The landing records no departure, so
// a clash that main may no longer hold does not keep #1 out until its head changes.
func TestALandingIgnoresAMigrationClashFromThePreviousMain(t *testing.T) {
	r, g := newLandingRig(t)
	w := compareNumbers(r)
	w.clashes[[2]string{"base", "head-1"}] = conflicts.NumberClash{
		Added: landingMigrations + "/20270102020000_one.sql", Held: landingMigrations + "/20270102020000_main.sql", Value: "20270102020000_",
	}
	r.b.Builder = movingNumbers{w, sync.OnceFunc(g.pushMain)}
	r.landSteps(t, g, 2)
	if len(w.requests()) == 0 {
		t.Fatal("the landing never compared migration numbers")
	}
	if got := landingDepartures(t, r); len(got) != 0 {
		t.Fatalf("the bot recorded departures from an outdated comparison: %+v", got)
	}
}

type movingNumbers struct {
	*numbersWorker
	moveMain func()
}

func (w movingNumbers) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	answer, err := w.numbersWorker.Stage(ctx, req)
	if req.Numbers != nil {
		w.moveMain()
	}
	return answer, err
}

// TestALandingRevokesSuccessWhenMainMovesAfterTheMigrationCheck: main moves after the comparison
// and the success check of #1, before its merge. The check just before the merge finds main moved,
// so the landing revokes the success, says main moved, and merges nothing on a main it did not
// compare.
func TestALandingRevokesSuccessWhenMainMovesAfterTheMigrationCheck(t *testing.T) {
	r, g := newLandingRig(t)
	w := compareNumbers(r)
	const outside = "outside-after-check"
	var failures []string
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.HeadSHA == "head-1" && post.Conclusion == "failure" {
			failures = append(failures, post.Title)
		}
		if post.HeadSHA == "head-1" && post.Conclusion == "success" {
			g.commits[outside] = mergebot.Commit{Tree: "outside-tree", Parents: []string{g.main}}
			g.main = outside
		}
	}
	r.landSteps(t, g, 2)
	if len(w.requests()) == 0 || g.main != outside {
		t.Fatal("main did not move after the migration comparison")
	}
	if got := g.merges(); len(got) != 0 || g.check("head-1") == "success" {
		t.Fatalf("main moved after the migration comparison: merges=%v check=%q", got, g.check("head-1"))
	}
	g.mu.Lock()
	titles := slices.Clone(failures)
	g.mu.Unlock()
	if len(titles) == 0 || titles[0] != "not merged: main moved before the merge" {
		t.Fatalf("the failure checks of #1 read %q; want the first to say main moved before the merge", titles)
	}
}

// TestALandingResumesTheLowerLayerOfAStackAfterAMigrationClash: #2, the middle layer of the stack
// [1 2 3], adds a migration whose number #1 adds. #2 leaves as a conflict and #3 with it, as the
// layer above; a new process then lands #1 alone and #4.
func TestALandingResumesTheLowerLayerOfAStackAfterAMigrationClash(t *testing.T) {
	r, g := newLandingRig(t, 1, 2, 3)
	g.stacks[1] = []int{1}
	next := sweptProcess(t, r, g)
	w := compareNumbers(r)
	next.b.Builder, next.b.Migrations = w, r.b.Migrations
	w.clashes[[2]string{"base", "head-2"}] = conflicts.NumberClash{
		Added: landingMigrations + "/20270102020000_two.sql", Held: landingMigrations + "/20270102020000_one.sql", Value: "20270102020000_", HeldBy: 1,
	}

	r.landSteps(t, g, 1)
	left := landingDepartures(t, r)
	if len(left) != 2 || left[0].Number != 2 || left[0].Reason != mergebot.LeftConflict ||
		left[1].Number != 3 || left[1].Reason != mergebot.LeftLayerBelow || len(g.merges()) != 0 {
		t.Fatalf("before restart: departures=%+v merges=%v", left, g.merges())
	}
	if !strings.Contains(left[0].Test, "in #1 below it") || !strings.Contains(left[0].Test, "take a new number") {
		t.Fatalf("#2's departure %q does not name #1, the layer below it that holds the number", left[0].Test)
	}
	next.landSteps(t, g, 6)
	if got, want := g.merges(), []string{"merge-async #1 head-1", "merge #4 head-4"}; !slices.Equal(got, want) || !landed(t, next) {
		t.Fatalf("after restart: merges=%v want=%v failure=%q", got, want, landingFailure(t, next))
	}
}

// TestALandingWhoseLastMemberAddsTwoMigrationsOfOneNumberLandsTheOthers: #1 merged, and #2, the
// last member, adds two migrations of one number. #2 leaves, naming both of its own files, and the
// landing lands #1 alone: the departure records the main build that #1's merge could not, since #2
// still stood then.
func TestALandingWhoseLastMemberAddsTwoMigrationsOfOneNumberLandsTheOthers(t *testing.T) {
	r, g := newLandingRigWithSize(t, 2)
	w := compareNumbers(r)
	w.clashes[[2]string{"squash-1-of-1", "head-2"}] = conflicts.NumberClash{Added: landingMigrations + "/20270102020000_two.up.sql",
		Held: landingMigrations + "/20270102020000_also.up.sql", HeldBy: 2, Value: "20270102020000_"}
	r.landSteps(t, g, 6)
	if got, want := g.merges(), []string{"merge #1 head-1"}; !slices.Equal(got, want) {
		t.Fatalf("merges = %v, want %v; departures=%+v logs=%s", got, want, landingDepartures(t, r), r.logs.String())
	}
	if !landed(t, r) || landingFailure(t, r) != "" {
		t.Fatalf("the landing did not finish with #1: staging=%+v failure=%q logs=%s", r.first(t), landingFailure(t, r), r.logs.String())
	}
	left := landingDepartures(t, r)
	if len(left) != 1 || left[0].Number != 2 || left[0].Reason != mergebot.LeftConflict || !strings.Contains(left[0].Test, "in the same pull request") {
		t.Fatalf("departures = %+v; want #2 to leave as a conflict with its own two files named", left)
	}
	intents, err := r.s.MainBuildIntents(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(intents) != 1 || intents[0].MainCommit != "squash-1-of-1" {
		t.Fatalf("main build intents = %+v, %v; want one, for #1's squash", intents, err)
	}
}

type mainMovesBeforePost struct {
	*landingGitHub
	move func()
}

func (w mainMovesBeforePost) PostCheck(ctx context.Context, repo string, post githubapp.CheckRunPost, beforeSend func(context.Context) error) (int64, error) {
	if post.Conclusion == "success" {
		w.move()
	}
	return w.landingGitHub.PostCheck(ctx, repo, post, beforeSend)
}

// TestALandingPostsNoSuccessOnAMainItDidNotCompare: main moves after the comparison, just before the
// success post of #1, whose pull request GitHub merges as soon as the check passes. The check just
// before the post finds main moved, so #1 gets no success, its check says main moved, and it stays
// open.
func TestALandingPostsNoSuccessOnAMainItDidNotCompare(t *testing.T) {
	r, g := newLandingRig(t)
	w := compareNumbers(r)
	g.autoMerge[1] = true
	r.b.Writes = mainMovesBeforePost{g, sync.OnceFunc(g.pushMain)}
	var failures []string
	g.onPost = func(post githubapp.CheckRunPost) {
		if post.HeadSHA == "head-1" && post.Conclusion == "failure" {
			failures = append(failures, post.Title)
		}
	}
	r.landSteps(t, g, 2)
	g.mu.Lock()
	merged := g.pulls[1].merged
	titles := slices.Clone(failures)
	g.mu.Unlock()
	if len(w.requests()) == 0 || merged || slices.Contains(g.posts(), "post #1 head-1 success") || len(g.merges()) != 0 {
		t.Fatalf("comparisons=%d merged=%t posts=%v merges=%v; want #1 compared, then no success and no merge on the moved main",
			len(w.requests()), merged, g.posts(), g.merges())
	}
	if len(titles) == 0 || titles[0] != "not merged: main moved before the merge" {
		t.Fatalf("the failure checks of #1 read %q; want the first to say main moved before the merge", titles)
	}
}

// TestALandingComparesOnlyBeforeTheLeaseTimeAMergeNeeds: the comparison never takes the last 30
// seconds of the merge window's lease, which a unit's merge needs. With 40 seconds left the worker
// is asked with at most 10 seconds to answer; with 25 seconds left it is not asked, nothing merges
// and the log says why, and a whole lease then lands the group.
func TestALandingComparesOnlyBeforeTheLeaseTimeAMergeNeeds(t *testing.T) {
	for _, row := range []struct {
		name  string
		left  time.Duration
		asked bool
	}{
		{"40 seconds left", 40 * time.Second, true},
		{"25 seconds left", 25 * time.Second, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			w := compareNumbers(r)
			lease := r.b.WindowLease
			r.b.WindowLease = func(ctx context.Context, fn func(context.Context) error) (bool, error) {
				return lease(ctx, func(ctx context.Context) error {
					ctx, cancel := context.WithTimeout(ctx, row.left)
					defer cancel()
					return fn(ctx)
				})
			}
			r.step(t)
			w.mu.Lock()
			deadlines := slices.Clone(w.deadlines)
			w.mu.Unlock()
			if row.asked && (len(deadlines) == 0 || deadlines[0] <= 0 || deadlines[0] > 10*time.Second) {
				t.Fatalf("with %s the worker's deadlines = %v; want one of at most 10 s", row.left, deadlines)
			}
			if !row.asked && (len(w.requests()) != 0 || len(g.merges()) != 0) {
				t.Fatalf("with %s the worker was asked %d times and merges = %v; want neither", row.left, len(w.requests()), g.merges())
			}
			if waits := len(logLines(r.logs.String(), "the landing waits for a new lease", "number=1")); (waits > 0) == row.asked {
				t.Fatalf("with %s the log holds %d lease waits for #1; logs=%s", row.left, waits, r.logs.String())
			}
			r.b.WindowLease = lease
			r.landSteps(t, g, 6)
			if !landed(t, r) || len(g.merges()) != 4 {
				t.Fatalf("with the whole lease: merges=%v staging=%+v logs=%s", g.merges(), r.first(t), r.logs.String())
			}
		})
	}
}
