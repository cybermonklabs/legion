package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) shownSessions(ctx context.Context, ids []string) (func(id string) bool, error) {
	if len(ids) == 0 {
		return everySession, nil
	}
	viewer, err := s.requestViewer(asof.WithoutCut(ctx))
	if err != nil {
		return nil, err
	}
	return shownSessionsTo(ctx, s.deps.Store.Pool, viewer, ids)
}

func everySession(string) bool { return true }

// shownSessionsTo is whether viewer reads the id of a session in a field that holds the id alone. Such a field names no
// owner, so a limited member's own sessions are those that the list of sessions shows them.
func shownSessionsTo(ctx context.Context, q store.Queryer, viewer model.Viewer, ids []string) (func(id string) bool, error) {
	if len(ids) == 0 || access.SeesEveryRow(viewer) {
		return everySession, nil
	}
	ctx = asof.WithoutCut(ctx)
	var own map[string]bool
	if !viewer.Open {
		var err error
		if own, _, err = sessionRows(ctx, q, ids, viewer); err != nil {
			return nil, err
		}
	}
	agentOf := func(id string) contracts.DispatchWorkflowActor {
		return contracts.DispatchWorkflowActor{Kind: "session", ID: id, ReaderOwns: own[id]}
	}
	named := make([]contracts.DispatchWorkflowActor, len(ids))
	for index, id := range ids {
		named[index] = agentOf(id)
	}
	hides, err := hiddenAgents(ctx, q, viewer, named)
	if err != nil {
		return nil, err
	}
	return func(id string) bool { return !hides(agentOf(id)) }, nil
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
