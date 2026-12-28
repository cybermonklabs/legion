package api

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverWriteState struct {
	afterIssueLoad                                         func(ctx context.Context, key string)
	closeConfirming                                        func(ctx context.Context, key string) (done func())
	closePreRunBound                                       int
	afterControllerAdmitted                                func(ctx context.Context)
	unguardedReplacements                                  *metrics.Counter
	documentRepairs                                        *metrics.Counter
	unguardedFileReplacements                              *metrics.Counter
	inboxStatementBound                                    time.Duration
	claimWalkStatement                                     string
	claimWalkBound                                         time.Duration
	requestKeyLease, requestKeyRenewal, requestKeyRunLimit time.Duration
	receiving                                              receivingBodies
	repeatFoundInFlight                                    func()
	statusChangeAfterStep                                  func(ctx context.Context, step int)
	deleteLeavesSettlement                                 bool
	slowWrites                                             sync.Map
	slowWritesArming                                       sync.Mutex
	newIssueOverride                                       atomic.Pointer[newIssueSettings]
	loneCRCallers                                          auth.CallerLog
}
