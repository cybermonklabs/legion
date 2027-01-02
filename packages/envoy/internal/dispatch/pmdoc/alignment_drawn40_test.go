//go:build drawn40 && testhooks

package pmdoc

import "testing"

func TestTheUploadAlignmentHoldsItsInvariantsOnFortyBlockCappedDraws(t *testing.T) {
	t.Parallel()
	alignGenDraws(t, alignGenCapped{places: 4, rows: 3})
}
