package mergebot

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// StagingLeasePrefix begins the name of each repository's staging lease, merge-bot-staging:<repo>.
// A bot with StagingLeases runs each staging step of repo under that lease, held on a lease-pool
// connection for the whole step. It takes the lease before the staging claim, so a process that
// skips its step while another holds the lease leaves the claim due. While the step runs, it keeps
// the claim from coming due (StagingStore.KeepStagingClaim) at each eighth of the claim interval,
// so a process that steps under the claim alone waits for the step too, and when the step ends it
// moves the claim back to the time the step took it (StagingStore.ReturnStagingClaim). A keep
// counts only while the claim still holds the time the step took or last kept. Where it holds
// another time, the step ends and moves the claim neither on nor back: another process took the
// claim, as a process that steps under the claim alone does once the claim comes due while the
// step's keeps fail, or a keep of the step committed and its answer was lost.
//
// The step's writes to the staging store are fenced (duty.ExclusiveFenced), the claim's too: each
// commits only while the lease's generation is the one the step took. The merge bot's page of the
// docs site (merge-bot.md) lists the writes and the effects outside the database that are not
// fenced. The merge window's lease, which a landing takes inside the step, keeps this fence beside
// its own (duty.WithFence). Where the lease's connection dies, PostgreSQL frees the lease, and another
// process can take it and step repo while the first step still runs. Each fenced write of the
// first step is then refused once the other process advances the lease's generation, and the
// step's next keep that the database answers finds the lease held by no session, or its generation
// moved, and ends the step's context. The keeps run one at a time, one at each eighth of the claim
// interval, so a slow keep delays the next one. Each keep runs under the lease's context for at
// most stagingClaimWrite, not under the step's: the end of the step waits for a keep in flight,
// which can have committed, and moves the claim back from the time that keep answered. The step
// checks its fence just before it pushes a staging ref (StagingStore.LeaseStands), and appends a
// Job's fenced intent just before it creates the Job; a push or Job create already sent is not
// undone.
//
// A bot without StagingLeases steps repo under the claim alone, as a process from before the
// staging lease does, and logs that once. Dispatch's start refuses such a bot where a repository is
// in land mode (Bot.CheckStagingLeases), so in Dispatch only a repository in another mode steps so.
const StagingLeasePrefix = "merge-bot-staging:"

// ErrStagingClaimTaken is the answer of StagingStore.KeepStagingClaim where a session holds the
// staging lease and the claim no longer holds the time that the step took or last kept.
var ErrStagingClaimTaken = errors.New("the staging claim no longer holds the time that the step last kept")

// ErrLandWithoutStagingLeases is the refusal of Bot.CheckStagingLeases: a repository is in land
// mode, and the bot has no StagingLeases.
var ErrLandWithoutStagingLeases = errors.New("a repository in land mode needs the staging lease of each staging step, and the merge bot has no StagingLeases")

// CheckStagingLeases refuses a bot that has a repository of repos in land mode and no
// StagingLeases, with ErrLandWithoutStagingLeases naming each such repository. Without the lease,
// a staging step that outlasts its claim can run beside another process's step of the same
// repository, and in land each step can merge. A start of the bot calls it before the bot's loop,
// so land has no path that only logs the missing lease. A repository in any other mode passes.
func (b *Bot) CheckStagingLeases(repos []string) error {
	if b.StagingLeases != nil {
		return nil
	}
	var land []string
	for _, repo := range repos {
		if b.Modes.Of(repo) == ModeLand {
			land = append(land, repo)
		}
	}
	if len(land) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", ErrLandWithoutStagingLeases, strings.Join(land, ", "))
}

const (
	stagingClaimKeeps = 8
	// stagingClaimWrite bounds each keep of the claim and its return.
	stagingClaimWrite = 5 * time.Second
)

var errStagingLeaseLost = errors.New("no session holds the staging lease of the step")

