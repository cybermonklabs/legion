//go:build testhooks

package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

var operator = model.Actor{Kind: "user", ID: "octo"}

func stopperOn(r *stagingRig, sends mergebotstore.OperatorStopSendsForTest) *mergebotstore.Store {
	sends.Clock = clocktest.New(time.Now())
	return r.s.WithOperatorStopSendsForTest(sends)
}

func stopLandings(t *testing.T, r *stagingRig, reason string) {
	t.Helper()
	if _, changed, err := stopperOn(r, mergebotstore.OperatorStopSendsForTest{}).SetOperatorStop(t.Context(), stagingRepo, operator, reason, true); err != nil || !changed {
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
	t          *testing.T
	r          *stagingRig
	at         string
	posted     int
	armed      bool
	actAt      time.Time
	stoppedAt  time.Time
	stopErr    error
	stopAnswer <-chan error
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
		s.armed = true
	case "send":
		s.stop()
	}
	return nil
}

func (s *stopsAtTheMerge) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	if !s.armed {
		return s.landingStore.SendUnlessStopped(ctx, repo, send)
	}
	s.armed = false
	return s.landingStore.SendUnlessStopped(ctx, repo, func(ctx context.Context) error {
		waiting := make(chan struct{})
		stopper := stopperOn(s.r, mergebotstore.OperatorStopSendsForTest{
			Waits: func([]string, int) { close(waiting) },
		})
		s.actAt = time.Now()
		s.stopAnswer = setStopAside(s.t, stopper, "a bad change landed")
		testwait.Receive(s.t, "the stop to commit and start waiting for the merge send", waiting)
		s.stoppedAt = time.Now()
		return send(ctx)
	})
}

func (s *stopsAtTheMerge) stop() {
	s.actAt = time.Now()
	_, _, s.stopErr = stopperOn(s.r, mergebotstore.OperatorStopSendsForTest{}).SetOperatorStop(s.t.Context(), stagingRepo, operator, "a bad change landed", true)
	s.stoppedAt = time.Now()
}

// TestMergeBotStopSetDuringALandingStopsItBeforeItsNextMergeCall sets the stop once the landing has
// posted merge-bot success on each head of its second unit. It sets the stop either before the merge
// send is recorded, or once the send is recorded and has read the stop, before it guards the merge.
// The unit's merge is not sent, its success is taken back, and the staging waits until resumed.
// The control sends the merge with no stop. The stop's own clock never moves, so where the stop
// waits for the guarded send it answers only on the proof that the send returned.
//
// Fails where a stop set during a landing lets its next merge call go, or where the stop answers
// only once its bound has passed.
func TestMergeBotStopSetDuringALandingStopsItBeforeItsNextMergeCall(t *testing.T) {
	for _, row := range []struct {
		name, at string
		stack    bool
	}{
		{"after the send reads the stop, a direct merge", "guard", false},
		{"before the send reads the stop, a direct merge", "send", false},
		{"before the send reads the stop, a stack merge", "send", true},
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
			var takenBackAt time.Time
			g.mu.Lock()
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-2" && post.Conclusion == "failure" && !stops.stoppedAt.IsZero() && takenBackAt.IsZero() {
					takenBackAt = time.Now()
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
			if stops.stopAnswer != nil {
				stops.stopErr = testwait.Receive(t, "the stop to answer once the guarded send returns", stops.stopAnswer)
			}
			if stops.stopErr != nil || stops.stoppedAt.IsZero() {
				t.Fatalf("the stop was not set after the success posts of the second unit: %v", stops.stopErr)
			}
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("a stop set after the success posts of the second unit let the bot merge %v, want only #1: calls=%v logs=%s", got, g.calls, r.logs.String())
			}
			if check := g.check("head-2"); check != "failure" || takenBackAt.IsZero() {
				t.Fatalf("the success on head-2, which did not merge, was not taken back: check=%q posts=%v", check, g.posts())
			}
			if row.stack && g.check("head-3") == "success" {
				t.Fatalf("the success on head-3, which did not merge, was not taken back: posts=%v", g.posts())
			}
			if text := g.text("head-2"); !strings.Contains(text, "an operator stopped") {
				t.Fatalf("the post that took the success back does not name the stop: %q", text)
			}
			t.Logf("the bot posted the failure that takes back the success on head-2 %s after the operator's act", takenBackAt.Sub(stops.actAt))
			inFlight(t, r)
			resumeLandings(t, r)
			r.landSteps(t, g, 4)
			if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
				t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
			}
		})
	}
}

