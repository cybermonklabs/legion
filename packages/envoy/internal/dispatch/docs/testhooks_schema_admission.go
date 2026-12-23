package docs

import "github.com/sjawhar/envoy/internal/dispatch/processes"

// SchemaRecheckCounts is what this process's schema-admission re-check (RunSchemaAdmission) did
// since it started: Passes, the passes that read the live fleet and closed each writable document
// socket it no longer admits; Closed, the sockets those passes closed, each still closing when its
// pass is counted; and LiveWindowMs, the live window of the registry in milliseconds
// (processes.LiveWindow), the ticker's period, which DISPATCH_TEST_PROCESS_HEARTBEAT shortens.
type SchemaRecheckCounts struct {
	Passes       int64 `json:"passes"`
	Closed       int64 `json:"closed"`
	LiveWindowMs int64 `json:"live_window_ms"`
}

// SchemaRechecks answers the re-check's counts (SchemaRecheckCounts). The re-check runs on its own
// ticker and reports nowhere else, so a test that needs a pass to have run after some moment reads
// Passes, then waits until it has risen, rather than waiting out a window it cannot see end.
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
