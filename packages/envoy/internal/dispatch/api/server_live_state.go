package api

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type serverLiveState struct {
	liveSockets         liveSocketSet
	upgradedLiveSockets atomic.Int64
	socketAccess        store.AccessChanges
	liveKinds           map[string]liveKind
	githubHeadNotices   *githubHeadNotices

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
