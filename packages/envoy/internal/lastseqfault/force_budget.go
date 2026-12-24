//go:build odatrace

package lastseqfault

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The forcing of the second writer's budget against its held write, scratch-only, in the one trial
// the environment names it for: the before-landing case's every-copy fault after the reads, with
// Envoy's code. ForceReleaseGapEnv releases the held write that long before the second writer's
// deadline, with every route of the cluster frozen from just before the release until the writer
// answered and then either the clear restored the blocks or forceThawAfterAnswer passed, so the
// released write reaches the leader's check only after the writer's budget ran out.
// ForceLateLandingEnv starts the first write only once the second writer answered and that long
// after its deadline, so the window before the release is longer than the writer's budget.
const (
	ForceReleaseGapEnv  = "LASTSEQFAULT_FORCE_RELEASE_GAP"
	ForceLateLandingEnv = "LASTSEQFAULT_FORCE_LATE_LANDING"
)

// A frozen route stops Raft's heartbeats, and a follower that hears none for nats-server's minimum
// election timeout (4 s at 2.15.4, raft.go minElectionTimeoutDefault) stands for election; the last
// heartbeat came up to hbInterval (1 s) before the freeze. So a freeze ends within forceMaxFrozen.
const (
	forceThawAfterAnswer = 500 * time.Millisecond
	forceMaxFrozen       = 2500 * time.Millisecond
)

type budgetForcing struct {
	t    *testing.T
	rig  *Rig
	c    Case
	gap  time.Duration
	late time.Duration

	answered chan struct{}
	restored chan struct{}
	thawed   chan struct{}
	answer   sync.Once
	restore  sync.Once

	mu          sync.Mutex
	start       time.Time
	deadline    time.Time
	reached     time.Time
	landing     time.Time
	released    time.Time
	answeredAt  time.Time
	thawedAt    time.Time
	thawReason  string
	broke       string
	releaseMark int
}

func forceBudget(t *testing.T, rig *Rig, c Case, run Trial) *budgetForcing {
	t.Helper()
	gapText, lateText := os.Getenv(ForceReleaseGapEnv), os.Getenv(ForceLateLandingEnv)
	if gapText == "" && lateText == "" {
		return nil
	}
	if c.Shape != BeforeLanding || run != (Trial{Fault: EveryCopy, Placement: AfterReads, Variant: Envoy}) {
		return nil
	}
	if gapText != "" && lateText != "" {
		t.Fatalf("forcing: %s and %s are two forcings: set one", ForceReleaseGapEnv, ForceLateLandingEnv)
	}
	f := &budgetForcing{t: t, rig: rig, c: c, answered: make(chan struct{}), restored: make(chan struct{}), thawed: make(chan struct{})}
	var err error
	switch {
	case gapText != "":
		if f.gap, err = time.ParseDuration(gapText); err != nil || f.gap <= 0 || f.gap+forceThawAfterAnswer > forceMaxFrozen {
			t.Fatalf("forcing: %s=%q is no duration above 0 of at most %s, so the routes stay frozen at most %s", ForceReleaseGapEnv, gapText, forceMaxFrozen-forceThawAfterAnswer, forceMaxFrozen)
		}
	default:
		if f.late, err = time.ParseDuration(lateText); err != nil || f.late <= 0 {
			t.Fatalf("forcing: %s=%q is no duration above 0", ForceLateLandingEnv, lateText)
		}
	}
	t.Cleanup(f.report)
	return f
}

func (f *budgetForcing) secondStarted(wctx context.Context) {
	if f == nil {
		return
	}
	deadline, _ := wctx.Deadline()
	f.mu.Lock()
	f.start, f.deadline = time.Now(), deadline
	f.mu.Unlock()
}

func (f *budgetForcing) secondAnswered() {
	if f == nil {
		return
	}
	f.answer.Do(func() {
		f.mu.Lock()
		f.answeredAt = time.Now()
		f.mu.Unlock()
		close(f.answered)
	})
}

func (f *budgetForcing) beforeLanding(t *testing.T) {
	if f == nil {
		return
	}
	t.Helper()
	f.mu.Lock()
	f.reached = time.Now()
	deadline := f.deadline
	f.mu.Unlock()
	if deadline.IsZero() {
		t.Fatalf("forcing: the second writer's write reached its hold with no deadline recorded")
	}
	if f.late == 0 {
		return
	}
	select {
	case <-f.answered:
	case <-time.After(time.Until(deadline.Add(5 * time.Second))):
		t.Fatalf("forcing: the second writer had not answered 5 s after its deadline %s", deadline.Format(time.RFC3339Nano))
	}
	time.Sleep(time.Until(deadline.Add(f.late)))
	f.mu.Lock()
	f.landing = time.Now()
	f.mu.Unlock()
}

