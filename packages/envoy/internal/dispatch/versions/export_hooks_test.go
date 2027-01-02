//go:build testhooks

package versions

import "testing"

// SetBeforeWriteForTest sets the hook Pass runs after a document's deltas are computed and before
// its transaction opens, and puts back the hook before it when t ends. A test that sets it does not
// call t.Parallel.
func SetBeforeWriteForTest(t testing.TB, hook func(artifactID string)) {
	before := beforeWriteForTest
	beforeWriteForTest = hook
	t.Cleanup(func() { beforeWriteForTest = before })
}

// SetBeforeFoldForTest sets the hook Fold runs after it cut a section and before the transaction that writes it, and puts
// back the hook before it when t ends. A test that sets it does not call t.Parallel.
func SetBeforeFoldForTest(t testing.TB, hook func(artifactID string, section int)) {
	before := beforeFoldForTest
	beforeFoldForTest = hook
	t.Cleanup(func() { beforeFoldForTest = before })
}
