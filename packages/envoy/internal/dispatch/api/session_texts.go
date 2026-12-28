package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) shownSessions(ctx context.Context, ids []string) (func(id string) bool, error) {
	everyOne := func(string) bool { return true }
	if len(ids) == 0 {
		return everyOne, nil
	}
	viewer, err := s.requestViewer(asof.WithoutCut(ctx))
	if err != nil {
		return nil, err
	}
	named := make([]contracts.DispatchWorkflowActor, len(ids))
	for index, id := range ids {
		named[index] = contracts.DispatchWorkflowActor{Kind: "session", ID: id}
	}
	hides, err := hiddenAgents(ctx, s.deps.Store.Pool, viewer, named)
	if err != nil {
		return nil, err
	}
	return func(id string) bool { return !hides(contracts.DispatchWorkflowActor{Kind: "session", ID: id}) }, nil
}

func (s *server) hideStepSessions(ctx context.Context, tasks []model.StepTask) error {
	var ids []string
	for _, task := range tasks {
		for _, step := range task.Steps {
			if step.Session != "" {
				ids = append(ids, step.Session)
			}
		}
	}
	shown, err := s.shownSessions(ctx, ids)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		for index := range task.Steps {
			if step := &task.Steps[index]; step.Session != "" && !shown(step.Session) {
				step.Session = ""
			}
		}
	}
	return nil
}

func (s *server) hideHandoffSessions(ctx context.Context, handoffs ...*model.HandoffSummary) error {
	var ids []string
	for _, handoff := range handoffs {
		if handoff.StepSession != nil {
			ids = append(ids, *handoff.StepSession)
		}
	}
	shown, err := s.shownSessions(ctx, ids)
	if err != nil {
		return err
	}
	for _, handoff := range handoffs {
		if handoff.StepSession != nil && !shown(*handoff.StepSession) {
			handoff.StepSession = nil
		}
	}
	return nil
}