func (f *budgetForcing) beforeRelease(t *testing.T) {
	if f == nil || f.gap == 0 {
		return
	}
	t.Helper()
	f.mu.Lock()
	at := f.deadline.Add(-f.gap)
	f.mu.Unlock()
	if late := time.Since(at); late > 0 {
		t.Fatalf("forcing: the trial came to its release %s after the point %s before the second writer's deadline", late, f.gap)
	}
	time.Sleep(time.Until(at))
	select {
	case <-f.answered:
		t.Fatalf("forcing: the second writer answered before the release %s before its deadline", f.gap)
	default:
	}
	f.releaseMark = f.rig.Hooks.Mark()
	thaw := f.rig.Cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	f.mu.Lock()
	f.released = time.Now()
	deadline := f.deadline
	f.mu.Unlock()
	go func() {
		defer close(f.thawed)
		reason := ""
		select {
		case <-f.answered:
			select {
			case <-f.restored:
				reason = "the clear restored the blocks"
			case <-time.After(forceThawAfterAnswer):
				reason = forceThawAfterAnswer.String() + " after the answer, the blocks still broken"
			}
		case <-time.After(time.Until(deadline.Add(forceThawAfterAnswer))):
			reason = "the second writer had not answered " + forceThawAfterAnswer.String() + " after its deadline"
			f.mu.Lock()
			f.broke = reason
			f.mu.Unlock()
		}
		thaw()
		f.mu.Lock()
		f.thawedAt, f.thawReason = time.Now(), reason
		f.mu.Unlock()
	}()
}

func (f *budgetForcing) blocksRestored() {
	if f == nil {
		return
	}
	f.restore.Do(func() { close(f.restored) })
}

func (f *budgetForcing) report() {
	t := f.t
	f.mu.Lock()
	start, deadline, reached, landing, released, answeredAt := f.start, f.deadline, f.reached, f.landing, f.released, f.answeredAt
	f.mu.Unlock()
	at := func(when time.Time) string {
		if when.IsZero() {
			return "never"
		}
		return "+" + when.Sub(start).Round(time.Millisecond).String()
	}
	t.Logf("forcing: the second writer started with budget %s (deadline %s); its write reached the hold at %s; it answered at %s",
		deadline.Sub(start).Round(time.Millisecond), at(deadline), at(reached), at(answeredAt))
	if f.late > 0 {
		t.Logf("forcing: late landing: the first write started at %s, %s after the second writer's deadline, so the window before the release exceeds its budget",
			at(landing), landing.Sub(deadline).Round(time.Millisecond))
		return
	}
	if released.IsZero() {
		t.Logf("forcing: the trial ended before the release")
		return
	}
	select {
	case <-f.thawed:
	case <-time.After(time.Until(deadline.Add(2 * forceMaxFrozen))):
	}
	f.mu.Lock()
	thawedAt, reason, broke := f.thawedAt, f.thawReason, f.broke
	f.mu.Unlock()
	t.Logf("forcing: released at %s: hold L %s, budget left when the hold began %s, writer's deadline %s after the release",
		at(released), released.Sub(reached).Round(time.Millisecond), deadline.Sub(reached).Round(time.Millisecond), deadline.Sub(released).Round(time.Millisecond))
	t.Logf("forcing: every route frozen from the release to %s (%s), thawed because %s",
		at(thawedAt), thawedAt.Sub(released).Round(time.Millisecond), reason)
	checks := f.rig.Hooks.Events(testnats.LastSeqCheck, testnats.After(f.releaseMark), testnats.Subject(f.c.Subject), testnats.Stream(f.c.Stream))
	check, until := "none", -1
	if len(checks) > 0 {
		check, until = checks[0].String(), checks[0].N
	}
	votes := 0
	for _, e := range f.rig.Hooks.Events(testnats.VoteRequest, testnats.After(f.releaseMark)) {
		if until < 0 || e.N < until {
			votes++
		}
	}
	t.Logf("forcing: the released write's check: %s", check)
	t.Logf("forcing: vote requests from the freeze to that check: %d", votes)
	if broke != "" {
		t.Errorf("forcing: broken: %s, so the run forced nothing", broke)
	}
}
