//go:build drawn40

package pmdoc

import "testing"

// The drawn test with the capped draws at full size: up to four count tables and count lists of up
// to three rows or items each, about 40 blocks, whose places read more caps and more coupled
// blocks than the shrunk draws CI runs. A native builds Job runs it at each head before a
// handoff: go test -tags drawn40 -run '^TestTheUploadAlignmentHoldsItsInvariantsOnFortyBlockCappedDraws$'.
func TestTheUploadAlignmentHoldsItsInvariantsOnFortyBlockCappedDraws(t *testing.T) {
	t.Parallel()
	alignGenDraws(t, alignGenCapped{places: 4, rows: 3})
}
