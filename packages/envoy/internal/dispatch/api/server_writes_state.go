package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
)

type serverWriteState struct {
	afterIssueLoad                                         func(ctx context.Context, key string)
	afterControllerAdmitted                                func(ctx context.Context)
	inboxStatementBound                                    time.Duration
	claimWalkStatement                                     string
	claimWalkBound                                         time.Duration
	requestKeyLease, requestKeyRenewal, requestKeyRunLimit time.Duration
	receiving                                              receivingBodies
	repeatFoundInFlight                                    func()
	statusChangeAfterStep                                  func(ctx context.Context, step int)
	deleteLeavesSettlement                                 bool
	loneCRCallers                                          auth.CallerLog
}
