//go:build !testhooks

package outbox

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type outboxHooks struct{}

func (outboxHooks) runAfterRetryArmed(time.Duration) {}

func (outboxHooks) runAfterIntentPassArmed(intentPassDue) {}

func (outboxHooks) runAfterListening() {}

func (outboxHooks) runBeforeServeWait() {}

func (outboxHooks) runBeforeStandbyWait() {}

type depsHooks struct{}

func (depsHooks) endSendsWithin(limit time.Duration) time.Duration { return limit }

func (depsHooks) runAfterStoodBy() {}

func (depsHooks) runAfterHoldRead() {}

func (depsHooks) runAfterHoldLocked() {}

func (depsHooks) armAfterIntentSend(*model.Fence, model.DeliveryIntent) {}

func (depsHooks) armAfterIntentHandOn(*model.Fence, model.DeliveryIntent) {}

func (depsHooks) runAfterIntentSettle(bool, model.DeliveryIntent) {}

type laneHooks struct{}

func (laneHooks) tookGateBeforeWait(*sync.Mutex) bool { return false }
