package mergebot

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type landingRecheck struct {
	unready      Member
	readinessErr error
	left         []StagingLeft
	incomplete   bool
	targets      []GroupTargetProof
}

// recheckMembers checks the remaining members and their staging evidence before
// each merge. finishRecheck records departures after the base and window input
// have been checked.
func (l *landing) recheckMembers(ctx context.Context, seen evaluated, members []Member, prs map[int]mergewindow.PullRequest, bases map[string]string) (landingRecheck, error) {
	var checked landingRecheck
	for i, m := range members {
		pr := prs[m.Number]
		results, err := l.b.landingMemberReady(ctx, l.s, seen, m, pr, bases[pr.BaseRef])
		if err != nil {
			checked.unready, checked.readinessErr = m, err
			break
		}
		if len(results.GroupChecks) != 0 {
			checked.targets = append(checked.targets, GroupTargetProof{Member: &members[i], Checks: results.GroupChecks})
		}
	}
	_, run := stagingPushPosition(l.s.Pushes)
	failures, current, err := l.store.GroupTargetFailures(ctx, l.s.Repo, l.s.SHA, run, checked.targets)
	if err != nil {
		return landingRecheck{}, err
	}
	if !current {
		checked.readinessErr = errLandingWaits
		return checked, nil
	}
	for _, failure := range failures {
		m := failure.Member
		if checked.left == nil {
			checked.left = make([]StagingLeft, 0, len(failures))
		}
		if failure.SelectionMissing {
			checked.incomplete = true
			l.b.log().ErrorContext(ctx, "dispatch: merge bot: the staging run sent no selection report for a member",
				"repo", l.s.Repo, "staging", l.s.ID, "number", m.Number, "head", m.Head, "run", run)
			continue
		}
		checked.left = append(checked.left, stagingLeft(l.s, *m, LeftGroupCheckFailed, run, strings.Join(failure.Blocks, ", ")))
	}
	return checked, nil
}

// finishRecheck keeps known failed checks when another member is not ready or
// the run's selection is incomplete.
func (l *landing) finishRecheck(ctx context.Context, members []Member, checked landingRecheck) (bool, error) {
	if errors.Is(checked.readinessErr, errLandingWaits) {
		return false, nil
	}
	left := checked.left
	if checked.readinessErr != nil {
		return false, l.failFor(ctx, checked.unready, checked.readinessErr.Error(), left...)
	}
	if checked.incomplete {
		_, run := stagingPushPosition(l.s.Pushes)
		// Known failures are in member order. Give every other member a neutral
		// departure, so FailLanding also defers this exact group.
		known := left
		for _, m := range members {
			if len(known) != 0 && known[0].Number == m.Number {
				known = known[1:]
				continue
			}
			left = append(left, stagingLeft(l.s, m, LeftSelectionMissing, run, ""))
		}
		return false, l.fail(ctx, "selection evidence for the group is incomplete", left...)
	}
	if len(left) != 0 {
		return false, l.fail(ctx, "the staging run did not prove every reached issue check", left...)
	}
	return true, nil
}

// recordReviewRefusals holds only unmerged heads that GitHub still requires to be reviewed.
func (b *Bot) recordReviewRefusals(ctx context.Context, store LandStore, reads LandReads, repo string, action MergeAction, unmerged []MergeLayer, run int64) error {
	for _, layer := range unmerged {
		decision, err := reads.ReviewDecision(githubrate.WithCaller(ctx, GitHubCaller), repo, layer.Number, layer.Head)
		if err != nil {
			b.log().WarnContext(ctx, "dispatch: merge bot: review decision after a refusal is unread", "repo", repo, "number", layer.Number, "err", err)
			continue
		}
		if decision != "REVIEW_REQUIRED" && decision != "CHANGES_REQUESTED" {
			continue
		}
		left := StagingLeft{Repo: repo, Staging: action.Staging, Number: layer.Number, Head: layer.Head,
			IssueKey: b.issueKeyOf(repo, layer.Number), Reason: LeftRefused, Run: run, Test: decision}
		if err := store.RecordLandingDeparture(ctx, left); err != nil {
			return err
		}
	}
	return nil
}
