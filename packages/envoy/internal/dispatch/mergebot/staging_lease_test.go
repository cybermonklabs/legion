package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const stagingLease = "merge-bot-staging:" + stagingRepo

type stagingSteps struct {
	entered chan string
	release chan struct{}

	mu           sync.Mutex
	inside, most int
	writes       []stagingWrite
}

type stagingWrite struct {
	call string
	err  error
}

func (w stagingWrite) String() string {
	return fmt.Sprintf("%s: %v", w.call, w.err)
}

func newStagingSteps(released bool) *stagingSteps {
	s := &stagingSteps{entered: make(chan string, 8), release: make(chan struct{})}
	if released {
		close(s.release)
	}
	return s
}

func (s *stagingSteps) wrote(call string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, stagingWrite{call: call, err: err})
}

func (s *stagingSteps) written() []stagingWrite {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stagingWrite(nil), s.writes...)
}

func (s *stagingSteps) mostInside() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.most
}

type stagingStepProbe struct {
	mergebot.StagingStore
	process string
	steps   *stagingSteps
}

func (p stagingStepProbe) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	s := p.steps
	s.mu.Lock()
	s.inside++
	s.most = max(s.most, s.inside)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inside--
		s.mu.Unlock()
	}()
	select {
	case s.entered <- p.process:
	default:
	}
	select {
	case <-s.release:
	case <-ctx.Done():
		return mergebot.Staging{}, time.Time{}, false, ctx.Err()
	}
	return p.StagingStore.InFlightStaging(ctx, repo)
}

func (p stagingStepProbe) NextHalf(ctx context.Context, repo string, inspect mergebot.StagingPullReader) (mergebot.Staging, []int, bool, error) {
	split, half, ok, err := p.StagingStore.NextHalf(ctx, repo, inspect)
	p.steps.wrote("NextHalf", err)
	return split, half, ok, err
}

func (p stagingStepProbe) StartStaging(ctx context.Context, g mergebot.Staging, drops []mergebot.StagingDrop) (bool, error) {
	started, err := p.StagingStore.StartStaging(ctx, g, drops)
	p.steps.wrote("StartStaging", err)
	return started, err
}

type stagingProcess struct {
	name string
	bot  *mergebot.Bot
	logs *logtest.Buffer
}

func newStagingProcess(t *testing.T, r *stagingRig, name string, steps *stagingSteps, claim time.Duration, leased bool) stagingProcess {
	t.Helper()
	logs := &logtest.Buffer{}
	b := &mergebot.Bot{
		Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}, GroupSizes: mergebot.GroupSizes{stagingRepo: 4}, Store: r.s,
		Stagings:      stagingStepProbe{StagingStore: r.s, process: name, steps: steps},
		StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Rules: judgedRules{r},
		Intervals: mergebot.Intervals{Staging: claim},
		Log:       slog.New(slog.NewJSONHandler(logs, nil)),
	}
	if leased {
		callers, err := r.p.Leases()
		if err != nil {
			t.Fatal(err)
		}
		leases, err := callers.For("merge bot staging of process " + name)
		if err != nil {
			t.Fatal(err)
		}
		b.StagingLeases = leases
	}
	return stagingProcess{name: name, bot: b, logs: logs}
}

func (p stagingProcess) start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	p.bot.OnPass(ctx, stagingRepo)
	go func() {
		defer close(done)
		p.bot.Step(ctx)
	}()
	return done
}

func (p stagingProcess) logged(t *testing.T, msg string) bool {
	t.Helper()
	_, found := logtest.LineWhere(logtest.JSONLines(t, p.logs.String()), func(line map[string]any) bool {
		return line["msg"] == msg && line["lease"] == stagingLease
	})
	return found
}

