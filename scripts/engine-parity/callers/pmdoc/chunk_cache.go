//go:build engineparity

package pmdoc

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

// EngineParityReleaseChunkCaches drops the trees and verdicts this process keeps of the texts it
// read, so a long-lived dump answers each chunk with nothing kept of an earlier one, while the
// engine and its instances stay. It answers the bytes those caches held before the drop.
func EngineParityReleaseChunkCaches() int64 {
	held := displayCache.Held() + displayExactCache.Held()
	displayCache = bytelru.New[displayCacheKey, json.RawMessage](DisplayCacheBytes)
	displayExactCache = bytelru.New[[32]byte, []byte](displayExactCacheBytes)
	return held
}
