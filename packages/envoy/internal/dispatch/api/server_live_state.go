package api

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

type serverLiveState struct {
	liveSockets            liveSocketSet
	agentListeners         duty.Work
	subscriptions          duty.Work
	agentInterrupts        duty.Work
	socketAccess           store.AccessChanges
	agentFrameRelayLatency *metrics.Histogram
	liveKinds              map[string]liveKind

	consumersOnce   sync.Once
	natsExit        natsExitWait
	queuedPublishes duty.Work

	liveWriterBeforePick      func(socket *liveSocket, takesStream bool)
	brokerTokenCheck          func(*http.Request) error
	socketCheckBound          time.Duration
	heartbeatChecks           atomic.Int64
	liveChecksAwaitingUpgrade atomic.Int64
	roomReadsStarted          atomic.Int64
	roomReadsAnswered         atomic.Int64
	testHooks                 *testHookFanout
}
