//go:build odatrace

package store

import "context"

// RecordNonce is recordNonce for row C2 of the LoadLastSeq fault cases
// (lastseqfault_nonce_test.go), which run in the external test package beside the harness. A
// case names its subject before its writers run, and a copy store reaches recordNonce only under
// a copy id derived from a source the case's servers have not stored yet.
func (o *Owner) RecordNonce(ctx context.Context, id, nonce string, source uint64) (string, error) {
	return o.recordNonce(ctx, id, nonce, source)
}