func (b *Bot) leasedStageStep(ctx context.Context, repo string) {
	if b.StagingLeases == nil {
		b.unleased.Do(func() {
			b.log().Warn("dispatch: merge bot: the bot has no staging lease; each staging step runs under the staging claim alone, so a step that outlasts its claim can run beside another process's step")
		})
		if _, claimed := b.claimStagingStep(ctx, repo); claimed {
			b.stageStep(ctx, repo)
		}
		return
	}
	duty.ExclusiveFenced(ctx, b.log(), b.StagingLeases, StagingLeasePrefix+repo, time.Time{}, 0, func(ctx context.Context) {
		claimedAt, claimed := b.claimStagingStep(ctx, repo)
		if !claimed {
			return
		}
		stepCtx, end := b.keepStagingClaim(ctx, repo, claimedAt)
		defer end()
		b.stageStep(stepCtx, repo)
	})
}

// claimStagingStep takes repo's staging claim where it is due. A replica whose last build pass of
// repo failed waits two step intervals longer for the claim, so a replica that can read the build
// takes it first. The keeps of the claim use the claim interval alone, the shortest that any
// replica waits.
func (b *Bot) claimStagingStep(ctx context.Context, repo string) (time.Time, bool) {
	intervals := b.intervals()
	interval := intervals.Staging
	if failed, _ := b.buildPassFailed.Load(repo); failed == true {
		interval += 2 * intervals.Step
	}
	claimedAt, claimed, err := b.Stagings.ClaimStagingStep(ctx, repo, interval)
	if err != nil {
		b.log().Warn("dispatch: merge bot: claim the staging step", "repo", repo, "error", err)
		return time.Time{}, false
	}
	return claimedAt, claimed
}

func (b *Bot) keepStagingClaim(ctx context.Context, repo string, claimedAt time.Time) (context.Context, func()) {
	interval := b.intervals().Staging
	every := max(interval/stagingClaimKeeps, time.Millisecond)
	stepCtx, cancel := context.WithCancelCause(ctx)
	kept := claimedAt
	taken := false
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-stepCtx.Done():
				return
			case <-tick.C:
			}
			at, held, err := b.keepStagingClaimOnce(ctx, repo, kept, interval, 2*every)
			switch {
			case errors.Is(err, ErrStagingClaimTaken):
				b.log().Warn("dispatch: merge bot: the staging claim no longer holds the time that this step last kept; the staging step ends and leaves the claim as it is", "repo", repo, "lease", StagingLeasePrefix+repo)
				taken = true
				cancel(ErrStagingClaimTaken)
				return
			case err != nil:
				if stepCtx.Err() == nil {
					b.log().Warn("dispatch: merge bot: keep the staging claim", "repo", repo, "error", err)
				}
			case !held:
				b.log().Warn("dispatch: merge bot: no session holds the staging lease; the staging step ends", "repo", repo, "lease", StagingLeasePrefix+repo)
				cancel(errStagingLeaseLost)
				return
			default:
				kept = at
			}
		}
	}()
	return stepCtx, func() {
		cancel(nil)
		<-stopped
		if taken || kept.Equal(claimedAt) {
			return
		}
		returnCtx, done := context.WithTimeout(context.WithoutCancel(ctx), stagingClaimWrite)
		defer done()
		if err := b.Stagings.ReturnStagingClaim(returnCtx, repo, claimedAt, kept); err != nil && !errors.Is(err, duty.ErrFenced) {
			b.log().Warn("dispatch: merge bot: return the staging claim", "repo", repo, "error", err)
		}
	}
}

// keepStagingClaimOnce runs one keep under the lease's context, not the step's: the end of the
// step waits for a keep in flight, which can have committed, so that its answer counts for the
// return of the claim.
func (b *Bot) keepStagingClaimOnce(ctx context.Context, repo string, own time.Time, interval, margin time.Duration) (time.Time, bool, error) {
	keepCtx, done := context.WithTimeout(ctx, stagingClaimWrite)
	defer done()
	return b.Stagings.KeepStagingClaim(keepCtx, repo, own, interval, margin)
}
