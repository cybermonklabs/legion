package graphstore

// QueueAuthored states who wrote a node.
func QueueAuthored(batch any) error {
	return queueArms(batch) // allowed: it calls no writer, so it needs no entry
}

// QueueReached no longer runs a writer.
func QueueReached(batch any) error { // want `^storewriters: the register StoreWriteCallSites lists graphstore/people\.go#QueueReached, and no file of the module holds a call of a store writer there any more: take it off the list, since the proofs of the writers rest on it naming the ones there are$`
	return nil
}

// QueueSessionRecorded states the session a delivery reached.
func QueueSessionRecorded(batch any) error {
	return queueArms(batch) // allowed: it calls no writer, so it needs no entry
}

func queueArms(batch any) error { return nil }
