package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// shownSessions says of each of ids whether the answer to the request may name it (sessionsInList). It is for an id that
// a row holds as text beside its own facts. hideSessionActors blanks actors alone and passes such a text, so each read
// that answers one asks here. For a caller who sees every row it reads nothing. Call it with no transaction open.
func (s *server) shownSessions(ctx context.Context, ids []string) (func(id string) bool, error) {
	everyOne := func(string) bool { return true }
	if len(ids) == 0 {
		return everyOne, nil
	}
	viewer, err := s.requestViewer(asof.WithoutCut(ctx))
	if err != nil {
		return nil, err
	}
	if viewerSeesEveryRow(viewer) {
		return everyOne, nil
	}
	seen, err := s.sessionsInList(ctx, ids, viewer)
	if err != nil {
		return nil, fmt.Errorf("read which of the named sessions the caller sees: %w", err)
	}
	return func(id string) bool { return seen[id] }, nil
}

// hideStepSessions empties the session of each step whose agent the caller may not see, the form of a step that no agent
// has started.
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

// hideHandoffSessions leaves out the step session of each handoff whose agent the caller may not see, the form of a
// handoff that an agent wrote of its own step.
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
