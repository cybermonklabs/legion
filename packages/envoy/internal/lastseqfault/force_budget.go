//go:build odatrace

package lastseqfault

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// The forcing of the second writer's budget against its held write, scratch-only, in the one trial
// the environment names it for: the before-landing case's every-copy fault after the reads, with
// Envoy's code. The second writer's send gives up at its send deadline (entrant.sendDeadline), and
// the writer answers at its context's deadline.
//
// ForceReleaseGapEnv releases the held write that long before the send deadline, with every route
// of the cluster frozen from just before the release until the writer answered and then either the
// clear restored the blocks or forceThawAfterAnswer passed, so the released write reaches the
// leader's check only after the writer answered. ForceCheckHoldGapEnv releases it that long before
// the send deadline with no route frozen, and holds the released write's last-sequence check, after
// its load, until the writer's Write returned. ForceNaturalGapEnv releases it that long before the
// send deadline with no route frozen and no hold, to measure how long a released write takes to
// reach the leader's check. ForceLateLandingEnv starts the first write only once the second writer
// answered and that long after its deadline, so the send gives up during the hold, before the
// release.
//
// Each released run logs one "forcing: measure:" line: the send's budget left when the hold began,
// the hold, the send deadline's and the deadline's distance after the release, and the check's,
// each in milliseconds.
const (
	ForceReleaseGapEnv   = "LASTSEQFAULT_FORCE_RELEASE_GAP"
	ForceCheckHoldGapEnv = "LASTSEQFAULT_FORCE_CHECK_HOLD_GAP"
	ForceNaturalGapEnv   = "LASTSEQFAULT_FORCE_NATURAL_GAP"
	ForceLateLandingEnv  = "LASTSEQFAULT_FORCE_LATE_LANDING"
)

// A frozen route stops Raft's heartbeats, and a follower that hears none for nats-server's minimum
// election timeout (4 s at 2.15.4, raft.go minElectionTimeoutDefault) stands for election; the last
// heartbeat came up to hbInterval (1 s) before the freeze. So a freeze ends within forceMaxFrozen.
// The release point is reached by a spin over its last forceSpin, so a short gap is not lost to a
// timer's late wake.
const (
	forceThawAfterAnswer = 500 * time.Millisecond
	forceMaxFrozen       = 2500 * time.Millisecond
	forceSpin            = 20 * time.Millisecond
)

type budgetForcing struct {
	t         *testing.T
	rig       *Rig
	c         Case
	gap       time.Duration
	freeze    bool
	holdCheck bool
	late      time.Duration

	answered chan struct{}
	restored chan struct{}
	thawed   chan struct{}
	answer   sync.Once
	restore  sync.Once
	stamp    *testnats.Hold

	mu           sync.Mutex
	start        time.Time
	deadline     time.Time
	sendDeadline time.Time
	reached      time.Time
	landing      time.Time
	released     time.Time
	answeredAt   time.Time
	checkAt      time.Time
	thawedAt     time.Time
	thawReason   string
	broke        string
	releaseMark  int
}

func forceBudget(t *testing.T, rig *Rig, c Case, run Trial) *budgetForcing {
	t.Helper()
	set := map[string]string{}
	for _, name := range []string{ForceReleaseGapEnv, ForceCheckHoldGapEnv, ForceNaturalGapEnv, ForceLateLandingEnv} {
		if value := os.Getenv(name); value != "" {
			set[name] = value
		}
	}
	if len(set) == 0 {
		return nil
	}
	if c.Shape != BeforeLanding || run != (Trial{Fault: EveryCopy, Placement: AfterReads, Variant: Envoy}) {
		return nil
	}
	if len(set) > 1 {
		t.Fatalf("forcing: %s, %s, %s and %s are four forcings: set one", ForceReleaseGapEnv, ForceCheckHoldGapEnv, ForceNaturalGapEnv, ForceLateLandingEnv)
	}
	f := &budgetForcing{t: t, rig: rig, c: c, answered: make(chan struct{}), restored: make(chan struct{}), thawed: make(chan struct{})}
	var err error
	switch {
	case set[ForceReleaseGapEnv] != "":
		text := set[ForceReleaseGapEnv]
		f.freeze = true
		if f.gap, err = time.ParseDuration(text); err != nil || f.gap <= 0 {
			t.Fatalf("forcing: %s=%q is no duration above 0", ForceReleaseGapEnv, text)
		}
	case set[ForceCheckHoldGapEnv] != "":
		text := set[ForceCheckHoldGapEnv]
		f.holdCheck = true
		if f.gap, err = time.ParseDuration(text); err != nil || f.gap <= 0 {
			t.Fatalf("forcing: %s=%q is no duration above 0", ForceCheckHoldGapEnv, text)
		}
	case set[ForceNaturalGapEnv] != "":
		text := set[ForceNaturalGapEnv]
		if f.gap, err = time.ParseDuration(text); err != nil || f.gap <= 0 {
			t.Fatalf("forcing: %s=%q is no duration above 0", ForceNaturalGapEnv, text)
		}
		close(f.thawed)
	default:
		text := set[ForceLateLandingEnv]
		if f.late, err = time.ParseDuration(text); err != nil || f.late <= 0 {
			t.Fatalf("forcing: %s=%q is no duration above 0", ForceLateLandingEnv, text)
		}
	}
	t.Cleanup(f.report)
	return f
}