func (p stagingProcess) awaitEntered(t *testing.T, steps *stagingSteps, done <-chan struct{}) {
	t.Helper()
	select {
	case who := <-steps.entered:
		if who != p.name {
			t.Fatalf("process %s entered the staging step, want %s", who, p.name)
		}
	case <-done:
		t.Fatalf("%s's step ended without stepping the staging; %s logged:\n%s", p.name, p.name, p.logs.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("%s never entered its staging step; %s logged:\n%s", p.name, p.name, p.logs.String())
	}
}

func stagingClaimAt(t *testing.T, r *stagingRig) time.Time {
	t.Helper()
	var at time.Time
	if err := r.p.QueryRow(t.Context(), `select claimed_at from merge_bot_marks where repo=$1 and kind='staging'`, stagingRepo).Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at
}

func stagingClaimDue(t *testing.T, r *stagingRig, claim time.Duration) func() bool {
	return func() bool {
		var due bool
		if err := r.p.QueryRow(t.Context(), `select claimed_at <= now() - $2::bigint * interval '1 microsecond'
			from merge_bot_marks where repo = $1 and kind = 'staging'`, stagingRepo, claim.Microseconds()).Scan(&due); err != nil {
			t.Fatal(err)
		}
		return due
	}
}

func makeStagingClaimDue(t *testing.T, r *stagingRig) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `insert into merge_bot_marks(repo,kind,claimed_at) values($1,'staging',now()-interval '2 hours')
		on conflict(repo,kind) do update set claimed_at=excluded.claimed_at`, stagingRepo); err != nil {
		t.Fatal(err)
	}
}

// TestTwoProcessesNeverRunARepositorysStagingStepAtOnce: a repository's staging step holds its
// staging lease, merge-bot-staging:<repo>, for its whole length. Process B's step skips while
// process A's runs, and B steps the repository at its next due claim once A's step ended.
func TestTwoProcessesNeverRunARepositorysStagingStepAtOnce(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	const claim = time.Second
	steps := newStagingSteps(false)
	a, b := newStagingProcess(t, r, "A", steps, claim, true), newStagingProcess(t, r, "B", steps, claim, true)
	ctx := t.Context()

	aDone := a.start(ctx)
	a.awaitEntered(t, steps, aDone)
	bDone := b.start(ctx)
	var overlap string
	select {
	case overlap = <-steps.entered:
	case <-bDone:
	case <-testwait.Context(t).Done():
		t.Fatal("B's step neither entered the staging step nor ended")
	}
	close(steps.release)
	testwait.Receive(t, "A's step to end after the release", aDone)
	testwait.Receive(t, "B's step to end after the release", bDone)
	if overlap != "" {
		t.Fatalf("process %s ran the staging step of %s while process A still ran it (%d steps inside at once); B logged:\n%s",
			overlap, stagingRepo, steps.mostInside(), b.logs.String())
	}
	if !b.logged(t, "dispatch duty: leased pass skipped") {
		t.Fatalf("B's step did not skip on %s held elsewhere; B logged:\n%s", stagingLease, b.logs.String())
	}
	if !a.logged(t, "dispatch duty: leased pass ran") {
		t.Fatalf("A's step did not run under %s; A logged:\n%s", stagingLease, a.logs.String())
	}

	testwait.Eventually(t, "the staging claim to come due again after A's step ended", stagingClaimDue(t, r, claim))
	b.bot.OnPass(ctx, stagingRepo)
	b.bot.Step(ctx)
	select {
	case who := <-steps.entered:
		if who != "B" {
			t.Fatalf("process %s entered the staging step after A's ended, want B", who)
		}
	default:
		t.Fatalf("B did not step %s at its next due claim once A's step ended; B logged:\n%s", stagingRepo, b.logs.String())
	}
	if !b.logged(t, "dispatch duty: leased pass ran") {
		t.Fatalf("B's step did not run under %s; B logged:\n%s", stagingLease, b.logs.String())
	}
	if most := steps.mostInside(); most != 1 {
		t.Fatalf("%d staging steps were inside at once, want 1", most)
	}
}

