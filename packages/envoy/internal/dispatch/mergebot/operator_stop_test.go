package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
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

type stopsAtTheMerge struct {
	landingStore
	t         *testing.T
	r         *stagingRig
	at        string
	posted    int
	armed     bool
	stoppedAt time.Time
	stopErr   error
}

func (s *stopsAtTheMerge) PostedSuccess(ctx context.Context, id int64) error {
	if err := s.landingStore.PostedSuccess(ctx, id); err != nil {
		return err
	}
	if s.posted++; s.posted != 2 {
		return nil
	}
	switch s.at {
	case "guard":
		s.stop()
	case "send":
		s.armed = true
	}
	return nil
}

func (s *stopsAtTheMerge) LandingObservations(ctx context.Context, repo string, numbers []int) (map[int]mergebot.LandingObservation, error) {
	if s.armed {
		s.armed = false
		s.stop()
	}
	return s.landingStore.LandingObservations(ctx, repo, numbers)
}

func (s *stopsAtTheMerge) stop() {
	_, _, s.stopErr = s.r.s.SetOperatorStop(s.t.Context(), stagingRepo, operator, "a bad change landed", true)
	s.stoppedAt = time.Now()
}

// TestMergeBotStopSetDuringALandingStopsItBeforeItsNextMergeCall sets the stop once the landing has
// posted merge-bot success on each head of its second unit. Where the guard before the merge call
// reads the stop, it is set before that guard; where the bot's read right before it sends reads it,
// it is set during the guard, after the guard's own read of the stop. Either way the merge of the
// unit is not sent, the success on its heads is taken back, and the staging waits in flight until the
// stop is cleared. The control, with no stop, sends the merge. The test logs the time from the stop's
// commit to the bot's refusal, its post that takes the success back.
//
// Fails where the bot reads the stop only once for each step, not at all, or not again after the
// guard's read, right before it sends.
func TestMergeBotStopSetDuringALandingStopsItBeforeItsNextMergeCall(t *testing.T) {
	for _, row := range []struct {
		name, at string
		stack    bool
	}{
		{"read at the guard, a direct merge", "guard", false},
		{"read right before the send, a direct merge", "send", false},
		{"read right before the send, a stack merge", "send", true},
		{"control without a stop", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			want := allFourMerges
			if row.stack {
				r, g = newLandingRig(t, 2, 3)
				want = []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
			}
			stops := &stopsAtTheMerge{landingStore: r.s, t: t, r: r, at: row.at}
			r.b.Stagings = stops
			var refusedAt time.Time
			g.mu.Lock()
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-2" && post.Conclusion == "failure" && !stops.stoppedAt.IsZero() && refusedAt.IsZero() {
					refusedAt = time.Now()
				}
			}
			g.mu.Unlock()
			r.landSteps(t, g, 3)
			if row.at == "" {
				if got := g.merges(); len(got) < 2 || got[1] != "merge #2 head-2" {
					t.Fatalf("with no stop the bot merged %v, want #2 merged after #1: calls=%v logs=%s", got, g.calls, r.logs.String())
				}
				return
			}
			if stops.stopErr != nil || stops.stoppedAt.IsZero() {
				t.Fatalf("the stop was not set after the success posts of the second unit: %v", stops.stopErr)
			}
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("a stop set after the success posts of the second unit let the bot merge %v, want only #1: calls=%v logs=%s", got, g.calls, r.logs.String())
			}
			if check := g.check("head-2"); check != "failure" || refusedAt.IsZero() {
				t.Fatalf("the success on head-2, which did not merge, was not taken back: check=%q posts=%v", check, g.posts())
			}
			if row.stack && g.check("head-3") == "success" {
				t.Fatalf("the success on head-3, which did not merge, was not taken back: posts=%v", g.posts())
			}
			if text := g.text("head-2"); !strings.Contains(text, "an operator stopped") {
				t.Fatalf("the post that took the success back does not name the stop: %q", text)
			}
			t.Logf("the bot refused the merge %s after the stop's commit", refusedAt.Sub(stops.stoppedAt))
			inFlight(t, r)
			resumeLandings(t, r)
			r.landSteps(t, g, 4)
			if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
				t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
			}
		})
	}
}

func stopWaitsOutASend(t *testing.T, r *stagingRig) bool {
	t.Helper()
	var waits bool
	if err := r.p.QueryRow(t.Context(), `select exists (select from merge_bot_operator_stops where repo = $1 and cleared_at is null)
		and exists (select from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()
			and query like '%exists (select from merge_bot_operator_stop_sends where repo = any%')`, stagingRepo).Scan(&waits); err != nil {
		t.Fatal(err)
	}
	return waits
}

