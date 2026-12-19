package api

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/metrics"
)

// serverLiveState holds live socket subscriptions and their test-hook fanout.
type serverLiveState struct {
	// liveSockets is every open GET /ws/live socket, which the test hooks close.
	liveSockets liveSocketSet
	// upgradedLiveSockets counts the GET /ws/live sockets from their upgrade to their close, those
	// liveSockets refuses (a retired build's, one opened during the shutdown's wait) included while
	// they wait for the page's close reply: envoy_dispatch_sockets{kind="live"}.
	upgradedLiveSockets atomic.Int64
	// agentFrameRelayLatency measures how long a session's published output took to reach the
	// Dispatch live socket writer.
	agentFrameRelayLatency *metrics.Histogram
	// liveKinds starts a live socket's subscriptions to the views beside the delivery views, by
	// kind (live_subscriptions.go); a kind it does not hold is refused.
	liveKinds map[string]liveKind

	natsExit natsExitWait

	// liveWriterBeforePick is each live socket's beforePick (live_socket.go): nil outside tests,
	// and set by a test before the socket it drives opens.
	liveWriterBeforePick func(socket *liveSocket, takesStream bool)
	// testHooks carries every test hook to every process serving the database
	// (test_hooks_fanout.go); nil without Deps.TestHooksEnabled, and on a server with no Store,
	// which shares nothing with another process and runs a hook on itself.
	testHooks *testHookFanout
}
