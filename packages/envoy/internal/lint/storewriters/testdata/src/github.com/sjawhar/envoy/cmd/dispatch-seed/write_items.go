package main

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// writeAsks states the seeded asks' nodes.
func writeAsks(batch any) error { return graphstore.QueueNodes(batch) } // allowed: a listed site

// writeComments states the seeded comments.
func writeComments(batch any) error { return graphstore.QueueWrite(batch) } // allowed: a listed site

// writeFollowerNodes states the seeded followers' nodes.
func writeFollowerNodes(batch any) error { return graphstore.QueueNodes(batch) } // allowed: a listed site

// writeMessages states the seeded messages' nodes.
func writeMessages(batch any) error { return graphstore.QueueNodes(batch) } // allowed: a listed site
