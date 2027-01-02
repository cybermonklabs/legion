package routes

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
)

const (
	MaxRetainedAssetSize      int64 = 8 << 20
	retainedAssetFetchTimeout       = 3 * time.Second
	retainedAssetRoomTimeout        = 1400 * time.Millisecond
	maxRetainedBytesHeld      int64 = 64 << 20
	maxCachedAssetBytes       int64 = 64 << 20
)

var ErrAssetNotFound = errors.New("retained asset not found")

type AssetStore interface {
	GetAsset(ctx context.Context, keys []string) (key string, content []byte, err error)
}

type assetCache struct {
	*bytelru.Cache[assetCacheKey, []byte]
	reads connwait.Group
}

type assetCacheKey struct {
	keys, answered string
}

func newAssetCache(limit int64) *assetCache {
	return &assetCache{Cache: bytelru.New[assetCacheKey, []byte](limit)}
}

func (c *assetCache) lookup(list string, keys []string) (answered string, asset []byte, ok bool) {
	for _, key := range keys {
		if asset, ok := c.Get(assetCacheKey{keys: list, answered: key}); ok {
			return key, asset, true
		}
	}
	return "", nil, false
}