// TestAStagingStepWhoseLeaseSessionDiedWritesNothingOnceAnotherProcessSteps: PostgreSQL frees a
// lease whose session ended, while the step that took it runs on. Process B then takes the
// repository's staging lease at a due claim and steps it, and the first store write that process
// A's step goes on to make (the half cursor it saves before it starts a staging) is refused
// (duty.ErrFenced): A makes no other write, no staging is recorded, and A's pass logs that a later
// holder ended it.
func TestAStagingStepWhoseLeaseSessionDiedWritesNothingOnceAnotherProcessSteps(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	const claim = time.Hour
	aSteps, bSteps := newStagingSteps(false), newStagingSteps(true)
	a, b := newStagingProcess(t, r, "A", aSteps, claim, true), newStagingProcess(t, r, "B", bSteps, claim, true)
	ctx := t.Context()
	r.evaluate(t, a.bot)

	aDone := a.start(ctx)
	a.awaitEntered(t, aSteps, aDone)
	dutytest.LoseLease(t, r.p, stagingLease)
	makeStagingClaimDue(t, r)
	bDone := b.start(ctx)
	b.awaitEntered(t, bSteps, bDone)
	testwait.Receive(t, "B's step to end", bDone)
	if !b.logged(t, "dispatch duty: leased pass ran") {
		t.Fatalf("B's step did not run under %s once A's session ended; B logged:\n%s", stagingLease, b.logs.String())
	}

	close(aSteps.release)
	testwait.Receive(t, "A's step to end after the release", aDone)
	if writes := aSteps.written(); len(writes) != 1 || !errors.Is(writes[0].err, duty.ErrFenced) {
		t.Fatalf("A's staging writes after B took %s answered %v, want one, refused with duty.ErrFenced; A logged:\n%s", stagingLease, writes, a.logs.String())
	}
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("A recorded stagings %+v after B took %s, want none", all, stagingLease)
	}
	if !a.logged(t, "dispatch duty: leased pass ended by a later holder of its lease or of a lease it ran inside; its period is left unserved") {
		t.Fatalf("A's pass did not log that a later holder of %s ended it; A logged:\n%s", stagingLease, a.logs.String())
	}
}

// TestAStagingStepEndsOnceNoSessionHoldsItsLease: a step whose lease session ended, with no other
// process to take the lease, finds the lease held by no session at its next keep of the claim, an
// eighth of the claim interval later, and its context ends.
func TestAStagingStepEndsOnceNoSessionHoldsItsLease(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	const claim = 800 * time.Millisecond
	steps := newStagingSteps(false)
	a := newStagingProcess(t, r, "A", steps, claim, true)
	ctx := t.Context()

	aDone := a.start(ctx)
	a.awaitEntered(t, steps, aDone)
	dutytest.LoseLease(t, r.p, stagingLease)
	if _, ended := testwait.Within(aDone, 30*time.Second); !ended {
		t.Fatalf("A's step ran on for 30s after no session held %s, with a keep of the claim due each %s; A logged:\n%s", stagingLease, claim/8, a.logs.String())
	}
	if !a.logged(t, "dispatch: merge bot: no session holds the staging lease; the staging step ends") {
		t.Fatalf("A's step did not log that no session holds %s; A logged:\n%s", stagingLease, a.logs.String())
	}
}

// TestAStagingStepKeepsItsClaimFromAProcessWithoutTheLease: a process from before the staging
// lease steps a repository under the claim alone. While a leased step runs past the claim
// interval, it keeps the claim from coming due, so that process does not step beside it. When the
// step ends, it moves the claim back to the time the step took it, and that process steps.
func TestAStagingStepKeepsItsClaimFromAProcessWithoutTheLease(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	const claim = 4 * time.Second
	steps := newStagingSteps(false)
	a, old := newStagingProcess(t, r, "A", steps, claim, true), newStagingProcess(t, r, "old", steps, claim, false)
	ctx := t.Context()

	aDone := a.start(ctx)
	a.awaitEntered(t, steps, aDone)
	claimedAt := stagingClaimAt(t, r)
	testwait.Eventually(t, "A's step to run past one claim interval", func() bool {
		var past bool
		if err := r.p.QueryRow(ctx, `select now() > $1::timestamptz + $2::bigint * interval '1 microsecond'`,
			claimedAt, (claim + claim/4).Microseconds()).Scan(&past); err != nil {
			t.Fatal(err)
		}
		return past
	})
	oldDone := old.start(ctx)
	select {
	case who := <-steps.entered:
		t.Fatalf("process %s stepped %s while A's leased step ran past the claim interval; the claim was taken at %s and is at %s",
			who, stagingRepo, claimedAt, stagingClaimAt(t, r))
	case <-oldDone:
	case <-testwait.Context(t).Done():
		t.Fatal("the process without the lease neither entered the staging step nor ended")
	}
	close(steps.release)
	testwait.Receive(t, "A's step to end after the release", aDone)
	if at := stagingClaimAt(t, r); !at.Equal(claimedAt) {
		t.Fatalf("A's step left the claim at %s, want it moved back to %s, when the step took it", at, claimedAt)
	}
	old.bot.OnPass(ctx, stagingRepo)
	old.bot.Step(ctx)
	select {
	case who := <-steps.entered:
		if who != "old" {
			t.Fatalf("process %s entered the staging step, want the process without the lease", who)
		}
	default:
		t.Fatalf("the process without the lease did not step %s once A's step ended; it logged:\n%s", stagingRepo, old.logs.String())
	}
}

