package senderbudget

import "context"

// SetBeforeWrite makes b call hook after each read that a write is conditional on and before that
// write, with the last sequence the write names.
func SetBeforeWrite(b *Budget, hook func(ctx context.Context, last uint64)) {
	b.beforeWrite = hook
}
