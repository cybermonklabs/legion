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
	agentFrameRelayLatency *metrics.Histogram
	liveKinds              map[string]liveKind

	natsExit natsExitWait

	liveWriterBeforePick func(socket *liveSocket, takesStream bool)
	brokerTokenCheck     func(*http.Request) error
	socketCheckBound     time.Duration
	heartbeatChecks      atomic.Int64
	// liveChecksAwaitingUpgrade counts the live sockets whose checks have begun to wait for their
	// upgrade's resolution of its caller (whileCallerResolves). Only a test reads it: a socket arms
	// no check while it waits there, so no armed check shows that the wait has begun.
	liveChecksAwaitingUpgrade atomic.Int64
	roomReadsStarted          atomic.Int64
	roomReadsAnswered         atomic.Int64
	testHooks                 *testHookFanout
}
