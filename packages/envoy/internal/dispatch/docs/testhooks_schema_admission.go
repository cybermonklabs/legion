package docs

// SchemaRecheckCounts is what this process's schema-admission re-check (RunSchemaAdmission) did
// since it started: Passes, the passes that read the live fleet and the creation hold and closed
// each document socket the fleet no longer admits or whose word on creation changed; Closed, the
// sockets those passes closed, each still closing when its pass is counted; Skipped, the ticks the
// re-check let go by while a test held it (HoldSchemaRecheck); and LiveWindowMs, the live window of
// the registry in milliseconds (processes.LiveWindow), the ticker's period (schemaRecheckPeriod),
// which DISPATCH_TEST_PROCESS_HEARTBEAT shortens.
type SchemaRecheckCounts struct {
	Passes       int64 `json:"passes"`
	Closed       int64 `json:"closed"`
	Skipped      int64 `json:"skipped"`
	LiveWindowMs int64 `json:"live_window_ms"`
}

// SchemaRechecks answers the re-check's counts (SchemaRecheckCounts). The re-check runs on its own
// ticker and reports nowhere else, so a test that needs a pass to have run after some moment reads
// Passes, then waits until it has risen, rather than waiting out a window it cannot see end; one
// that holds the re-check waits for Skipped to rise.
func (s *Service) SchemaRechecks() (SchemaRecheckCounts, error) {
	if s.hooks == nil {
		return SchemaRecheckCounts{}, ErrTestHooksOff
	}
	passes := s.schemaRechecks.passes.Load()
	return SchemaRecheckCounts{
		Passes:       passes,
		Closed:       s.schemaRechecks.closed.Load(),
		Skipped:      s.schemaRechecks.skipped.Load(),
		LiveWindowMs: s.schemaRecheckPeriod().Milliseconds(),
	}, nil
}

// HoldSchemaRecheck stops this process's re-check from running a pass, from its next tick until
// ReleaseSchemaRecheck: a held tick reads nothing and closes no socket, and is counted as skipped.
// A row that holds one process's re-check judges what a page that process admitted does in a
// window no pass can end. It answers the counts as the hold leaves them.
func (s *Service) HoldSchemaRecheck() (SchemaRecheckCounts, error) {
	if s.hooks == nil {
		return SchemaRecheckCounts{}, ErrTestHooksOff
	}
	s.schemaRechecks.held.Store(true)
	return s.SchemaRechecks()
}

// ReleaseSchemaRecheck lets this process's re-check run its passes again from its next tick, and
// answers the counts as the release leaves them.
func (s *Service) ReleaseSchemaRecheck() (SchemaRecheckCounts, error) {
	if s.hooks == nil {
		return SchemaRecheckCounts{}, ErrTestHooksOff
	}
	s.schemaRechecks.held.Store(false)
	return s.SchemaRechecks()
}
