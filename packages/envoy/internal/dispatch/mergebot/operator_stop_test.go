package mergebot_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var operator = model.Actor{Kind: "user", ID: "octo"}

func stopLandings(t *testing.T, r *stagingRig, reason string) {
	t.Helper()
	if _, changed, err := r.s.SetOperatorStop(t.Context(), stagingRepo, operator, reason, true); err != nil || !changed {
		t.Fatalf("stop the landings of %s: changed=%t error=%v", stagingRepo, changed, err)
	}
}

func resumeLandings(t *testing.T, r *stagingRig) {
	t.Helper()
	if _, changed, err := r.s.SetOperatorStop(t.Context(), stagingRepo, operator, "main is green again", false); err != nil || !changed {
		t.Fatalf("resume the landings of %s: changed=%t error=%v", stagingRepo, changed, err)
	}
}

func inFlight(t *testing.T, r *stagingRig) {
	t.Helper()
	if s := r.first(t); s.Verdict != mergebot.StagingPassed || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
		t.Fatalf("the passed staging left flight under the stop: staging=%+v failure=%q logs=%s", s, landingFailure(t, r), r.logs.String())
	}
}

var allFourMerges = []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}

// TestMergeBotStoppedByAnOperatorMergesNothingUntilResumed stops a repository's landings before a
// passed staging lands. The bot's next step, and the steps after it, post no merge-bot success and
// send no merge call, and the staging waits in flight; once the stop is cleared the staging lands.
// The control, with no stop, merges in that same first step.
//
// Fails where the bot does not read the operator's stop before it lands.
func TestMergeBotStoppedByAnOperatorMergesNothingUntilResumed(t *testing.T) {
	for _, row := range []struct {
		name string
		stop bool
		want []string
	}{
		{"stopped", true, nil},
		{"control without a stop", false, []string{"merge #1 head-1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			if row.stop {
				stopLandings(t, r, "main is red")
			}
			r.step(t)
			if got := g.merges(); !slices.Equal(got, row.want) {
				t.Fatalf("merges after one step = %v, want %v: calls=%v logs=%s", got, row.want, g.calls, r.logs.String())
			}
			if !row.stop {
				return
			}
			r.landSteps(t, g, 3)
			if posts, merges := g.posts(), g.merges(); len(posts) != 0 || len(merges) != 0 {
				t.Fatalf("under the stop the bot posted %v and merged %v", posts, merges)
			}
			inFlight(t, r)
			if !strings.Contains(r.logs.String(), "main is red") {
				t.Fatalf("the bot did not log the stop and its reason: %s", r.logs.String())
			}
			resumeLandings(t, r)
			r.landSteps(t, g, 4)
			if got := g.merges(); !slices.Equal(got, allFourMerges) || !landed(t, r) {
				t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, allFourMerges, r.first(t), r.logs.String())
			}
		})
	}
}

// TestMergeBotStopSetDuringALandingStopsItBeforeItsNextMergeCall sets the stop right after the
// landing posted merge-bot success on #2, between its guard before that post and its guard before
// the merge call. The merge of #2 is not sent, the success on its head is taken back, and the
// staging waits in flight until the stop is cleared. The test logs the time from the stop's commit
// to the bot's refusal, its post that takes the success back.
//
// Fails where the bot reads the stop only once for each step, or not at all.
func TestMergeBotStopSetDuringALandingStopsItBeforeItsNextMergeCall(t *testing.T) {
	r, g := newLandingRig(t)
	var stoppedAt, refusedAt time.Time
	var stopErr error
	g.mu.Lock()
	g.onPost = func(post githubapp.CheckRunPost) {
		switch {
		case post.HeadSHA == "head-2" && post.Conclusion == "success" && stoppedAt.IsZero():
			_, _, stopErr = r.s.SetOperatorStop(t.Context(), stagingRepo, operator, "a bad change landed", true)
			stoppedAt = time.Now()
		case post.HeadSHA == "head-2" && post.Conclusion == "failure" && !stoppedAt.IsZero() && refusedAt.IsZero():
			refusedAt = time.Now()
		}
	}
	g.mu.Unlock()
	r.landSteps(t, g, 3)
	if stopErr != nil || stoppedAt.IsZero() {
		t.Fatalf("the stop was not set at the success post of #2: %v", stopErr)
	}
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("a stop set after the success post of #2 let the bot merge %v, want only #1: calls=%v logs=%s", got, g.calls, r.logs.String())
	}
	if check := g.check("head-2"); check != "failure" || refusedAt.IsZero() {
		t.Fatalf("the success on head-2, which did not merge, was not taken back: check=%q posts=%v", check, g.posts())
	}
	if text := g.text("head-2"); !strings.Contains(text, "an operator stopped") {
		t.Fatalf("the post that took the success back does not name the stop: %q", text)
	}
	t.Logf("the bot refused the merge %s after the stop's commit", refusedAt.Sub(stoppedAt))
	inFlight(t, r)
	resumeLandings(t, r)
	r.landSteps(t, g, 4)
	if got := g.merges(); !slices.Equal(got, allFourMerges) || !landed(t, r) {
		t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, allFourMerges, r.first(t), r.logs.String())
	}
}

// TestMergeBotStoppedWhileAStackMergeRunsSettlesItAndMergesNothingMore stops the landings after
// the bot sent the merge-async call of a stack. GitHub runs that merge to its end, as the bot has no
// call that takes it back; the bot settles it as merged, and then sends no merge of the unit after
// it until the stop is cleared.
//
// Fails where the stop keeps the bot from settling the stack it sent, or lets it merge the next unit.
func TestMergeBotStoppedWhileAStackMergeRunsSettlesItAndMergesNothingMore(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	g.pending = 2
	r.landSteps(t, g, 2)
	sent := []string{"merge #1 head-1", "merge-async #3 head-3"}
	if got := g.merges(); !slices.Equal(got, sent) {
		t.Fatalf("setup: merges = %v, want %v", got, sent)
	}
	stopLandings(t, r, "a release rolls")
	r.landSteps(t, g, 5)
	if !slices.Contains(g.calls, "stack #3 merged") {
		t.Fatalf("the stack merge the bot sent before the stop did not finish: calls=%v", g.calls)
	}
	if got := g.merges(); !slices.Equal(got, sent) || slices.ContainsFunc(g.posts(), func(post string) bool { return strings.HasPrefix(post, "post #4 ") }) {
		t.Fatalf("under the stop the bot merged %v and posted %v, want no merge and no post of #4", got, g.posts())
	}
	inFlight(t, r)
	resumeLandings(t, r)
	r.landSteps(t, g, 2)
	if got, want := g.merges(), append(sent, "merge #4 head-4"); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
	}
}
