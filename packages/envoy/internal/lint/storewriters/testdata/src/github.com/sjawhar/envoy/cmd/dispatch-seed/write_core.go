package main

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// writeIssues states the seeded issues' nodes.
func writeIssues(batch any) error { return graphstore.QueueNodes(batch) } // allowed: a listed site
