package outbox

import "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// recordFallbackCopies records the copies a fallback pass published.
func recordFallbackCopies(batch any) error { return graphstore.Write(batch) } // allowed: a listed site
