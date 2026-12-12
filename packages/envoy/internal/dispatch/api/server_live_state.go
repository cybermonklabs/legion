package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/clock"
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
	// documentViews is every document view's watch on this process, one per watched document
	// (live_document.go).
	documentViews *documentViewHub
	// documentViewClock is what each document view's watch waits its reread on
	// (documentViewReread), and nothing else: a watch arms its reread on it while it has a
	// subscription and disarms it when its last subscription ends. Nil is clock.Real(), as every
	// server the deployment builds leaves it. Only a test sets another, before the socket it drives
	// opens: a fake it moves to the reread a watch armed, so a row reads the reread's frame at that
	// deadline rather than racing five seconds of wall clock, and leaves unmoved where a reread
	// between its steps would read what the row means the watch not to have read yet.
	documentViewClock clock.Clock
	// beforeDocumentViewRead runs at the head of each read a document view's watch makes, its
	// first read and each reread among them, on the watch's goroutine, with the document's id; its
	// error stands in for the read failing. A watch makes one read at a time. Nil, which every
	// server the deployment builds leaves it, runs nothing. Only a test sets it, before the socket
	// it drives opens: it is how a case counts a watch's reads, holds one, or fails one.
	beforeDocumentViewRead func(ctx context.Context, artifactID string) error

	natsExit natsExitWait

	// liveWriterBeforePick is each live socket's beforePick (live_socket.go): nil outside tests,
	// and set by a test before the socket it drives opens.
	liveWriterBeforePick func(socket *liveSocket, takesStream bool)
	// testHooks carries every test hook to every process serving the database
	// (test_hooks_fanout.go); nil without Deps.TestHooksEnabled, and on a server with no Store,
	// which shares nothing with another process and runs a hook on itself.
	testHooks *testHookFanout
}
