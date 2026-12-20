package kvwatch

import (
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// A control's planted fault: a second caller of bus.WithCredentialWait outside cmd/listener,
// which TestTheProductionStartWaits180sAndNoOtherCallerWaits must refuse.
var _ = bus.WithCredentialWait(time.Minute, nil, nil)
