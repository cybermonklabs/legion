package asks

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"

// Settled is a change of an ask's answer state.
type Settled struct{}

// Queue states the answer on the ask's node.
func (Settled) Queue(batch any) error { return graphstore.QueueWrite(batch) } // allowed: a listed site, a method by its own name
