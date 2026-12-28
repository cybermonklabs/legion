package api

import (
	"context"
	"fmt"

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
	if viewerSeesEveryRow(viewer) {
		return everyOne, nil
	}
	seen, err := s.sessionsInList(ctx, ids, viewer)
	if err != nil {
		return nil, fmt.Errorf("read which of the named sessions the caller sees: %w", err)
	}
	return func(id string) bool { return seen[id] }, nil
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