// TestMergeBotStopSetWhileASendRunsAnswersOnceItReturnsAndStopsTheNextOne sets the stop while the
// bot's success post on head-2, its merge call of #2, or its merge call of the stack of #2 and #3, is
// on its way to GitHub. The stop commits at once, and the call that set it answers only once that
// send has returned: a merge it waited for stays merged, a success that no merge holds is taken back,
// and no later step sends a merge until the stop is cleared. After the resume every member lands.
//
// Fails where the call that sets a stop answers while a send that began before it is still on its
// way, so that the bot can send after the answer.
func TestMergeBotStopSetWhileASendRunsAnswersOnceItReturnsAndStopsTheNextOne(t *testing.T) {
	for _, row := range []struct {
		name   string
		stack  bool
		post   bool
		at     int
		merged []string
		landed []string
	}{
		{"a success post", false, true, 2, []string{"merge #1 head-1"}, allFourMerges},
		{"a direct merge", false, false, 2, []string{"merge #1 head-1", "merge #2 head-2"}, allFourMerges},
		{"a stack merge", true, false, 3, []string{"merge #1 head-1", "merge-async #3 head-3"},
			[]string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			if row.stack {
				r, g = newLandingRig(t, 2, 3)
			}
			stopped := make(chan error, 1)
			var waited, early bool
			hold := func() {
				if waited {
					return
				}
				waited = true
				go func() {
					_, _, err := r.s.SetOperatorStop(context.WithoutCancel(t.Context()), stagingRepo, operator, "a bad change landed", true)
					stopped <- err
				}()
				early = testwait.Until(t, "the stop to commit and wait out the send, or to answer", func() (bool, bool) {
					select {
					case err := <-stopped:
						stopped <- err
						return true, true
					default:
					}
					return false, stopWaitsOutASend(t, r)
				})
			}
			g.mu.Lock()
			if row.post {
				g.beforePost = func(post githubapp.CheckRunPost) {
					if post.HeadSHA == fmt.Sprintf("head-%d", row.at) && post.Conclusion == "success" {
						hold()
					}
				}
			} else {
				g.beforeMerge = func(number int) {
					if number == row.at {
						hold()
					}
				}
			}
			g.mu.Unlock()
			r.landSteps(t, g, 2)
			if !waited || early {
				t.Fatalf("the stop did not wait out the send of #%d in flight: sent=%t answered first=%t calls=%v", row.at, waited, early, g.calls)
			}
			if err := testwait.Receive(t, "the stop to answer once the send returned", stopped); err != nil {
				t.Fatalf("the stop set during the send failed: %v", err)
			}
			if got := g.merges(); !slices.Equal(got, row.merged) {
				t.Fatalf("merges with the stop waiting on the send = %v, want %v", got, row.merged)
			}
			if row.post && g.check(fmt.Sprintf("head-%d", row.at)) == "success" {
				t.Fatalf("the success on head-%d, which did not merge, was not taken back: posts=%v", row.at, g.posts())
			}
			r.landSteps(t, g, 3)
			if got := g.merges(); !slices.Equal(got, row.merged) {
				t.Fatalf("under the stop the bot merged %v, want only the %v it sent before the stop", got, row.merged)
			}
			inFlight(t, r)
			resumeLandings(t, r)
			r.landSteps(t, g, 4)
			if got := g.merges(); !slices.Equal(got, row.landed) || !landed(t, r) {
				t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, row.landed, r.first(t), r.logs.String())
			}
		})
	}
}

type failsItsReadBeforeASend struct {
	landingStore
	at, calls int
}

func (s *failsItsReadBeforeASend) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	if s.calls++; s.calls == s.at {
		return mergebot.OperatorStop{}, errors.New("the database went away")
	}
	return s.landingStore.SendUnlessStopped(ctx, repo, send)
}

// TestMergeBotThatCannotReadTheStopRightBeforeASendSendsNothing fails the bot's read of the stop right
// before its success post on head-2, its merge call of #2, or its merge call of the stack of #2 and
// #3. The bot sends nothing in its place, marks no merge call as sent, takes back the success on each
// head of the unit, and says that it could not read the stop. Its next steps land the unit.
//
// Fails where a failed read of the stop lets the send go, or is told as a failed post or a failed
// write of the journal.
func TestMergeBotThatCannotReadTheStopRightBeforeASendSendsNothing(t *testing.T) {
	for _, row := range []struct {
		name   string
		stack  bool
		at     int
		heads  []string
		landed []string
	}{
		{"the success post on head-2", false, 3, []string{"head-2"}, allFourMerges},
		{"the direct merge of #2", false, 4, []string{"head-2"}, allFourMerges},
		{"the stack merge of #2 and #3", true, 5, []string{"head-2", "head-3"},
			[]string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			if row.stack {
				r, g = newLandingRig(t, 2, 3)
			}
			r.b.Stagings = &failsItsReadBeforeASend{landingStore: r.s, at: row.at}
			r.landSteps(t, g, 1)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("with its read of the stop failed, the bot merged %v, want only #1: calls=%v", got, g.calls)
			}
			for _, head := range row.heads {
				if check, text := g.check(head), g.text(head); check == "success" || !strings.Contains(text, "could not read the operator's stop") {
					t.Fatalf("the check on %s is %q, %q; want the success taken back, saying that the bot could not read the stop: posts=%v", head, check, text, g.posts())
				}
			}
			merges, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range merges {
				for _, layer := range a.Layers {
					if slices.Contains(row.heads, layer.Head) && (layer.DirectPending || a.StackCall) {
						t.Fatalf("merge %d marks a call as sent for %s, which the bot did not send: %+v", a.ID, layer.Head, a)
					}
				}
			}
			r.landSteps(t, g, 3)
			if got := g.merges(); !slices.Equal(got, row.landed) || !landed(t, r) {
				t.Fatalf("after the failed read the bot merged %v, want %v: staging=%+v logs=%s", got, row.landed, r.first(t), r.logs.String())
			}
		})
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
	stack := "success_posted confirmed=true #2@head-2=squash-2-of-2,#3@head-3=squash-3-of-3"
	if lines := journal(t, r); !slices.Contains(lines, stack) {
		t.Fatalf("under the stop the journal holds\n%s\nwant the stack merge confirmed with both layers' commits: %s", strings.Join(lines, "\n"), stack)
	}
	resumeLandings(t, r)
	r.landSteps(t, g, 2)
	if got, want := g.merges(), append(sent, "merge #4 head-4"); !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
	}
}
