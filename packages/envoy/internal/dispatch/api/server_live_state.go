package api

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// serverLiveState holds live socket subscriptions and their test-hook fanout.
type serverLiveState struct {
	// liveSockets is every open GET /ws/live socket, which the test hooks close.
	liveSockets liveSocketSet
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
	// brokerTokenCheck is the one check both sockets ask at each of their checks of the
	// broker-issued token their upgrade presented (callerStillResolves,
	// documentSocketStillResolves), so a check added to it holds on both: brokerTokenStillLive,
	// which register sets. It is read at each check, so a test that sets it on the server register
	// returns, before that server takes a request, reaches both mounts; a package variable would
	// reach the parallel tests beside it.
	brokerTokenCheck func(*http.Request) error
	// socketCheckBound is how long a socket's check, and a document socket's project read, may go
	// unanswered before the socket closes for a reopen (startBoundedCheck); zero is
	// defaultSocketCheckBound, and a test sets its own, as it sets brokerTokenCheck.
	socketCheckBound time.Duration
	// heartbeatChecks counts the checks of a socket's caller that have finished
	// (whileCallerResolves), whichever way each went. Only a test reads it: a socket arms its next
	// check before it checks its caller, so an armed check does not show that the one before has
	// returned.
	heartbeatChecks atomic.Int64
	// liveChecksAwaitingUpgrade counts the live sockets whose checks have begun to wait for their
	// upgrade's resolution of its caller (whileCallerResolves, liveUpgradeResolvedKey). Only a
	// test reads it: a socket arms no check while it waits there, so no armed check shows that
	// the wait has begun.
	liveChecksAwaitingUpgrade atomic.Int64
	// roomReadsStarted counts the document sockets' project reads that have started, each on its
	// read timer, which fires before a check at its moment is counted in heartbeatChecks, and
	// roomReadsAnswered those whose answer reached their socket's loop (whileCallerResolves). Only a
	// test reads them: the read runs beside the checks, so a finished check does not show what its
	// read answered.
	roomReadsStarted  atomic.Int64
	roomReadsAnswered atomic.Int64
	// testHooks carries every test hook to every process serving the database
	// (test_hooks_fanout.go); nil without Deps.TestHooksEnabled, and on a server with no Store,
	// which shares nothing with another process and runs a hook on itself.
	testHooks *testHookFanout
}
