package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

type checksTestOptions struct {
	ciStamps                     CIStamps
	processLiveWindow            time.Duration
	ciRecords                    delivery.CIRecords
	checkStatesCurrentHeadExpiry bool
	ciRecord                     *ciRecordRig
	ciEvidence                   cievents.Reader
	dispatchChecks               cievents.DispatchChecks
	stagedCI                     bool
}

func checksTestInput(options checksTestOptions) ChecksDepsInput {
	return ChecksDepsInput{
		CIStamps:                     options.ciStamps,
		CIEvidence:                   options.ciEvidence,
		StagedCI:                     options.stagedCI,
		CIRecords:                    options.ciRecords,
		CheckStatesCurrentHeadExpiry: options.checkStatesCurrentHeadExpiry,
		DispatchChecks:               options.dispatchChecks,
	}
}

func checksTestServed(options checksTestOptions, served *server) {
	served.processLiveWindow = options.processLiveWindow
}
