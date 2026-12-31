package docs

import "github.com/sjawhar/envoy/internal/metrics"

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
