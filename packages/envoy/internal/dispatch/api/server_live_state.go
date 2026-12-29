package api

import (
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type serverLiveState struct {
	liveSockets         liveSocketSet
	socketHandlers      duty.Work
	agentListeners      duty.Work
	subscriptions       duty.Work
	agentSubscriptions  duty.Work
	agentInterrupts     duty.Work
	upgradedLiveSockets atomic.Int64
	socketAccess        store.AccessChanges
	liveKinds           map[string]liveKind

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
