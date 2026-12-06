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
	MaxRetainedAssetSize int64 = 8 << 20
	// retainedAssetFetchTimeout bounds the whole read of an asset from the store. The browser's
	// download of the bytes read is not bounded by it.
	retainedAssetFetchTimeout = 3 * time.Second
	// maxRetainedBytesHeld caps the bytes of store reads the handler holds at once. A client that
	// stops reading keeps its object in memory, and the server sets no write timeout.
	maxRetainedBytesHeld int64 = 64 << 20
	// maxCachedAssetBytes caps the bytes the process keeps of the objects the store answered
	// (assetCache).
	maxCachedAssetBytes int64 = 64 << 20
)

// ErrAssetNotFound distinguishes an asset the store does not hold from a store failure.
var ErrAssetNotFound = errors.New("retained asset not found")

// AssetStore holds the hashed assets of every dashboard build a server process has published
// (internal/dispatch/dashboard), this process's own among them, and each build's source maps,
// under source-maps/<file name>. The static handler asks it only for a file under /assets/ that
// this process's build does not hold: a page another process served, of another build, while a
// rolling update or a rollback runs two builds at once. It never asks it for a map, which the API
// alone reads (GET /api/v2/source-maps/{file}), through a store of its own over the request pool
// (AppContextOptions.RequestAssetStore, apiAssets).
type AssetStore interface {
	// GetAsset returns the first of keys, in order, that the store holds, with the whole object
	// stored under it, at most MaxRetainedAssetSize bytes, in one read, or ErrAssetNotFound when it
	// holds none of them. Any other error is a store failure.
	GetAsset(ctx context.Context, keys []string) (key string, content []byte, err error)
}

// assetCache keeps the objects the store answered, whole, so a burst of one stale tab's chunks, or
// every tab of another build asking for the same ones, reads each from the store once. An entry is
// kept under the list of keys a request asked for and the key of that list that answered
// (assetCacheKey). A key names content-hashed build output, which never changes under its name, so
// an entry is never stale. It holds at most the bytes it was made with, evicting the least
// recently used entry first (bytelru), and collapses concurrent misses of one list into one store
// read (reads, keyed by the list).
type assetCache struct {
	*bytelru.Cache[assetCacheKey, []byte]
	reads singleflight.Group
}

// assetCacheKey is the key of one cached object: the keys a request asked the store for, best
// first, joined by NUL, which no key holds (the static handler asks for none that text.Storable
// refuses), and the one of them that the store answered.
type assetCacheKey struct {
	keys, answered string
}

func newAssetCache(limit int64) *assetCache {
	return &assetCache{Cache: bytelru.New[assetCacheKey, []byte](limit)}
}

// lookup returns the key that answered keys, joined as list, and its object, when the cache holds
// it. The store answers a list with the first key it holds, so the first key held here is the one
// it answered.
func (c *assetCache) lookup(list string, keys []string) (answered string, asset []byte, ok bool) {
	for _, key := range keys {
		if asset, ok := c.Get(assetCacheKey{keys: list, answered: key}); ok {
			return key, asset, true
		}
	}
	return "", nil, false
}
