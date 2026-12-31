package mergebot_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stagingSteps counts the staging steps of two processes that are inside at once. Each step
// stops at its first read of the staging in flight until release closes, and names its process
// on entered as it gets there.
type stagingSteps struct {
	entered chan string
	release chan struct{}

	mu           sync.Mutex
	inside, most int
}

// stagingStepProbe is one process's staging store: the shared one, with each read of the staging
// in flight counted in steps and held there until steps.release closes.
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

// TestTwoProcessesNeverRunARepositorysStagingStepAtOnce: the staging claim paces a repository's
// staging steps, and the claim of process B comes due while the step of process A still runs,
// since the claim is not held for the step. The step holds the repository's staging lease,
// merge-bot-staging:<repo>, for its whole length, so B's due claim skips the step while A's runs,
// and B steps the repository at its next due claim once A's step ended.
func TestTwoProcessesNeverRunARepositorysStagingStepAtOnce(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	callers, err := r.p.Leases()
	if err != nil {
		t.Fatal(err)
	}
	const claim = 50 * time.Millisecond
	steps := &stagingSteps{entered: make(chan string, 8), release: make(chan struct{})}
	type process struct {
		bot  *mergebot.Bot
		logs *logtest.Buffer
	}
	newProcess := func(name string) process {
		leases, err := callers.For("merge bot staging of process " + name)
		if err != nil {
			t.Fatal(err)
		}
		logs := &logtest.Buffer{}
		return process{logs: logs, bot: &mergebot.Bot{
			Modes: mergebot.Modes{stagingRepo: mergebot.ModeStage}, Store: r.s,
			Stagings:      stagingStepProbe{StagingStore: r.s, process: name, steps: steps},
			StagingGitHub: r.g, Builder: r.builder, Tokens: r.tokens,
			Intervals:     mergebot.Intervals{Staging: claim},
			StagingLeases: leases,
			Log:           slog.New(slog.NewJSONHandler(logs, nil)),
		}}
	}
	a, b := newProcess("A"), newProcess("B")
	bounded := testwait.Context(t)
	ctx := t.Context()
	lease := "merge-bot-staging:" + stagingRepo
	leaseLine := func(logs *logtest.Buffer, msg string) bool {
		_, found := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
			return line["msg"] == msg && line["lease"] == lease
		})
		return found
	}
	claimDue := func() bool {
		var due bool
		if err := r.p.QueryRow(ctx, `select claimed_at <= now() - $2::bigint * interval '1 microsecond'
			from merge_bot_staging_claims where repo = $1`, stagingRepo, claim.Microseconds()).Scan(&due); err != nil {
			t.Fatal(err)
		}
		return due
	}
	run := func(p process) <-chan struct{} {
		done := make(chan struct{})
		p.bot.OnPass(ctx, stagingRepo)
		go func() {
			defer close(done)
			p.bot.Step(ctx)
		}()
		return done
	}

	aDone := run(a)
	select {
	case who := <-steps.entered:
		if who != "A" {
			t.Fatalf("process %s entered the first staging step, want A", who)
		}
	case <-aDone:
		t.Fatalf("A's step ended without stepping the staging; A logged:\n%s", a.logs.String())
	case <-bounded.Done():
		t.Fatal("A never entered its staging step")
	}
	testwait.Eventually(t, "A's staging claim to come due again while A's step runs", claimDue)
	bDone := run(b)
	var overlap string
	select {
	case overlap = <-steps.entered:
	case <-bDone:
	case <-bounded.Done():
		t.Fatal("B's step neither entered the staging step nor ended")
	}
	close(steps.release)
	for name, done := range map[string]<-chan struct{}{"A": aDone, "B": bDone} {
		select {
		case <-done:
		case <-bounded.Done():
			t.Fatalf("%s's step never ended after the release", name)
		}
	}
	if overlap != "" {
		t.Fatalf("process %s ran the staging step of %s while process A still ran it (%d steps inside at once); B logged:\n%s",
			overlap, stagingRepo, steps.most, b.logs.String())
	}
	if !leaseLine(b.logs, "dispatch duty: leased pass skipped") {
		t.Fatalf("B's due claim did not skip its step on %s held elsewhere; B logged:\n%s", lease, b.logs.String())
	}
	if !leaseLine(a.logs, "dispatch duty: leased pass ran") {
		t.Fatalf("A's step did not run under %s; A logged:\n%s", lease, a.logs.String())
	}
	for drained := false; !drained; {
		select {
		case <-steps.entered:
		default:
			drained = true
		}
	}

	testwait.Eventually(t, "B's staging claim to come due again after A's step ended", claimDue)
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
	if !leaseLine(b.logs, "dispatch duty: leased pass ran") {
		t.Fatalf("B's step did not run under %s; B logged:\n%s", lease, b.logs.String())
	}
	steps.mu.Lock()
	most := steps.most
	steps.mu.Unlock()
	if most != 1 {
		t.Fatalf("%d staging steps were inside at once, want 1", most)
	}
}
