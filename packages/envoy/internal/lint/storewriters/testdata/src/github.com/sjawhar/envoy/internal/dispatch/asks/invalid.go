package asks

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// PlanInvalidReasons states the readability of each ask whose block a settlement read.
func PlanInvalidReasons(batch any) error { return graphstore.QueueWrite(batch) } // allowed: a listed site
