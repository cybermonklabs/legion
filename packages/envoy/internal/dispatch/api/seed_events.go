package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SeedIssueCreatedPayload(ctx context.Context, tx pgx.Tx, key string, created func(*model.Issue)) (model.IssueEventPayload, error) {
	issue, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	created(&issue)
	changes, err := issueEdgeChanges(ctx, tx, unsetIssue, issue, false)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return newIssueEventPayload(ctx, tx, issue, changes, issueChangedFields(unsetIssue, issue))
}

func SeedIssueUpdatedPayload(ctx context.Context, tx pgx.Tx, key string, before, after func(*model.Issue)) (model.IssueEventPayload, error) {
	from, err := seededIssue(ctx, tx, key)
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	to := from
	to.Labels, to.BlockedBy = slices.Clone(from.Labels), slices.Clone(from.BlockedBy)
	before(&from)
	after(&to)
	changed := issueChangedFields(from, to)
	changes, err := issueEdgeChanges(ctx, tx, from, to, slices.Contains(changed, "title"))
	if err != nil {
		return model.IssueEventPayload{}, err
	}
	return newIssueEventPayload(ctx, tx, to, changes, changed)
}

func SeedIssueClaimedPayload(ctx context.Context, tx pgx.Tx, key string, claimed func(*model.Issue)) (any, error) {
	issue, err := seededIssue(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	ancestors, err := issueAncestors(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	claimed(&issue)
	if issue.Claim == nil {
		return nil, fmt.Errorf("issue %s holds no claim", key)
	}
	return claimEvent("issue.claimed", key, issue.Claim.Actor, issue, nil, "claimed", ancestors).Payload, nil
}

func SeedArtifactCreatedPayload(ctx context.Context, tx pgx.Tx, id string, changes model.ReferenceChanges) (any, error) {
	artifact, err := loadArtifactRowByID(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := loadArtifactDetails(ctx, tx, []*model.Artifact{&artifact}); err != nil {
		return nil, err
	}
	return docs.ArtifactCreatedEventPayload(artifact, changes), nil
}

func SeedAskAnsweredPayload(ask model.Ask, changes model.ReferenceChanges, scope string) any {
	return answerTransition(model.Actor{}, nil, nil, answerOptions{}).Payload(model.NewAskEventPayload(ask, changes, scope))
}

func seededIssue(ctx context.Context, tx pgx.Tx, key string) (model.Issue, error) {
	issue, _, err := loadIssueForm(ctx, tx, key, issueRowForm{progress: true, eligibility: true})
	return issue, err
}
