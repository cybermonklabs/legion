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
	afterControllerAdmitted                                func(ctx context.Context)
	beforeGoingMembershipRecheck                           func(ctx context.Context, login string)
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
	slowWriteRuns                                          sync.Map
	conflictHook                                           *writeConflictHook
	writeAttemptsRetried                                   *metrics.Counter
	writeConflicts                                         *metrics.Counter
	writeAttemptDelay                                      func() time.Duration
	newIssueOverride                                       atomic.Pointer[newIssueSettings]
	loneCRCallers                                          auth.CallerLog
}