// TestMergeBotRechecksReadinessAfterRecordingAMergeSend changes the window's input once the bot has
// recorded its direct merge of #1, or its stack merge of #1 and #2, and before that send reads the
// stop. The bot sends no merge, takes back the success on head-1 and keeps the staging in flight;
// once the input is restored, its next step merges.
//
// Fails where the bot checks readiness only before it records the send, so that a change of
// readiness between the record and the send lets the merge go.
func TestMergeBotRechecksReadinessAfterRecordingAMergeSend(t *testing.T) {
	for _, row := range []struct {
		name         string
		layers       []int
		registration int
		merge        string
	}{
		{"direct", nil, 2, "merge #1 head-1"},
		{"stack", []int{1, 2}, 3, "merge-async #2 head-2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t, row.layers...)
			registrations := 0
			r.b.Stagings = r.s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{
				Recorded: func(repo string) {
					registrations++
					if registrations == row.registration {
						if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending='new-window-input' where repo=$1`, repo); err != nil {
							t.Fatal(err)
						}
					}
				},
			})
			r.step(t)
			if registrations != row.registration || len(g.merges()) != 0 || g.check("head-1") != "failure" {
				t.Fatalf("after invalidating readiness while registering the merge: registrations=%d merges=%v posts=%v", registrations, g.merges(), g.posts())
			}
			inFlight(t, r)

			if _, err := r.p.Exec(t.Context(), `update merge_window_passes set pending='' where repo=$1`, stagingRepo); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{row.merge}) {
				t.Fatalf("after restoring the window input: merges=%v, want %s", got, row.merge)
			}
		})
	}
}

func setStopAside(t *testing.T, stopper *mergebotstore.Store, reason string) <-chan error {
	t.Helper()
	stopped, done := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { testwait.Receive(t, "the stop set aside to end", done) })
	go func() {
		defer close(done)
		_, _, err := stopper.SetOperatorStop(t.Context(), stagingRepo, operator, reason, true)
		stopped <- err
	}()
	return stopped
}

type stopRechecks struct {
	mu      sync.Mutex
	pending []int
}

func (s *stopRechecks) add(pending int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pending = append(s.pending, pending)
}

func (s *stopRechecks) read() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pending)
}

const otherNotices = 3

func holdThroughOtherNotices(t *testing.T, r *stagingRig, stopped <-chan error, rechecks *stopRechecks) {
	t.Helper()
	for notice := 1; notice <= otherNotices; notice++ {
		seen := len(rechecks.read())
		if _, err := r.p.Exec(t.Context(), `select pg_notify($1, $2)`, mergebotstore.OperatorStopSendsChannel, stagingRepo); err != nil {
			t.Fatalf("notify %s of %s: %v", mergebotstore.OperatorStopSendsChannel, stagingRepo, err)
		}
		what := fmt.Sprintf("the stop to classify the held send again after notice %d of %d on the send channel, which no settle of that send made", notice, otherNotices)
		pending := testwait.UntilBeforeAnswer(t, what, "SetOperatorStop", stopped, func() ([]int, bool) {
			read := rechecks.read()
			return read, len(read) > seen
		})
		if slices.ContainsFunc(pending, func(left int) bool { return left != 1 }) {
			t.Fatalf("while the send was held the stop counted %v sends still pending at its classifications; want 1 at each", pending)
		}
	}
	select {
	case err := <-stopped:
		t.Fatalf("the stop answered %v while the send it read was still held", err)
	default:
	}
}

// TestMergeBotStopSetWhileASendRunsAnswersOnceItReturnsAndStopsTheNextOne sets the stop while the
// bot's success post on head-2, its merge call of #2, or its merge call of the stack of #2 and #3, is
// on its way to GitHub. The stop commits and reads the record of that send. While the send is held,
// three notices on the send channel that name the repository, as another send's settle would, make
// the stop classify the record again, and it still counts the send pending and does not answer. Once
// the send is let go, the stop answers with its own clock never moved: a merge it waited for stays
// merged, a success that no merge holds is taken back, and no later step sends a merge until the
// stop is cleared. After the resume every member lands.
//
// Fails where the call that sets a stop answers while a send that began before it is still on its
// way (at once after its read of the records, or on a notice that its send did not make), so that
// the bot can send after the answer; or where the stop answers only once its bound has passed on its
// own clock, and not on the proof that the send returned.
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
			waits := make(chan int, 1)
			rechecks := &stopRechecks{}
			stopper := stopperOn(r, mergebotstore.OperatorStopSendsForTest{
				Waits:     func(_ []string, sends int) { waits <- sends },
				Rechecked: rechecks.add,
			})
			var stopped <-chan error
			var waited bool
			var sends int
			hold := func() {
				if waited {
					return
				}
				waited = true
				stopped = setStopAside(t, stopper, "a bad change landed")
				sends = testwait.UntilBeforeAnswer(t, "the stop to begin waiting out the send", "SetOperatorStop", stopped, func() (int, bool) {
					select {
					case sends := <-waits:
						return sends, true
					default:
						return 0, false
					}
				})
				holdThroughOtherNotices(t, r, stopped, rechecks)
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
			if !waited || sends != 1 {
				t.Fatalf("the stop did not wait out the send of #%d in flight: sent=%t, sends waited out=%d, calls=%v", row.at, waited, sends, g.calls)
			}
			if err := testwait.Receive(t, "the stop to answer once the send returned, with its own clock never moved", stopped); err != nil {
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
	at, calls, sending int
	guard              bool
	pending, marked    int
}

func (s *failsItsReadBeforeASend) SendUnlessStopped(ctx context.Context, repo string, send func(context.Context) error) (mergebot.OperatorStop, error) {
	if s.calls++; s.calls == s.at && !s.guard {
		return mergebot.OperatorStop{}, errors.New("the database went away")
	}
	s.sending = s.calls
	defer func() { s.sending = 0 }()
	return s.landingStore.SendUnlessStopped(ctx, repo, send)
}

func (s *failsItsReadBeforeASend) OperatorStop(ctx context.Context, repo string) (mergebot.OperatorStop, error) {
	if s.guard && s.sending == s.at {
		return mergebot.OperatorStop{}, errors.New("the database went away")
	}
	return s.landingStore.OperatorStop(ctx, repo)
}

func (s *failsItsReadBeforeASend) SetDirectMergePending(ctx context.Context, id int64, pending bool) error {
	if pending {
		s.pending++
	}
	return s.landingStore.SetDirectMergePending(ctx, id, pending)
}

func (s *failsItsReadBeforeASend) MarkStackCall(ctx context.Context, id int64, call bool) error {
	if call {
		s.marked++
	}
	return s.landingStore.MarkStackCall(ctx, id, call)
}

func (s *failsItsReadBeforeASend) failed() bool { return s.calls >= s.at }

// TestMergeBotThatCannotReadTheStopRightBeforeASendSendsNothing fails the bot's read of the stop right
// before its success post on head-2, the guard's read of it inside that post, the read right before its
// merge call of #2, or the read right before its merge call of the stack of #2 and #3. The bot sends
// nothing in its place, marks no merge call of the unit as sent, posts a failure on each head of the
// unit that says that it could not read the stop, and its next steps land the unit.
//
// Fails where a failed read of the stop lets the send go, or is told as a failed post or a failed
// write of the journal.
func TestMergeBotThatCannotReadTheStopRightBeforeASendSendsNothing(t *testing.T) {
	const unread = "not merged: the merge bot could not record its send or read the operator's stop before it sent\n"
	for _, row := range []struct {
		name   string
		stack  bool
		guard  bool
		at     int
		heads  []string
		landed []string
	}{
		{"the success post on head-2", false, false, 3, []string{"head-2"}, allFourMerges},
		{"the guard inside the success post on head-2", false, true, 3, []string{"head-2"}, allFourMerges},
		{"the direct merge of #2", false, false, 4, []string{"head-2"}, allFourMerges},
		{"the stack merge of #2 and #3", true, false, 5, []string{"head-2", "head-3"},
			[]string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			if row.stack {
				r, g = newLandingRig(t, 2, 3)
			}
			fails := &failsItsReadBeforeASend{landingStore: r.s, at: row.at, guard: row.guard}
			r.b.Stagings = fails
			for step := 0; step < 4 && !fails.failed(); step++ {
				r.landSteps(t, g, 1)
			}
			if !fails.failed() {
				t.Fatalf("the bot made %d reads of the stop before a send in 4 steps, want the read %d to fail: calls=%v", fails.calls, row.at, g.calls)
			}
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("with its read of the stop failed, the bot merged %v, want only #1: calls=%v", got, g.calls)
			}
			if fails.pending != 1 || fails.marked != 0 {
				t.Fatalf("the bot marked %d direct merge calls and %d stack merge calls as sent, want only the direct call of #1", fails.pending, fails.marked)
			}
			for _, head := range row.heads {
				if check, text := g.check(head), g.text(head); check != "failure" || !strings.HasPrefix(text, unread) {
					t.Fatalf("the check on %s is %q, %q; want a failure that begins %q: posts=%v", head, check, text, unread, g.posts())
				}
			}
			if row.at == 3 && slices.Contains(g.posts(), "post #2 head-2 success") {
				t.Fatalf("the bot posted a success on head-2, whose read of the stop failed: posts=%v", g.posts())
			}
			r.landSteps(t, g, 4)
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

// TestMergeBotStopCommittedAfterItsGuardReadSendsNothing commits the stop after the landing's guard
// read it and let the send go, right before the writer sends: the success post on head-2, the direct
// merge of #2, or the stack merge of #2 and #3. The writer reads the stop again right before it
// sends (sendgate) and sends nothing. The landing clears the journal's mark of the merge call, takes
// back each success that no merge holds, marks the journal row as one whose call the stop kept back
// (StopRefusedCall), and keeps the staging in flight until the resume; the stop answers once the
// refused send returned. In the rows where the send's bound ends as the writer reads the stop, the
// read fails, the writer still sends nothing, and the landing takes the same path with the reason
// that it could not read the stop, which does not mark the row. The control sends with no stop.
//
// Fails where the guard's read is the last read of the stop before a merge call or a success post,
// so that a stop committed while the guard reads GitHub and the journal, or while the writer waits,
// lets the call go; where the landing clears the mark of a refused call on the send's own bound,
// so that a refusal on a bound that ended reads as a call whose outcome is unknown; or where the
// journal row's mark does not follow the reason of its failure.
func TestMergeBotStopCommittedAfterItsGuardReadSendsNothing(t *testing.T) {
	stack := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
	for _, row := range []struct {
		name   string
		layers []int
		post   bool
		at     int
		stop   bool
		ends   bool
		heads  []string
		landed []string
	}{
		{"a success post", nil, true, 2, true, false, []string{"head-2"}, allFourMerges},
		{"a direct merge", nil, false, 2, true, false, []string{"head-2"}, allFourMerges},
		{"a stack merge", []int{2, 3}, false, 3, true, false, []string{"head-2", "head-3"}, stack},
		{"a direct merge whose send ends as the writer reads the stop", nil, false, 2, true, true, []string{"head-2"}, allFourMerges},
		{"a stack merge whose send ends as the writer reads the stop", []int{2, 3}, false, 3, true, true, []string{"head-2", "head-3"}, stack},
		{"control without a stop", nil, false, 2, false, false, nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t, row.layers...)
			fake := clocktest.New(time.Now())
			if row.ends {
				r.b.Stagings = r.s.WithOperatorStopSendsForTest(mergebotstore.OperatorStopSendsForTest{Clock: fake})
			}
			waiting := make(chan struct{})
			var once sync.Once
			stopper := stopperOn(r, mergebotstore.OperatorStopSendsForTest{Waits: func([]string, int) { once.Do(func() { close(waiting) }) }})
			var stopped <-chan error
			var actAt, takenBackAt time.Time
			act := func() {
				if !row.stop || stopped != nil {
					return
				}
				actAt = time.Now()
				stopped = setStopAside(t, stopper, "a bad change landed")
				testwait.UntilBeforeAnswer(t, "the stop to commit and wait out the send the guard let go", "SetOperatorStop", stopped, func() (bool, bool) {
					select {
					case <-waiting:
						return true, true
					default:
						return false, false
					}
				})
				if row.ends {
					fake.Advance(time.Minute)
				}
			}
			g.mu.Lock()
			g.beforeGate = func(number int, post *githubapp.CheckRunPost) {
				if (row.post && post != nil && post.HeadSHA == fmt.Sprintf("head-%d", row.at) && post.Conclusion == "success") ||
					(!row.post && post == nil && number == row.at) {
					act()
				}
			}
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-2" && post.Conclusion == "failure" && !actAt.IsZero() && takenBackAt.IsZero() {
					takenBackAt = time.Now()
				}
			}
			g.mu.Unlock()
			r.landSteps(t, g, 3)
			if !row.stop {
				if got := g.merges(); len(got) < 2 || got[1] != fmt.Sprintf("merge #%d head-%d", row.at, row.at) {
					t.Fatalf("with no stop the bot merged %v, want #%d merged after #1: calls=%v logs=%s", got, row.at, g.calls, r.logs.String())
				}
				return
			}
			if stopped == nil {
				t.Fatalf("the landing never reached the send of #%d: calls=%v", row.at, g.calls)
			}
			if err := testwait.Receive(t, "the stop to answer once the refused send returned", stopped); err != nil {
				t.Fatalf("the stop committed after the guard's read failed: %v", err)
			}
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
				t.Fatalf("a stop committed after the guard's read let the bot merge %v, want only #1: calls=%v logs=%s", got, g.calls, r.logs.String())
			}
			if row.post && slices.Contains(g.posts(), "post #2 head-2 success") {
				t.Fatalf("a stop committed after the guard's read let the bot post a success on head-2: posts=%v", g.posts())
			}
			for _, head := range row.heads {
				if check := g.check(head); check == "success" {
					t.Fatalf("the success on %s, which no merge holds, stands: posts=%v", head, g.posts())
				}
			}
			want := "an operator stopped"
			if row.ends {
				want = "could not record its send or read the operator's stop"
			}
			if text := g.text("head-2"); !strings.Contains(text, want) || takenBackAt.IsZero() {
				t.Fatalf("the post on head-2 does not say %q: %q, posted at %v", want, text, takenBackAt)
			}
			t.Logf("the bot posted the failure that takes back the success on head-2 %s after the operator's act", takenBackAt.Sub(actAt))
			inFlight(t, r)
			a := journalRow(t, r, 2)
			if a.StackCall || a.Layers[0].DirectPending {
				t.Fatalf("the journal still marks the refused call of #2 as sent: %+v", a)
			}
			if a.StopRefusedCall() == row.ends {
				t.Fatalf("the journal row of #2, whose failure says %q, answers StopRefusedCall %t: plan=%+v", want, a.StopRefusedCall(), a.FailurePlan)
			}
			resumeLandings(t, r)
			r.landSteps(t, g, 4)
			if got := g.merges(); !slices.Equal(got, row.landed) || !landed(t, r) {
				t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, row.landed, r.first(t), r.logs.String())
			}
		})
	}
}

type markKeptStore struct {
	*mergebotstore.Store
	failing atomic.Bool
}

func (s *markKeptStore) MarkStackCall(ctx context.Context, id int64, call bool) error {
	if !call && s.failing.Load() {
		return errors.New("the journal's database is unreachable")
	}
	return s.Store.MarkStackCall(ctx, id, call)
}

func (s *markKeptStore) SetDirectMergePending(ctx context.Context, id int64, pending bool) error {
	if !pending && s.failing.Load() {
		return errors.New("the journal's database is unreachable")
	}
	return s.Store.SetDirectMergePending(ctx, id, pending)
}

func (s *markKeptStore) PlanFailure(ctx context.Context, id int64, layers []mergebot.MergeLayer, reason string) (mergebot.MergeAction, error) {
	if s.failing.Load() {
		return mergebot.MergeAction{}, errors.New("the journal's database is unreachable")
	}
	return s.Store.PlanFailure(ctx, id, layers, reason)
}

// TestMergeBotTakesBackARefusedStackMergeWhoseMarkItCouldNotClear commits the stop right before the
// writer sends the stack merge of #2 and #3, so the gate refuses it, while the journal's database
// refuses both the clear of the merge call's mark and the plan of the failure that takes back the
// stack's successes. The mark stays and the successes stand. Once the database answers again, the
// bot's next step under the stop clears the mark, takes back both successes with the stop's reason,
// and keeps the staging in flight; after the resume the stack lands.
//
// Fails where only the journal tells a later step of the refusal, so that a refused stack call whose
// mark stayed reads as a call that GitHub may still run: the landing ends in doubt and its
// successes stand.
func TestMergeBotTakesBackARefusedStackMergeWhoseMarkItCouldNotClear(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	journal := &markKeptStore{Store: r.s}
	r.b.Stagings = journal
	waiting := make(chan struct{})
	var once sync.Once
	stopper := stopperOn(r, mergebotstore.OperatorStopSendsForTest{Waits: func([]string, int) { once.Do(func() { close(waiting) }) }})
	var stopped <-chan error
	g.mu.Lock()
	g.beforeGate = func(number int, post *githubapp.CheckRunPost) {
		if post != nil || number != 3 || stopped != nil {
			return
		}
		stopped = setStopAside(t, stopper, "a bad change landed")
		testwait.UntilBeforeAnswer(t, "the stop to commit and wait out the stack merge", "SetOperatorStop", stopped, func() (bool, bool) {
			select {
			case <-waiting:
				return true, true
			default:
				return false, false
			}
		})
		journal.failing.Store(true)
	}
	g.mu.Unlock()
	r.landSteps(t, g, 3)
	if stopped == nil {
		t.Fatalf("the landing never reached the stack merge of #3: calls=%v", g.calls)
	}
	if err := testwait.Receive(t, "the stop to answer once the refused stack merge returned", stopped); err != nil {
		t.Fatalf("the stop committed before the stack merge's gate failed: %v", err)
	}
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("a stop committed before the stack merge's gate let the bot merge %v, want only #1: calls=%v", got, g.calls)
	}
	for _, head := range []string{"head-2", "head-3"} {
		if check := g.check(head); check != "success" {
			t.Fatalf("control: while the database refused the plan of the failure, the check on %s is %q, want the success standing: posts=%v", head, check, g.posts())
		}
	}
	if a := journalRow(t, r, 2); !a.StackCall {
		t.Fatalf("control: while the database refused the clear, the journal holds %+v, want the stack call marked", a)
	}
	journal.failing.Store(false)
	r.landSteps(t, g, 1)
	for _, head := range []string{"head-2", "head-3"} {
		if check := g.check(head); check == "success" {
			t.Fatalf("the success on %s of the refused stack merge stands after the database answered again: posts=%v logs=%s", head, g.posts(), r.logs.String())
		}
	}
	if text := g.text("head-2"); !strings.Contains(text, "an operator stopped") {
		t.Fatalf("the post on head-2 does not name the stop: %q", text)
	}
	if a := journalRow(t, r, 2); a.StackCall {
		t.Fatalf("the journal still marks the refused stack merge as sent: %+v", a)
	}
	inFlight(t, r)
	resumeLandings(t, r)
	r.landSteps(t, g, 4)
	if got, want := g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}; !slices.Equal(got, want) || !landed(t, r) {
		t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, want, r.first(t), r.logs.String())
	}
}

// TestMergeBotTakesBackARefusedDirectMergeWhoseMarkItCouldNotClear commits the stop right before
// the writer sends the direct merge of #2, so the gate refuses it, while the journal's database
// refuses both the clear of the merge call's mark and the plan of the failure that takes back the
// success on head-2. The mark stays and the success stands. Once the database answers again, the
// bot's next step under the stop clears the mark and takes back the success with the stop's reason,
// so the journal row is one whose call the stop kept back; after the resume the rest lands.
//
// Fails where a refused direct call whose mark stayed is not kept in memory, so the next step takes
// the success back with the reason that the bot stopped before the merge and the journal does not
// mark the row, or where the settle leaves the mark of that call.
func TestMergeBotTakesBackARefusedDirectMergeWhoseMarkItCouldNotClear(t *testing.T) {
	r, g := newLandingRig(t)
	journal := &markKeptStore{Store: r.s}
	r.b.Stagings = journal
	waiting := make(chan struct{})
	var once sync.Once
	stopper := stopperOn(r, mergebotstore.OperatorStopSendsForTest{Waits: func([]string, int) { once.Do(func() { close(waiting) }) }})
	var stopped <-chan error
	g.mu.Lock()
	g.beforeGate = func(number int, post *githubapp.CheckRunPost) {
		if post != nil || number != 2 || stopped != nil {
			return
		}
		stopped = setStopAside(t, stopper, "a bad change landed")
		testwait.UntilBeforeAnswer(t, "the stop to commit and wait out the direct merge", "SetOperatorStop", stopped, func() (bool, bool) {
			select {
			case <-waiting:
				return true, true
			default:
				return false, false
			}
		})
		journal.failing.Store(true)
	}
	g.mu.Unlock()
	r.landSteps(t, g, 3)
	if stopped == nil {
		t.Fatalf("the landing never reached the direct merge of #2: calls=%v", g.calls)
	}
	if err := testwait.Receive(t, "the stop to answer once the refused direct merge returned", stopped); err != nil {
		t.Fatalf("the stop committed before the direct merge's gate failed: %v", err)
	}
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("a stop committed before the direct merge's gate let the bot merge %v, want only #1: calls=%v", got, g.calls)
	}
	if check := g.check("head-2"); check != "success" {
		t.Fatalf("control: while the database refused the plan of the failure, the check on head-2 is %q, want the success standing: posts=%v", check, g.posts())
	}
	if a := journalRow(t, r, 2); !a.Layers[0].DirectPending {
		t.Fatalf("control: while the database refused the clear, the journal holds %+v, want the direct call marked", a)
	}
	journal.failing.Store(false)
	r.landSteps(t, g, 1)
	if check := g.check("head-2"); check == "success" {
		t.Fatalf("the success on head-2 of the refused direct merge stands after the database answered again: posts=%v logs=%s", g.posts(), r.logs.String())
	}
	if text := g.text("head-2"); !strings.Contains(text, "an operator stopped") {
		t.Fatalf("the post on head-2 does not name the stop: %q", text)
	}
	if a := journalRow(t, r, 2); a.Layers[0].DirectPending || !a.StopRefusedCall() {
		t.Fatalf("the journal row of the refused direct merge is %+v, want its mark cleared and the row marked as one whose call the stop kept back", a)
	}
	inFlight(t, r)
	resumeLandings(t, r)
	r.landSteps(t, g, 4)
	if got := g.merges(); !slices.Equal(got, allFourMerges) || !landed(t, r) {
		t.Fatalf("after the resume the bot merged %v, want %v: staging=%+v logs=%s", got, allFourMerges, r.first(t), r.logs.String())
	}
}

func clearStopInPlace(t *testing.T, r *stagingRig) {
	t.Helper()
	if tag, err := r.p.Exec(t.Context(), `update merge_bot_operator_stops set cleared_by = '{"kind":"user","id":"octo"}',
		cleared_at = clock_timestamp(), cleared_reason = 'main is green again' where repo = $1 and cleared_at is null`, stagingRepo); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("clear the stop of %s in place: %v (%d rows)", stagingRepo, err, tag.RowsAffected())
	}
}

// TestMergeBotResumeTakesItsNextStagingStepAtOnce stops a repository's landings, and the bot's step
// under the stop claims the repository's staging step, which the bot may claim again only after the
// deployment's interval (mergebot.StagingInterval, two minutes). After the resume the bot's next step
// claims the staging step again and sends its merge at once. The control clears the stop in place, as
// a resume that leaves the claim standing does, and the bot's next step claims nothing and sends no
// merge.
//
// Fails where a resume leaves standing the staging step that the bot claimed under the stop, so that
// the landings wait up to the interval after the resume.
func TestMergeBotResumeTakesItsNextStagingStepAtOnce(t *testing.T) {
	for _, row := range []struct {
		name   string
		resume func(*testing.T, *stagingRig)
		want   []string
	}{
		{"a resume", resumeLandings, []string{"merge #1 head-1"}},
		{"control: a clear that leaves the claim standing", clearStopInPlace, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := newLandingRig(t)
			r.b.Intervals = mergebot.Intervals{Step: time.Hour}
			stopLandings(t, r, "main is red")
			step := func() {
				r.evaluate(t, r.b)
				mergebot.SeenForTest(r.b, stagingRepo)
				r.b.Step(t.Context())
			}
			step()
			var seconds float64
			if err := r.p.QueryRow(t.Context(), `select extract(epoch from clock_timestamp() - claimed_at)::float8 from merge_bot_marks where repo = $1 and kind = 'staging'`,
				stagingRepo).Scan(&seconds); err != nil || seconds < 0 || seconds >= mergebot.StagingInterval.Seconds() {
				t.Fatalf("the step under the stop did not claim the staging step: claimed %v s ago, %v", seconds, err)
			}
			claimedAgo := time.Duration(seconds * float64(time.Second))
			if merges := g.merges(); len(merges) != 0 {
				t.Fatalf("under the stop the bot merged %v", merges)
			}
			resumedAt := time.Now()
			row.resume(t, r)
			step()
			got := g.merges()
			if !slices.Equal(got, row.want) {
				t.Fatalf("the step after the resume merged %v, want %v: calls=%v logs=%s", got, row.want, g.calls, r.logs.String())
			}
			if len(row.want) == 0 {
				return
			}
			g.mu.Lock()
			i := slices.IndexFunc(g.sends, func(c sentCall) bool { return c.call == "merge #1" })
			sentAt := g.sends[i].at
			g.mu.Unlock()
			if elapsed := sentAt.Sub(resumedAt); elapsed >= mergebot.StagingInterval {
				t.Fatalf("the bot sent its merge %s after the resume, want less than the staging interval %s", elapsed, mergebot.StagingInterval)
			} else {
				t.Logf("the bot sent its merge %s after the resume; the staging step it claimed under the stop had %s of its interval %s still to run",
					elapsed, mergebot.StagingInterval-claimedAgo, mergebot.StagingInterval)
			}
		})
	}
}

// TestMergeBotStepThatMissesTheWindowLeaseLeavesTheStagingStepDue stops a repository's landings,
// lets the bot's step under the stop claim the staging step, and resumes. During the bot's first
// step after the resume a merge-window pass holds the window lease, so that step claims the staging
// step and cannot land. The bot's next step lands at once. The control's lease is free during that
// first step, which lands.
//
// Fails where a step whose landing did not get the window lease keeps its claim of the staging
// step, so that the landings wait out the staging interval (two minutes) after the resume.
func TestMergeBotStepThatMissesTheWindowLeaseLeavesTheStagingStepDue(t *testing.T) {
	for _, busy := range []bool{true, false} {
		name := "the lease is busy during the first step"
		if !busy {
			name = "control: the lease is free"
		}
		t.Run(name, func(t *testing.T) {
			r, g := newLandingRig(t)
			r.b.Intervals = mergebot.Intervals{Step: time.Hour}
			stopLandings(t, r, "main is red")
			step := func() {
				r.evaluate(t, r.b)
				mergebot.SeenForTest(r.b, stagingRepo)
				r.b.Step(t.Context())
			}
			step()
			lease := r.b.WindowLease
			var held atomic.Bool
			var refused atomic.Int32
			r.b.WindowLease = func(ctx context.Context, pass func(context.Context) error) (bool, error) {
				if held.Load() {
					refused.Add(1)
					return false, nil
				}
				return lease(ctx, pass)
			}
			resumeLandings(t, r)
			held.Store(busy)
			step()
			held.Store(false)
			want := []string{"merge #1 head-1"}
			if busy {
				if got := g.merges(); len(got) != 0 || refused.Load() == 0 {
					t.Fatalf("control: while a pass held the lease the step merged %v and the lease refused %d passes, want no merge and a refusal", got, refused.Load())
				}
				step()
			}
			if got := g.merges(); !slices.Equal(got, want) {
				t.Fatalf("after the resume the bot merged %v, want %v: calls=%v logs=%s", got, want, g.calls, r.logs.String())
			}
		})
	}
}
