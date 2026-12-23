package routes

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
)

const (
	// MaxRetainedAssetSize bounds one dashboard asset: what one request may read from the store,
	// and so the memory one store read holds while it is answered. internal/dispatch/dashboard
	// refuses to publish a build holding a larger file, so the store holds none.
	MaxRetainedAssetSize      int64 = 8 << 20
	retainedAssetFetchTimeout       = 3 * time.Second
	maxRetainedBytesHeld      int64 = 64 << 20
	maxCachedAssetBytes       int64 = 64 << 20
)

// ErrAssetNotFound distinguishes an asset the store does not hold from a store failure.
var ErrAssetNotFound = errors.New("retained asset not found")

// AssetStore holds the hashed assets of every dashboard build a server process has published
// (internal/dispatch/dashboard), this process's own among them, and each build's source maps,
// under source-maps/<file name>. The static handler asks it only for a file under /assets/ that
// this process's build does not hold: a page another process served, of another build, while a
// rolling update or a rollback runs two builds at once. It never asks it for a map, which the API
// alone reads (GET /api/v2/source-maps/{file}, through apiAssets).
type AssetStore interface {
	GetAsset(ctx context.Context, keys []string) (key string, content []byte, err error)
}

type assetCache struct {
	*bytelru.Cache[assetCacheKey, []byte]
	reads singleflight.Group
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
