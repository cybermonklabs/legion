package graphstore

// QueueAuthored states who wrote a node through the statement that the writers share.
func QueueAuthored(batch any) error {
	return appendArms(batch) // allowed: no writer of WriteFunctions
}

// QueueReached no longer runs a writer.
func QueueReached(batch any) error { // want `^storewriters: the register StoreWriteCallSites lists graphstore/people\.go#QueueReached, and no file of the module holds a call of a store writer there any more: take it off the list, since the proofs of the writers rest on it naming the ones there are$`
	return nil
}

// QueueSessionRecorded states the session a delivery reached.
func QueueSessionRecorded(batch any) error {
	return appendArms(batch) // allowed: no writer of WriteFunctions
}

func appendArms(any) error { return nil }