func (f *budgetForcing) secondStarted(start, deadline, sendDeadline time.Time) {
	if f == nil {
		return
	}
	f.mu.Lock()
	f.start, f.deadline, f.sendDeadline = start, deadline, sendDeadline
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
	deadline, sendDeadline := f.deadline, f.sendDeadline
	f.mu.Unlock()
	at := sendDeadline.Add(-f.gap)
	if frozen := deadline.Sub(at) + forceSpin + forceThawAfterAnswer; f.freeze && frozen > forceMaxFrozen {
		t.Fatalf("forcing: a release %s before the send deadline, %s before the writer's deadline, keeps the routes frozen %s, past %s", f.gap, deadline.Sub(at), frozen, forceMaxFrozen)
	}
	if late := time.Since(at.Add(-forceSpin)); late > 0 {
		t.Fatalf("forcing: the trial came to its release %s after the point %s before the send deadline", late, f.gap+forceSpin)
	}
	time.Sleep(time.Until(at.Add(-forceSpin)))
	thaw := func() {}
	if f.freeze {
		thaw = f.rig.Cluster.FreezeRoutes(t)
		t.Cleanup(thaw)
	}
	f.releaseMark = f.rig.Hooks.Mark()
	f.stamp = f.rig.Hooks.Hold(testnats.LastSeqCheck, testnats.After(f.releaseMark), testnats.Subject(f.c.Subject), testnats.Stream(f.c.Stream))
	testnats.SetOnReached(f.stamp, func() {
		f.mu.Lock()
		f.checkAt = time.Now()
		f.mu.Unlock()
	})
	if !f.holdCheck {
		f.stamp.Release()
	}
	for time.Now().Before(at) {
	}
	select {
	case <-f.answered:
		t.Fatalf("forcing: the second writer answered before the release %s before its send deadline", f.gap)
	default:
	}
	f.mu.Lock()
	f.released = time.Now()
	f.mu.Unlock()
	if f.holdCheck {
		go func() {
			defer close(f.thawed)
			reason := "the writer's Write returned"
			select {
			case <-f.answered:
			case <-time.After(time.Until(deadline.Add(5 * time.Second))):
				reason = "the writer had not answered 5 s after its deadline"
				f.mu.Lock()
				f.broke = reason
				f.mu.Unlock()
			}
			f.stamp.Release()
			f.mu.Lock()
			f.thawedAt, f.thawReason = time.Now(), reason
			f.mu.Unlock()
		}()
		return
	}
	if !f.freeze {
		return
	}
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
	start, deadline, sendDeadline, reached, landing, released, answeredAt := f.start, f.deadline, f.sendDeadline, f.reached, f.landing, f.released, f.answeredAt
	f.mu.Unlock()
	at := func(when time.Time) string {
		if when.IsZero() {
			return "never"
		}
		return "+" + when.Sub(start).Round(time.Millisecond).String()
	}
	ms := func(d time.Duration) string { return d.Round(time.Microsecond).String() }
	t.Logf("forcing: the second writer started with send deadline %s and deadline %s; its write reached the hold at %s; it answered at %s",
		at(sendDeadline), at(deadline), at(reached), at(answeredAt))
	if f.late > 0 {
		t.Logf("forcing: late landing: the first write started at %s, %s after the second writer's deadline, so its send gave up before the release",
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
	checkAt, thawedAt, reason, broke := f.checkAt, f.thawedAt, f.thawReason, f.broke
	f.mu.Unlock()
	if checkAt.IsZero() {
		f.stamp.Disarm()
	}
	budgetLeft, hold := sendDeadline.Sub(reached), released.Sub(reached)
	sendAfter, deadlineAfter := sendDeadline.Sub(released), deadline.Sub(released)
	t.Logf("forcing: released at %s: hold L %s, send budget left when the hold began B %s, the send deadline %s and the writer's deadline %s after the release",
		at(released), ms(hold), ms(budgetLeft), ms(sendAfter), ms(deadlineAfter))
	switch {
	case f.freeze:
		t.Logf("forcing: every route frozen from %s before the release to %s (%s after the release), thawed because %s",
			forceSpin, at(thawedAt), thawedAt.Sub(released).Round(time.Millisecond), reason)
	case f.holdCheck:
		t.Logf("forcing: no route frozen; the released write's check, after its load, held to %s (%s after the release), let go because %s",
			at(thawedAt), thawedAt.Sub(released).Round(time.Millisecond), reason)
	default:
		t.Logf("forcing: no route frozen")
	}
	checkAfter, checkMS := "none", "none"
	if !checkAt.IsZero() {
		checkAfter, checkMS = ms(checkAt.Sub(released)), fmt.Sprintf("%.3f", msf(checkAt.Sub(released)))
	}
	t.Logf("forcing: the released write reached the leader's check %s after the release", checkAfter)
	mode := "natural"
	if f.freeze {
		mode = "freeze"
	} else if f.holdCheck {
		mode = "checkhold"
	}
	t.Logf("forcing: measure: send_budget_left_at_hold_ms=%.3f hold_ms=%.3f send_deadline_after_release_ms=%.3f deadline_after_release_ms=%.3f check_after_release_ms=%s mode=%s",
		msf(budgetLeft), msf(hold), msf(sendAfter), msf(deadlineAfter), checkMS, mode)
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

func msf(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
