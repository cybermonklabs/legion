package delivery

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// ResultsRepairCaller is the caller kind of every GitHub read the delivery reconcile's re-read of
// unread results facts makes (githubrate.WithCaller), which Dispatch's github_rate messages list
// beside every other kind.
const ResultsRepairCaller = "results_repair"

// UnreadResultsFactsPerPass is how many facts a writer stored unread one reconcile pass reads
// again, oldest first (ListUnreadResultsFacts).
const UnreadResultsFactsPerPass = 50

// resultsRepairPriority is how long one step holds the priority of the results_repair share, which
// the step takes again every resultsRepairPriorityEvery rows while it still has rows to read. A
// step that dies lets the priority end on its own.
const resultsRepairPriority = time.Minute

const resultsRepairPriorityEvery = 20

// reconcileResultsReads reads again, through the results_repair share, the facts a writer stored
// unread (ListUnreadResultsFacts): a repository's default branch, a commit's pull requests, a
// branch's history holding a commit, a merge-hold pair and a merged pull request's merge state.
// Each read that answers replaces the unread row with the answer; a read GitHub refuses is an
// answer of its own and leaves no row; any other failed read stamps the row with the failure and
// the pass's read id, for a later pass.
//
// The step holds the share's priority while it runs, so the history fill, the share's last caller,
// yields its sends to the rows a reader is waiting on. A refused permit ends the step: the hour's
// sends are spent, and the rows left wait for a later pass. It takes no hold of its own, since
// each pass already runs on one replica (deliveryReconcileLease).
func (r *Reconcile) reconcileResultsReads(ctx context.Context) error {
	if r.github == nil {
		return nil
	}
	facts, err := ListUnreadResultsFacts(ctx, r.pool, UnreadResultsFactsPerPass)
	if err != nil || len(facts) == 0 {
		return err
	}
	share := &SendAllowance{Pool: r.pool, Name: ResultsRepairAllowance, PerHour: ResultsRepairSendsPerHour}
	if err := share.HoldPriority(ctx, resultsRepairPriority); err != nil {
		return err
	}
	defer func() {
		if err := share.ReleasePriority(context.WithoutCancel(ctx)); err != nil {
			r.logger().Error("dispatch delivery: release the priority of the results repair share", "error", err)
		}
	}()
	passID := ReadIDOf(ctx)
	called := githubrate.WithCaller(ctx, ResultsRepairCaller)
	passClock, _ := r.clock.(clock.Clock)
	reads := &FactReads{Pool: r.pool, GitHub: r.github, Attributor: r.attributor, Events: r.events, Clock: passClock}
	permitted := githubapp.WithRESTRequestPermit(called, share.Permit)
	var read, refused, failed int
	for index, fact := range facts {
		if index > 0 && index%resultsRepairPriorityEvery == 0 {
			if err := share.HoldPriority(called, resultsRepairPriority); err != nil {
				return err
			}
		}
		err := reads.Resolve(permitted, fact)
		switch {
		case err == nil:
			read++
		case errors.Is(err, ErrFactRefused):
			refused++
		case errors.Is(err, ErrSendAllowanceSpent):
			r.logger().Info("dispatch delivery: the results repair share is spent for this hour",
				"read", read, "refused", refused, "failed", failed, "left", len(facts)-index)
			return nil
		default:
			failed++
			githubreads.NoteFailuref(called, "read %s again: %w", fact, err)
			if stored := StoreUnread(ctx, r.pool, fact, UnreadReadFailed, passID, err); stored != nil {
				return stored
			}
		}
	}
	r.logger().Info("dispatch delivery: results facts read again", "read", read, "refused", refused, "failed", failed)
	return nil
}
