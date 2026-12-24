package api

import "github.com/sjawhar/envoy/internal/dispatch/duty"

// serverReadWorkersState holds the state of goReadWorker, which several modules' read stages run
// through.
type serverReadWorkersState struct {
	readWorkers *duty.Work
}
