package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// checksTestOptions holds the checks module's part of testServerOptions.
type checksTestOptions struct {
	// ciStamps is the reader of the listener's CI record bucket the CI verification read is given
	// (Deps.CIStamps); nil is a Dispatch with no NATS, whose CI verification read fails.
	ciStamps CIStamps
	// processLiveWindow is the live window the CI reconcile passes routes judge a pass's process
	// by (server.processLiveWindow); zero keeps production's processes.LiveWindow. A case that
	// reads a pass as running passes pastTheRun, so a heartbeat it wrote at its start still counts
	// as live however long a loaded machine takes to reach the read; production's fifteen seconds
	// would read a slow run's process as gone.
	processLiveWindow time.Duration
	// ciRecords is Deps.CIRecords, the listener's CI record the check states settler reads; nil
	// is the process with no NATS. checkStatesCurrentHeadExpiry is
	// Deps.CheckStatesCurrentHeadExpiry: the process runs no CI reconcile pass.
	ciRecords                    delivery.CIRecords
	checkStatesCurrentHeadExpiry bool
}

func checksTestInput(options checksTestOptions, input *DepsInput) {
	input.CIStamps = options.ciStamps
	input.CIRecords = options.ciRecords
	input.CheckStatesCurrentHeadExpiry = options.checkStatesCurrentHeadExpiry
}

func checksTestServed(options checksTestOptions, served *server) {
	served.processLiveWindow = options.processLiveWindow
}
