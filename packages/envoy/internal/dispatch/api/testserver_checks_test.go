package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type checksTestOptions struct {
	ciStamps          CIStamps
	processLiveWindow time.Duration
	ciRecord          *ciRecordRig
	ciEvidence        cievents.Reader
	dispatchChecks    cievents.DispatchChecks
}

func checksTestCIRecord(options checksTestOptions, database *store.Store) {
	if options.ciRecord != nil {
		options.ciRecord.attach(database.Pool)
	}
}

func checksTestInput(options checksTestOptions) ChecksDepsInput {
	return ChecksDepsInput{
		CIStamps:       options.ciStamps,
		CIEvidence:     options.ciEvidence,
		DispatchChecks: options.dispatchChecks,
	}
}

func checksTestServed(options checksTestOptions, served *server) {
	served.processLiveWindow = options.processLiveWindow
}
