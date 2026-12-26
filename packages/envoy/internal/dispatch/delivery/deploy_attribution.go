package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverydata"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverystore"
)

const attributionPassPullRequests = 200

const attributionPassCalls = 100

const attributionTurnCalls = 10

func (r *Reconcile) reconcileDeployAttribution(ctx context.Context) error {
	pending, err := deliverystore.ListUnattributedPullRequests(ctx, r.pool, attributionPassPullRequests)
	if err != nil {
		return fmt.Errorf("list the pull requests no deploy is attributed: %w", err)
	}
	budget := newCallBudget(attributionPassCalls)
	attributed := 0
	defer func() {
		if len(pending) > 0 {
			slog.Info("dispatch delivery: attributed pull requests to deploys", "listed", len(pending), "pull_requests", attributed, "calls", budget.spent)
		}
	}()
	unanswered := map[string]bool{}
	reads := map[deployCommit]deployCommitAnswer{}
	for _, pr := range pending {
		repo := strings.ToLower(pr.Repo)
		if unanswered[repo] {
			continue
		}
		holder, ended, err := r.firstHoldingDeploy(ctx, pr, budget, reads)
		if err != nil {
			return err
		}
		switch ended {
		case passAttributed:
			if err := deliverystore.AttributePullRequest(ctx, r.pool, pr, holder); err != nil {
				return fmt.Errorf("attribute %s#%d to deploy %d: %w", pr.Repo, pr.Number, holder, err)
			}
			attributed++
		case passTried:
			if err := deliverystore.MarkAttributionTried(ctx, r.pool, pr); err != nil {
				return fmt.Errorf("record that the turn of %s#%d ended with no holder: %w", pr.Repo, pr.Number, err)
			}
		case passUnanswered:
			unanswered[repo] = true
		case passSpent:
			return nil
		}
	}
	return nil
}

type passAnswer int

const (
	passAttributed passAnswer = iota
	passTried
	passUnanswered
	passSpent
)

type deployCommit struct {
	repo, commit string
}

type deployCommitAnswer int

const (
	deployCommitAbsent deployCommitAnswer = iota
	deployCommitHeld
	deployCommitUnread
)

func (r *Reconcile) firstHoldingDeploy(
	ctx context.Context, pr deliverydata.UnattributedPullRequest, budget *callBudget, reads map[deployCommit]deployCommitAnswer,
) (holder int64, ended passAnswer, err error) {
	candidates, err := deliverystore.ListDeployCandidates(ctx, r.pool, pr)
	if err != nil {
		return 0, passSpent, fmt.Errorf("read the deploys that can hold %s#%d: %w", pr.Repo, pr.Number, err)
	}
	calls := 0
	mayCall := func() (passAnswer, bool) {
		if calls == attributionTurnCalls {
			return passTried, false
		}
		if !budget.reserve(1) {
			return passSpent, false
		}
		calls++
		return 0, true
	}
	asked := map[string]HoldAnswer{}
	for _, candidate := range candidates {
		answer, known := asked[candidate.Commit]
		var failure error
		switch {
		case known:
		case candidate.Stored != nil:
			answer = holdAnswerOf(*candidate.Stored)
		default:
			if end, ok := mayCall(); !ok {
				return 0, end, nil
			}
			answer, failure = r.branches.commitHolds(ctx, r.pool, r.github, pr.Repo, candidate.Commit, pr.Merge, time.Now(), false)
			budget.settle(1, 1)
		}
		if answer == HoldUnknown {
			if !pairFailure(failure) {
				return 0, passUnanswered, nil
			}
			key := deployCommit{repo: strings.ToLower(pr.Repo), commit: candidate.Commit}
			read, cached := reads[key]
			if !cached {
				if end, ok := mayCall(); !ok {
					return 0, end, nil
				}
				read = r.readDeployCommit(ctx, pr.Repo, candidate.Commit)
				budget.settle(1, 1)
				reads[key] = read
			}
			switch read {
			case deployCommitHeld:
				return 0, passTried, nil
			case deployCommitUnread:
				return 0, passUnanswered, nil
			}
			storeCommitHolds(ctx, r.pool, pr.Repo, candidate.Commit, pr.Merge, false, time.Now())
			answer = DoesNotHold
		}
		asked[candidate.Commit] = answer
		if answer == Holds {
			return candidate.ID, passAttributed, nil
		}
	}
	return 0, passTried, nil
}

func (r *Reconcile) readDeployCommit(ctx context.Context, repoFull, commit string) deployCommitAnswer {
	held, err := RepositoryHoldsCommit(ctx, r.github, repoFull, commit)
	switch {
	case err != nil:
		if !cannotSeeRepository(err) {
			slog.Warn("dispatch: ask whether a repository holds a deploy's commit", "repo", repoFull, "commit", commit, "error", err)
		}
		return deployCommitUnread
	case held:
		return deployCommitHeld
	default:
		return deployCommitAbsent
	}
}
