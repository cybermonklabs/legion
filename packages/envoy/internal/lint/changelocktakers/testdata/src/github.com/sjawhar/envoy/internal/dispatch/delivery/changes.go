// Package delivery takes the change log's lock in the functions the census names.
package delivery

import "github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"

// Batch is a batch of statements sent in one round trip.
type Batch struct {
	statements []string
}

// queueLockChanges queues the change log's lock, the registry's take, into batch.
func queueLockChanges(batch *Batch) { // allowed: a taker the census names
	batch.statements = append(batch.statements, advisorystore.LockDeliveryChangeLog().SQL())
}

// packageTaker is a value outside every function's body, which the rule does not read.
var packageTaker = queueLockChanges // allowed: a name outside a function's body takes no lock in a function
