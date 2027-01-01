package docs

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const (
	scopePassesCounter  = "envoy_dispatch_question_scope_passes_total"
	scopeSourcesCounter = "envoy_dispatch_question_scope_sources_indexed_total"
	scopeUnchanged      = "unchanged"
	scopeChanged        = "changed"
	scopeWhole          = "whole"
)

type scopeMetrics struct {
	passes, sources *metrics.FixedCounter
}

func (m *scopeMetrics) register(registry *metrics.Registry) {
	if registry == nil {
		return
	}
	m.passes = registry.NewFixedCounter(scopePassesCounter,
		"Documents whose comments, asks and messages the worker looked at after a new version or a new question, by what that needed: unchanged (the questions stayed, so nothing was read), changed (those that name a changed question were indexed) and whole (each one that names any question was)",
		metrics.Label{Name: "outcome", Values: []string{scopeUnchanged, scopeChanged, scopeWhole}})
	m.sources = registry.NewFixedCounter(scopeSourcesCounter,
		"Comments, asks and messages that the worker indexed again because the questions of their document changed")
}

func (s *Service) settleScope(ctx context.Context, source refs.Owed) (bool, error) {
	change, err := refs.ReadScopeChange(ctx, s.store.Pool, source.ID)
	if err != nil {
		return false, err
	}
	outcome := scopeUnchanged
	if !change.Empty() {
		outcome = scopeChanged
		if change.WholeBecause != "" {
			outcome = scopeWhole
			s.log().Info("dispatch: block index reads a document's whole scope", "artifact", source.ID, "why", change.WholeBecause)
		}
		overtaken, err := s.reindexScope(ctx, source.ID, change)
		if err != nil || overtaken {
			return false, err
		}
	}
	if err := change.Keep(ctx, s.store.Pool); err != nil {
		return false, err
	}
	s.scopes.passes.Inc(outcome)
	return refs.SettleOwed(ctx, s.store.Pool, source)
}

func (s *Service) reindexScope(ctx context.Context, doc string, change refs.ScopeChange) (overtaken bool, err error) {
	sources, err := refs.ScopeSources(ctx, s.store.Pool, doc)
	if err != nil {
		return false, err
	}
	for _, source := range sources {
		if source.Kind != "artifact" {
			indexed, err := s.reindexScopeSource(ctx, source.Kind, source.ID, change)
			switch {
			case errors.Is(err, errIndexSchemaOvertaken):
				overtaken = true
			case err != nil:
				return false, err
			case indexed:
				s.scopes.sources.Inc()
			}
			continue
		}
		reached, err := change.Reaches(ctx, s.store.Pool, source.Kind, source.ID, s.origins)
		if err != nil {
			return false, err
		}
		if !reached {
			continue
		}
		if err := oweDocumentIndex(ctx, s.store.Pool, source.ID, s.markingRule); err != nil {
			return false, err
		}
	}
	return overtaken, nil
}
