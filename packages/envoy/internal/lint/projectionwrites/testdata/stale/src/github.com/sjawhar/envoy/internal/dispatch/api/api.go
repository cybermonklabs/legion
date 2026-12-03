// Package api holds the two callers CoveredAbove names: one that no longer writes the store, and
// one that no longer reaches its writer.
package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type server struct{}

func (s *server) answerCommentDelivery() {
	refs.QueueStamp(1)
	_ = graphstore.Write
}

func (s *server) otherDelivery() {
	graphstore.Write()
}

// Serve serves.
func Serve() {
	(&server{}).answerCommentDelivery()
	(&server{}).otherDelivery()
}
