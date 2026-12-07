package api

import "github.com/sjawhar/envoy/internal/metrics"

// serverLiveState holds live socket subscriptions, the list views they serve, and their test-hook
// fanout.
type serverLiveState struct {
	// liveSockets is every open GET /ws/live socket, which the test hooks close.
	liveSockets liveSocketSet
	// agentFrameRelayLatency measures how long a session's published output took to reach the
	// Dispatch live socket writer.
	agentFrameRelayLatency *metrics.Histogram
	// liveKinds starts a live socket's subscriptions to the views beside the delivery views, by
	// kind (live_subscriptions.go); a kind it does not hold is refused.
	liveKinds map[string]liveKind
	// listHub keeps the open list views current (live_list_hub.go); every server register mounts
	// has one, and only a server a test builds directly (directServer) has none.
	listHub *listHub
	// brokerReaders reads each credential_requests view's list from the secrets broker, one reader
	// for each login that holds a view on this process (live_list_credentials.go); every server
	// register mounts has them, and a server a test builds directly has none, which tells no
	// decision to any reader (credentialBrokerReaders.decided).
	brokerReaders *credentialBrokerReaders
	// rosterRefresher reads the stored listener answer while a view whose rows it moves stands, and
	// marks the inbox views whose routes it moved (live_list_roster.go); every server register
	// mounts has one, and a server a test builds directly has none.
	rosterRefresher *rosterRefresher
	// listSettings is this process's list view settings, which the list settings test hook sets
	// and resets (PUT and DELETE /api/v1/live/_test/list-settings); its zero is each default.
	listSettings listSettings
	// listMarks are the event stream relay's counters of its read ahead for the list views' marks
	// (relayReadAhead); a server a test builds directly counts nothing.
	listMarks listMarkCounters
	// listMarkLog records actual per-view mark handoffs only under TestHooksEnabled.
	listMarkLog *listMarkLog

	natsExit natsExitWait

	// liveWriterBeforePick is each live socket's beforePick (live_socket.go): nil outside tests,
	// and set by a test before the socket it drives opens.
	liveWriterBeforePick func(socket *liveSocket, takesStream bool)
	// testHooks carries every test hook to every process serving the database
	// (test_hooks_fanout.go); nil without Deps.TestHooksEnabled, and on a server with no Store,
	// which shares nothing with another process and runs a hook on itself.
	testHooks *testHookFanout
}
