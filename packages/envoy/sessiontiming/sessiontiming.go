package sessiontiming

import (
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	Heartbeat      = contracts.SessionHeartbeat
	LiveWindow     = contracts.SessionLiveWindow
	ClaimStale     = contracts.SessionClaimStale
	CallTimeout    = contracts.ListenerCallTimeout
	CallRetryDelay = contracts.ListenerCallRetryDelay
	CallAttempts   = contracts.ListenerCallAttempts
)

// KnownSessionRetention is how long Envoy keeps the registration of a stopped session.
const KnownSessionRetention = 30 * 24 * time.Hour
