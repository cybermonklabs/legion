// Package api holds the caller that covers refs' queueStamp.
package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

type server struct{}

// answerCommentDelivery writes the store and reaches refs' queueStamp.
func (s *server) answerCommentDelivery() {
	graphstore.Write()
	refs.QueueStamp(1)
}

// Serve serves.
func Serve() { (&server{}).answerCommentDelivery() }
