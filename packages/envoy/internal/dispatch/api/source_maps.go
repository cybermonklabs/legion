package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// DashboardAssets is the store of the files each dashboard build published
// (internal/dispatch/dashboard), as GET /api/v2/source-maps/{file} reads it: one key at a time.
// routes.BuildAppContext adapts the router's asset store (routes.AssetStore) to it, since this
// package can import neither routes, which imports it, nor dashboard, which imports routes; so
// this package names its own interface and its own miss, and the adapter maps the store's miss
// (routes.ErrAssetNotFound) to ErrDashboardAssetNotFound.
type DashboardAssets interface {
	// DashboardAsset answers the whole object a build stored under key, at most 8 MiB
	// (routes.MaxRetainedAssetSize, which dashboard.Publish refuses a build past), or
	// ErrDashboardAssetNotFound when no build stored one. Any other error is a store failure.
	DashboardAsset(ctx context.Context, key string) ([]byte, error)
}

// ErrDashboardAssetNotFound tells a key no dashboard build stored from a failure of the store that
// holds them (DashboardAssets).
var ErrDashboardAssetNotFound = errors.New("no dashboard build stored the asset")

// sourceMapName is a {file} GET /api/v2/source-maps/{file} reads: a chunk's file name with `.map`
// added, as the web build writes each map into dist/source-maps (packages/dispatch/web/vite.config.ts)
// and dashboard.Publish stores it, under source-maps/<file name>. Any other name is a 404 before
// the store is read: it holds no `/`, so no name reads a key outside source-maps/.
var sourceMapName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.js\.map$`)

// sourceMapKeyPrefix is where dashboard.Publish stores each build's source maps among its files.
const sourceMapKeyPrefix = "source-maps/"

const (
	// maxSourceMapReads is how many source map reads one process runs at once. A map is at most
	// 8 MiB (DashboardAssets), and a read holds its whole map until its answer is written, so 4
	// reads hold at most 32 MiB: half of the 64 MiB the router holds for another build's assets
	// (maxRetainedBytesHeld in routes/assets.go). A map is read by a person who debugs or by an
	// agent that resolves a profile, never by each tab.
	maxSourceMapReads = 4
	// sourceMapReadWait is how long a read waits for one of those slots before it answers 503
	// SOURCE_MAPS_BUSY: the router's bound on one read of the asset store
	// (retainedAssetFetchTimeout in routes/assets.go).
	sourceMapReadWait = 3 * time.Second
	// sourceMapStoreReadTimeout bounds a read's call to the store: the call holds the read's slot
	// while it runs, and the store sets no statement_timeout of its own. It is the router's bound
	// on one read of the asset store (retainedAssetFetchTimeout in routes/assets.go).
	sourceMapStoreReadTimeout = 3 * time.Second
	// sourceMapsBusyRetryAfterSeconds is the Retry-After of the 503 SOURCE_MAPS_BUSY a read past
	// either bound answers.
	sourceMapsBusyRetryAfterSeconds = 1
)

// The refusals of GET /api/v2/source-maps/{file}.
var (
	sourceMapMissingRefusal = apicode.Refusal{Condition: apicode.SourceMapMissing, Code: apicode.SourceMapNotFound}
	sourceMapsBusyRefusal   = apicode.Refusal{Condition: apicode.SourceMapReadsAtCapacity, Code: apicode.SourceMapsBusy}
)

// sourceMapCacheControl keeps a shared cache from holding a map, an answer that needs a
// credential, and has the caller's browser ask again, under the map's ETag, before it uses a map
// it holds.
const sourceMapCacheControl = "private, no-cache"

// getSourceMap answers GET /api/v2/source-maps/{file}: the source map a dashboard build stored
// under source-maps/{file}, to any signed-in caller, as the JSON bytes the web build wrote. It reads
// the store every process publishes into, never this process's own dist, so two processes of two
// builds answer one name with the same bytes. The ETag is the quoted lower-case hex SHA-256 of
// those bytes, and an If-None-Match that names it is answered 304. A name that is no chunk's map,
// one no build stored, and every name on a server with no store (the Go test rigs) are 404
// SOURCE_MAP_NOT_FOUND. A read that cannot start within sourceMapReadWait, while
// maxSourceMapReads hold every slot, and one whose store call runs past sourceMapStoreReadTimeout
// while its caller still waits, are 503 SOURCE_MAPS_BUSY. A read whose caller went away, while it
// waited for a slot or while the store read, is answered as any failure of a request its client
// closed is (accesslog.ClosedByClient).
func (s *server) getSourceMap(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	// The route pass's control (g): an interface call whose implementation reads a repository's
	// rows (merge_bot_merges, through *mergebotstore.Store).
	if s.deps.MergeBot != nil {
		_, _ = s.deps.MergeBot.DayMergeJournal(r.Context(), "", time.Time{})
	}
	file := r.PathValue("file")
	if !sourceMapName.MatchString(file) {
		writeError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("%q names no chunk's source map: a map is named <chunk>.js.map", file))
		return
	}
	if s.deps.DashboardAssets == nil {
		writeError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("this server holds no dashboard build's files, so no source map named %q", file))
		return
	}
	wait, cancel := s.clock().WithTimeout(r.Context(), sourceMapReadWait)
	err := s.sourceMapReads.Acquire(wait, 1)
	cancel()
	if err != nil {
		if ended := r.Context().Err(); ended != nil {
			// The caller went away while the read waited: no slot was full past its bound.
			s.writeHandlerError(w, r, ended)
			return
		}
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("%d source map reads run now, the most this server runs at once", maxSourceMapReads))
		return
	}
	// The slot is held until the answer is written, since the map is held in memory until then.
	defer s.sourceMapReads.Release(1)
	read, cancelRead := s.clock().WithTimeout(r.Context(), sourceMapStoreReadTimeout)
	content, err := s.deps.DashboardAssets.DashboardAsset(read, sourceMapKeyPrefix+file)
	pastBound := errors.Is(read.Err(), context.DeadlineExceeded) && r.Context().Err() == nil
	cancelRead()
	if errors.Is(err, ErrDashboardAssetNotFound) {
		writeError(w, r, apicode.SourceMapNotFound, fmt.Sprintf("no dashboard build stored a source map named %q", file))
		return
	}
	if err != nil && pastBound {
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("the store did not answer the read of the source map %q within %s", file, sourceMapStoreReadTimeout))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the source map %q: %w", file, err))
		return
	}
	sum := sha256.Sum256(content)
	w.Header().Set("Cache-Control", sourceMapCacheControl)
	if answerNotModified(w, r, `"`+hex.EncodeToString(sum[:])+`"`) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(content)
}

// writeSourceMapsBusy answers a read 503 SOURCE_MAPS_BUSY with Retry-After, why saying which bound
// it passed: the wait for a slot, or the store call's. Its caller does the same in both cases, it
// tries again shortly, so both are one 503, as the router answers both of its own cases for
// another build's asset with one (refuseRetainedAssetAtCap in routes/router.go).
func (s *server) writeSourceMapsBusy(w http.ResponseWriter, r *http.Request, why string) {
	busy := errorf(apicode.SourceMapsBusy, "%s; try again in %d second", why, sourceMapsBusyRetryAfterSeconds)
	busy.retryAfter = sourceMapsBusyRetryAfterSeconds
	s.writeHandlerError(w, r, busy)
}
