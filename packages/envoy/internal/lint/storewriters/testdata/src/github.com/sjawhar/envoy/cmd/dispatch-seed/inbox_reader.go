package main

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// writeReaderConversations states the inbox reader's direct posts' nodes.
func writeReaderConversations(batch any) error { return graphstore.Write(batch) } // allowed: a listed site
