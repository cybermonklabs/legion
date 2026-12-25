// Package api holds the caller that covers refs' queueStamp, and brings store, which no function of
// the server calls, into the server's closure.
package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	_ "github.com/sjawhar/envoy/internal/dispatch/store"
)

type server struct{}

// answerCommentDelivery writes the store and reaches refs' queueStamp.
func (s *server) answerCommentDelivery() {
	graphstore.Write()
	refs.QueueStamp(1)
}

// Serve serves.
func Serve() { (&server{}).answerCommentDelivery() }