// TestAReplicaWhoseBuildPassFailedWaitsLongerForTheLeasedStagingStep: under the staging lease too,
// a replica whose last build pass of the repository failed waits two step intervals longer for the
// staging claim, so a replica that can read the build takes the step first. The claim was taken two
// hours ago: due at the staging interval of an hour, and not yet at that hour and two steps of an
// hour. The control, a replica without the failed pass, takes the same claim.
func TestAReplicaWhoseBuildPassFailedWaitsLongerForTheLeasedStagingStep(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	steps := newStagingSteps(true)
	failed := newStagingProcess(t, r, "failed", steps, time.Hour, true)
	healthy := newStagingProcess(t, r, "healthy", steps, time.Hour, true)
	failed.bot.Intervals.Step, healthy.bot.Intervals.Step = time.Hour, time.Hour
	mergebot.FailBuildPassForTest(failed.bot, stagingRepo)
	makeStagingClaimDue(t, r)
	due := stagingClaimAt(t, r)
	ctx := t.Context()

	failed.bot.OnPass(ctx, stagingRepo)
	failed.bot.Step(ctx)
	if !failed.logged(t, "dispatch duty: leased pass ran") {
		t.Fatalf("the failed replica's step did not run under %s; it logged:\n%s", stagingLease, failed.logs.String())
	}
	select {
	case who := <-steps.entered:
		t.Fatalf("process %s stepped %s at a claim taken two hours ago, want the failed replica to wait for three hours", who, stagingRepo)
	default:
	}
	if at := stagingClaimAt(t, r); !at.Equal(due) {
		t.Fatalf("the failed replica moved the claim from %s to %s, want it left due", due, at)
	}
	healthy.bot.OnPass(ctx, stagingRepo)
	healthy.bot.Step(ctx)
	select {
	case who := <-steps.entered:
		if who != "healthy" {
			t.Fatalf("process %s entered the staging step, want the healthy replica", who)
		}
	default:
		t.Fatalf("control: the healthy replica did not step %s at a claim taken two hours ago; it logged:\n%s", stagingRepo, healthy.logs.String())
	}
}

// TestAProcessThatSkipsItsStagingStepLeavesTheClaimDue: a process takes the staging lease before
// the claim, so its step skips on a lease held elsewhere without taking the due claim, and steps
// at that claim once the lease is free.
func TestAProcessThatSkipsItsStagingStepLeavesTheClaimDue(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	steps := newStagingSteps(true)
	b := newStagingProcess(t, r, "B", steps, time.Hour, true)
	ctx := t.Context()
	callers, err := r.p.Leases()
	if err != nil {
		t.Fatal(err)
	}
	holder, err := callers.For("the test's holder of the staging lease")
	if err != nil {
		t.Fatal(err)
	}
	held, free, holderDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(holderDone)
		duty.Exclusive(ctx, slog.New(slog.DiscardHandler), holder, stagingLease, time.Time{}, 0, func(ctx context.Context) {
			close(held)
			select {
			case <-free:
			case <-ctx.Done():
			}
		})
	}()
	testwait.Receive(t, "the test to hold the staging lease", held)
	makeStagingClaimDue(t, r)
	due := stagingClaimAt(t, r)

	b.bot.OnPass(ctx, stagingRepo)
	b.bot.Step(ctx)
	if !b.logged(t, "dispatch duty: leased pass skipped") {
		t.Fatalf("B's step did not skip on %s held elsewhere; B logged:\n%s", stagingLease, b.logs.String())
	}
	if at := stagingClaimAt(t, r); !at.Equal(due) {
		t.Fatalf("B's skipped step moved the due claim from %s to %s, want it left due", due, at)
	}
	select {
	case who := <-steps.entered:
		t.Fatalf("process %s entered the staging step while the test held %s", who, stagingLease)
	default:
	}
	close(free)
	testwait.Receive(t, "the test's lease to be free", holderDone)
	b.bot.OnPass(ctx, stagingRepo)
	b.bot.Step(ctx)
	select {
	case <-steps.entered:
	default:
		t.Fatalf("B did not step %s at the due claim once the lease was free; B logged:\n%s", stagingRepo, b.logs.String())
	}
}

