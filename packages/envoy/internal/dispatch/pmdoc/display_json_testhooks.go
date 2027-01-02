//go:build testhooks

package pmdoc

import (
	"sync/atomic"
	"unsafe"
)

var displayTreeBuilds atomic.Uint64

var displayNodes atomic.Uint64

func countDisplayTreeBuild() { displayTreeBuilds.Add(1) }

func countDisplayNode() { displayNodes.Add(1) }

func DisplayTreeBuilds() uint64 { return displayTreeBuilds.Load() }

func DisplayTreeLongestKept() int {
	return int(displayCacheBound()) - int(unsafe.Sizeof(displayCacheKey{})) - displayCacheEntryBytes
}
