package api

import "github.com/sjawhar/envoy/internal/metrics"

// serverLiveState holds live socket subscriptions and the test hooks' state on this server.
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
	// hooks is the test hooks' state on this server (serverHooks): their fan-out to every process
	// serving the database, the slow-write hook's armed delays and its records, and what the
	// new-issue hook last set. The production build's serverHooks is empty.
	hooks serverHooks
}
