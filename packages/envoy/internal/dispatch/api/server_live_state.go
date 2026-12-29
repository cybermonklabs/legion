package api

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverLiveState struct {
	liveSockets            liveSocketSet
	socketAccess           store.AccessChanges
	socketOpenness         socketOpenness
	agentFrameRelayLatency *metrics.Histogram
	liveKinds              map[string]liveKind

	natsExit natsExitWait

	liveWriterBeforePick      func(socket *liveSocket, takesStream bool)
	brokerTokenCheck          func(*http.Request) error
	socketCheckBound          time.Duration
	heartbeatChecks           atomic.Int64
	liveChecksAwaitingUpgrade atomic.Int64
	roomReadsStarted          atomic.Int64
	roomReadsAnswered         atomic.Int64
	testHooks                 *testHookFanout
}
