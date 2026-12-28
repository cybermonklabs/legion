// Package asks follows and settles asks, each write through the store's writers.
package asks

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// Follow records a following session's node.
func Follow(batch any) error { return graphstore.QueueNodes(batch) } // allowed: a listed site

// queueFollow queues a follow.
func queueFollow(batch any) error { return graphstore.QueueNodes(batch) } // allowed: a listed site

// Queue queues a follow's cause.
func Queue(batch any) error { return graphstore.QueueCaused(batch) } // allowed: a listed site

// CatchUpFollower states a follow another build recorded.
func CatchUpFollower(batch any) error { return graphstore.Write(batch) } // allowed: a listed site
