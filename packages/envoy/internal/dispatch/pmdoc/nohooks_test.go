//go:build !testhooks

package pmdoc

import "unsafe"

func SetBlockIDGenerator(mint func() string) {
	blockIDGenerator.Lock()
	defer blockIDGenerator.Unlock()
	if mint == nil {
		blockIDGenerator.mint = newBlockID
		return
	}
	blockIDGenerator.mint = mint
}

func DisplayTreeLongestKept() int {
	return int(displayCacheBound()) - int(unsafe.Sizeof(displayCacheKey{})) - displayCacheEntryBytes
}

func countedOwnWork() (parsed, rendered, updated, scanned uint64) { return 0, 0, 0, 0 }

func (e Element) Versions() (BlockElementVersions, bool) {
	versions, declared := active.Load().versions[e]
	return versions, declared
}