// TestABotWithoutAStagingLeaseSaysSoOnce: a bot without StagingLeases steps under the claim alone
// and logs that once, not at each step.
func TestABotWithoutAStagingLeaseSaysSoOnce(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	old := newStagingProcess(t, r, "old", newStagingSteps(true), time.Hour, false)
	ctx := t.Context()
	for range 2 {
		old.bot.OnPass(ctx, stagingRepo)
		old.bot.Step(ctx)
	}
	var said int
	for _, line := range logtest.JSONLines(t, old.logs.String()) {
		if msg, _ := line["msg"].(string); line["level"] == "WARN" && strings.HasPrefix(msg, "dispatch: merge bot: the bot has no staging lease") {
			said++
		}
	}
	if said != 1 {
		t.Fatalf("two steps without a staging lease logged it %d times, want once; the bot logged:\n%s", said, old.logs.String())
	}
}

type pushFenceProbe struct {
	mergebot.StagingStore
	intended func()
}

func (p pushFenceProbe) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	ok, err := p.StagingStore.IntendPush(ctx, repo, id, after, expectRun, push)
	if ok && err == nil {
		p.intended()
	}
	return ok, err
}

// TestAStagingStepSendsNoPushOnceALaterHolderTookItsLease: a step records its intent to push a
// staging ref, and checks its fence just before it sends the push. Where a later holder advanced
// the staging lease's generation in between, the step sends no push and its pass logs that a later
// holder ended it. The control, with no advance, sends the push.
func TestAStagingStepSendsNoPushOnceALaterHolderTookItsLease(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{false, true} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			ctx := t.Context()
			callers, err := r.p.Leases()
			if err != nil {
				t.Fatal(err)
			}
			leases, err := callers.For("merge bot staging")
			if err != nil {
				t.Fatal(err)
			}
			logs := &logtest.Buffer{}
			intended := func() {
				if moved {
					if _, err := duty.AdvanceGeneration(ctx, r.p, stagingLease); err != nil {
						t.Error(err)
					}
				}
			}
			b := &mergebot.Bot{
				Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}, GroupSizes: mergebot.GroupSizes{stagingRepo: 4}, Store: r.s,
				Stagings:      pushFenceProbe{StagingStore: r.s, intended: intended},
				StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens, Rules: judgedRules{r},
				Intervals: mergebot.Intervals{Staging: time.Hour}, StagingLeases: leases,
				Log: slog.New(slog.NewJSONHandler(logs, nil)),
			}
			r.evaluate(t, b)
			b.OnPass(ctx, stagingRepo)
			b.Step(ctx)
			if pushes := r.first(t).Pushes; len(pushes) != 1 {
				t.Fatalf("the step recorded pushes %+v, want its one intended push; the bot logged:\n%s", pushes, logs.String())
			}
			r.builder.mu.Lock()
			var sent int
			for _, req := range r.builder.sent {
				if req.Push {
					sent++
				}
			}
			r.builder.mu.Unlock()
			ended := stagingProcess{name: "the step", bot: b, logs: logs}.logged(t,
				"dispatch duty: leased pass ended by a later holder of its lease or of a lease it ran inside; its period is left unserved")
			switch {
			case moved && (sent != 0 || !ended):
				t.Fatalf("after a later holder took %s, the step sent %d pushes and logged a later holder's end %t; want none and true; the bot logged:\n%s",
					stagingLease, sent, ended, logs.String())
			case !moved && sent != 1:
				t.Fatalf("control: the step sent %d pushes under its own lease, want 1; the bot logged:\n%s", sent, logs.String())
			}
		})
	}
}
