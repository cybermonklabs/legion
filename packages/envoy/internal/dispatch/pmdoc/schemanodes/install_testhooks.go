//go:build testhooks

package schemanodes

import (
	"bytes"
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ResetForTest installs the block schema the store holds now (InstallFromStore) and returns once
// it has, so the test reset hook, which restored the migrated schema in its transaction, answers
// only once this process serves it: Run reinstalls only on the schema's notification, which could
// come after the hook has answered. An install that moved the schema this process serves runs
// OnSwitch, as Run's reload does, here on the hook's goroutine; when Run's reload of the same
// notification installs it first, that reload runs OnSwitch and this does not. A read that fails,
// or a value the install refuses, is the error, and the process keeps the schema it has.
func (i *Installer) ResetForTest(ctx context.Context) error {
	before := pmdoc.SchemaJSON()
	if err := InstallFromStore(ctx, i.Store); err != nil {
		return err
	}
	if i.OnSwitch != nil && !bytes.Equal(pmdoc.SchemaJSON(), before) {
		i.OnSwitch()
	}
	return nil
}
