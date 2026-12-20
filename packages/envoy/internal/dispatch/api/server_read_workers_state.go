package api

import "github.com/sjawhar/envoy/internal/dispatch/duty"

// serverReadWorkersState holds the state of goReadWorker, which several modules' read stages run
// through.
type serverReadWorkersState struct {
	// readWorkers is an optional test barrier for read stages that can outlive their request.
	// A nil barrier leaves their scheduling and the production path unchanged.
	readWorkers *duty.Work
}
