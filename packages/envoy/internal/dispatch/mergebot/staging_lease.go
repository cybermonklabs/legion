package mergebot

import (
	"context"
	"errors"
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
// counts only while the claim still holds the step's own time: where another process took the
// claim, as a process that steps under the claim alone does once the claim comes due while the
// step's keeps fail, the step ends and moves that claim neither on nor back.
//
// The step's writes to the staging store are fenced (duty.ExclusiveFenced), the claim's too: each
// commits only while the lease's generation is the one the step took. Two kinds of write of the
// step are not fenced: the notices that tell an issue why a member left a staging (Teller), which
// are told once for each staging and head, and what the readiness read records of a task's carry
// (recordTaskCarry in api/delivery), which it proves again under the issue's lock. The merge
// window's lease, which a landing takes inside the step, keeps this fence beside its own
// (duty.WithFence). Where the lease's connection dies, PostgreSQL frees the lease, and another
// process can take it and step repo while the first step still runs. Each fenced write of the
// first step is then refused once the other process holds the lease, and its keep-alive finds the
// lease held by no session, or its generation moved, and ends the step's context within about an
// eighth of the claim interval. The step checks its fence just before it pushes a staging ref
// (StagingStore.LeaseStands), and appends a Job's fenced intent just before it creates the Job; a
// push or Job create already sent is not undone, and the next step treats it as the work of a
// process that died after it sent it.
//
// A bot without StagingLeases steps repo under the claim alone, as a process from before the
// staging lease does, and logs that once.
const StagingLeasePrefix = "merge-bot-staging:"

// ErrStagingClaimTaken is the answer of StagingStore.KeepStagingClaim where a session holds the
// staging lease and the claim holds a time that is not the step's own.
var ErrStagingClaimTaken = errors.New("the staging claim holds another process's time")

const (
	stagingClaimKeeps  = 8
	stagingClaimReturn = 5 * time.Second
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

func (b *Bot) claimStagingStep(ctx context.Context, repo string) (time.Time, bool) {
	claimedAt, claimed, err := b.Stagings.ClaimStagingStep(ctx, repo, b.intervals().Staging)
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
			at, held, err := b.Stagings.KeepStagingClaim(stepCtx, repo, kept, interval, 2*every)
			switch {
			case errors.Is(err, ErrStagingClaimTaken):
				b.log().Warn("dispatch: merge bot: another process took the staging claim; the staging step ends and leaves that claim", "repo", repo, "lease", StagingLeasePrefix+repo)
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
		returnCtx, done := context.WithTimeout(context.WithoutCancel(ctx), stagingClaimReturn)
		defer done()
		if err := b.Stagings.ReturnStagingClaim(returnCtx, repo, claimedAt, kept); err != nil && !errors.Is(err, duty.ErrFenced) {
			b.log().Warn("dispatch: merge bot: return the staging claim", "repo", repo, "error", err)
		}
	}
}
