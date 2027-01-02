//go:build !testhooks

package pmdoc

func SetBlockIDGenerator(mint func() string) {
	blockIDGenerator.Lock()
	defer blockIDGenerator.Unlock()
	if mint == nil {
		blockIDGenerator.mint = newBlockID
		return
	}
	blockIDGenerator.mint = mint
}

// The build without testhooks counts no display work, so a check that some work was done asks this first.
const displayWorkCounted = false

func displayWorkSoFar() displayWork { return displayWork{} }

func countedOwnWork() (parsed, rendered, updated, scanned uint64) {
	panic("pmdoc counts its work only in a build with -tags testhooks")
}
