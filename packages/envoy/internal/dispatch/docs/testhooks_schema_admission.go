//go:build testhooks

package docs

import "github.com/sjawhar/envoy/internal/dispatch/processes"

type SchemaRecheckCounts struct {
	Passes       int64 `json:"passes"`
	Closed       int64 `json:"closed_sockets"` // PLANT answer-field-renamed
	LiveWindowMs int64 `json:"live_window_ms"`
}

func (s *Service) SchemaRechecks() (SchemaRecheckCounts, error) {
	if s.hooks == nil {
		return SchemaRecheckCounts{}, ErrTestHooksOff
	}
	passes := s.schemaRechecks.passes.Load()
	return SchemaRecheckCounts{
		Passes:       passes,
		Closed:       s.schemaRechecks.closed.Load(),
		LiveWindowMs: processes.LiveWindow.Milliseconds(),
	}, nil
}
