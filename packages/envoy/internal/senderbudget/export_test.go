package senderbudget

import "context"

// SetBeforeWrite makes b call hook before each conditional write of a record, after the read the
// write is conditional on, with the record's sender and the last sequence the write names
// (Budget.beforeWrite). A test sets it before it reserves or settles on b.
func SetBeforeWrite(b *Budget, hook func(ctx context.Context, sender string, last uint64)) {
	b.beforeWrite = hook
}

// LastBySubject is the leader read the budget makes of a key (lastBySubject), for a test that reads
// a record as the budget reads it.
var LastBySubject = lastBySubject
