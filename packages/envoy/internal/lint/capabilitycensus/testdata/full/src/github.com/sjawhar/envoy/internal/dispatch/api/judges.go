package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/plantstore"
)

// The judges reach every planted rule a judge may reach, and name five wrong at-calls.

func (s *server) judgeStep(ctx context.Context, q queryer, step ruleStep) error {
	_ = s.refuseForeignSession(nil)
	return nil
}

func (s *server) judgeA(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if step.input == "beneath" {
		return ruleAtCallOf(apicode.IssueClosed, "decided beneath", (*server).decideBeneath), nil
	}
	if step.input == "ci" {
		return ruleAtCallOf(apicode.CheckProvedByCI, "proved by CI", checkProvedByCI), nil
	}
	requirePerson(nil, nil)
	requireP0Scope(nil, nil)
	requireOwnSession(nil, nil, false, apicode.ActorSessionMismatch)
	if err := refuseWithoutProject(step.input); err != nil {
		return nil, err
	}
	if err := refuseSpecForm(step.input); err != nil {
		return nil, err
	}
	if err := refuseHeldClaim(step.input); err != nil {
		return nil, err
	}
	if err := refuseUncoveredProject(access.Credential{}, step.input); err != nil {
		return nil, err
	}
	if err := refuseClosedIssue(false); err != nil {
		return nil, err
	}
	if err := refuseP0WithoutScope(step.input); err != nil {
		return nil, err
	}
	if err := refuseStateChange(step.input); err != nil {
		return nil, err
	}
	if err := s.refuseUnknownParent(ctx, q, step.input); err != nil {
		return nil, err
	}
	if err := s.parseAssignee(ctx, step.input); err != nil {
		return nil, err
	}
	if err := refuseHiddenMention(model.Viewer{}, step.input); err != nil {
		return nil, err
	}
	if err := refuseSharedRule(step.input); err != nil {
		return nil, err
	}
	if err := s.store.Apply(step.input); err != nil {
		return nil, err
	}
	if err := refuseStoredState(step.input); err != nil {
		return nil, err
	}
	if err := refuseClosedRow(model.Issue{}); err != nil {
		return nil, err
	}
	if err := refuseLinkedDocument(model.Artifact{}); err != nil {
		return nil, err
	}
	if err := mergeLabels(nil); err != nil {
		return nil, err
	}
	if err := limitLabels(""); err != nil {
		return nil, err
	}
	if _, err := s.requireDocument(ctx, q, step.input); err != nil {
		return nil, err
	}
	ruleAtCallOf(apicode.IssueClosed, "takes a writer", writeRefusalDirectly)
	ruleAtCallOf(apicode.IssueClosed, "makes no refusal", noRefusal)
	ruleAtCallOf(apicode.IssueClosed, "reaches no rule", s.store.Quiet)
	ruleAtCallOf(apicode.IssueClosed, "unexported", plantstore.NewChecker().Check)
	ruleAtCallOf(apicode.ArtifactDeleted, "a code it does not make", refuseClosedIssue)
	return nil, nil
}

func (s *server) judgeB(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	return nil, nil
}

func (s *server) judgeC(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	if step.input == "stamped" {
		return ruleAtCallOf(apicode.PreconditionFailed, "stamped on every call", (*plantstore.Store).Stamp), nil
	}
	return nil, s.store.Visibility(step.input)
}
