//go:build testhooks

package docs

import "sync/atomic"

var transactionSchemaCheckHook atomic.Pointer[func()]

func beforeTransactionSchemaCheck() {
	if hook := transactionSchemaCheckHook.Load(); hook != nil {
		(*hook)()
	}
}

// OnTransactionSchemaCheckForTest sets a hook after a transaction's judgments and batches,
// immediately before the schema check at Commit. nil clears it.
func OnTransactionSchemaCheckForTest(hook func()) {
	if hook == nil {
		transactionSchemaCheckHook.Store(nil)
		return
	}
	transactionSchemaCheckHook.Store(&hook)
}
