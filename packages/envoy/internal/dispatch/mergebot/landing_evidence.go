package mergebot

import (
	"context"
	"errors"
	"strings"

	"github.com/sjawhar/envoy/githubrate"
)

// recheckMembers reads readiness before each merge and staging evidence before
// the first. An incomplete selection or later readiness stop does not erase a known failed check.
func (l *landing) recheckMembers(ctx context.Context, seen evaluated, members []Member, first bool) (bool, error) {
	_, run := stagingPushPosition(l.s.Pushes)
	var left []StagingLeft
	incomplete := false
	for _, m := range members {
		results, err := l.b.landingMemberReady(ctx, l.s, seen, m)
		if errors.Is(err, errLandingWaits) {
			return false, nil
		}
		if err != nil {
			return false, l.failFor(ctx, m, err.Error(), left...)
		}
		if !first || len(results.GroupChecks) == 0 {
			continue
		}
		checks, complete, err := l.store.GroupTargetFailures(ctx, l.s.Repo, l.s.SHA, run, m, results.GroupChecks)
		if err != nil {
			return false, err
		}
		if complete && len(checks) == 0 {
			continue
		}
		if left == nil {
			left = make([]StagingLeft, 0, len(members))
		}
		if !complete {
			incomplete = true
			l.b.log().ErrorContext(ctx, "dispatch: merge bot: the staging run sent no selection report for a member",
				"repo", l.s.Repo, "staging", l.s.ID, "number", m.Number, "head", m.Head, "run", run)
			continue
		}
		left = append(left, stagingLeft(l.s, m, LeftGroupCheckFailed, run, strings.Join(checks, ", ")))
	}
	if incomplete {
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
