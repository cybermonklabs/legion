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

func countedOwnWork() (parsed, rendered, updated, scanned uint64) {
	panic("pmdoc counts its work only in a build with -tags testhooks")
}
