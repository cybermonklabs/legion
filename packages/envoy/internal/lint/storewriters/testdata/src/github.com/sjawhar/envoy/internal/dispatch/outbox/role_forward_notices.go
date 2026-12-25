package outbox

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// settleKeptForward states the session a kept copy's forward reached.
func settleKeptForward(batch any) error {
	return graphstore.QueueSessionRecorded(batch) // allowed: a listed site
}
