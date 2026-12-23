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
	DashboardAsset(ctx context.Context, key string) ([]byte, error)
}

// ErrDashboardAssetNotFound tells a key no dashboard build stored from a failure of the store that
// holds them (DashboardAssets).
var ErrDashboardAssetNotFound = errors.New("no dashboard build stored the asset")

var sourceMapName = regexp.MustCompile(`^[A-Za-z0-9._-]+\.js\.map$`)

const sourceMapKeyPrefix = "source-maps/"

const (
	maxSourceMapReads               = 4
	sourceMapReadWait               = 3 * time.Second
	sourceMapStoreReadTimeout       = 3 * time.Second
	sourceMapsBusyRetryAfterSeconds = 1
)

var (
	sourceMapMissingRefusal = apicode.Refusal{Condition: apicode.SourceMapMissing, Code: apicode.SourceMapNotFound}
	sourceMapsBusyRefusal   = apicode.Refusal{Condition: apicode.SourceMapReadsAtCapacity, Code: apicode.SourceMapsBusy}
)

const sourceMapCacheControl = "private, no-cache"

func (s *server) getSourceMap(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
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
			s.writeHandlerError(w, r, ended)
			return
		}
		s.writeSourceMapsBusy(w, r, fmt.Sprintf("%d source map reads run now, the most this server runs at once", maxSourceMapReads))
		return
	}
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

// another build's asset with one (refuseRetainedAssetAtCap in routes/router.go).
func (s *server) writeSourceMapsBusy(w http.ResponseWriter, r *http.Request, why string) {
	busy := errorf(apicode.SourceMapsBusy, "%s; try again in %d second", why, sourceMapsBusyRetryAfterSeconds)
	busy.retryAfter = sourceMapsBusyRetryAfterSeconds
	s.writeHandlerError(w, r, busy)
}
