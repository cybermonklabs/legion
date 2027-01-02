package routes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var assetRoots = []string{"/assets"}

const retainedAssetRoute = "/assets/"

var sourceMapRoots = []string{"/source-maps"}

const (
	pageCacheControl  = "no-cache"
	assetCacheControl = "public, max-age=31536000, immutable"
)

func (r *router) staticHandler(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	requestedPath := req.URL.Path
	normalized := filepath.Clean("/" + requestedPath)
	if underAPIV1(req) || routing.UnderV2(routing.CleanedPath(req)) || isReservedPath(normalized, serverRoots) {
		accesslog.Unserved(unmatchedRoute, addressWords(), r.writeNoRoute, r.ctx.apiDeps.Shares)(w, req)
		return
	}
	if platform.NamesSourceMap(req) {
		r.sourceMap(w, req)
		return
	}
	if isReservedPath(normalized, sourceMapRoots) ||
		(strings.EqualFold(filepath.Ext(normalized), ".map") && !isBrowserRoute(normalized)) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticNotFound, "not found")
		return
	}
	if r.ctx.WebDistDir == "" {
		apirefusal.Write(w, req, apirefusal.V1, apicode.DashboardNotBuilt, "dashboard build not found")
		return
	}
	setWorkerPolicy(w.Header(), req.Host, normalized)
	if normalized == "/" {
		normalized = "/index.html"
	}
	if normalized == "/favicon.ico" {
		faviconPath := filepath.Join(r.ctx.WebDistDir, "favicon.svg")
		if info, err := os.Stat(faviconPath); err == nil && !info.IsDir() {
			serveFile(w, req, faviconPath)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	candidate := filepath.Join(r.ctx.WebDistDir, normalized)
	info, err := os.Stat(candidate)
	if err == nil && !info.IsDir() {
		if normalized == "/index.html" {
			r.servePage(w, req, candidate, r.ctx.rumScript)
			return
		}
		if filepath.Ext(candidate) == ".html" {
			r.servePage(w, req, candidate, nil)
			return
		}
		if isReservedPath(normalized, assetRoots) {
			w.Header().Set("Cache-Control", assetCacheControl)
			serveAsset(w, req, candidate)
			return
		}
		serveFile(w, req, candidate)
		return
	}
	if err != nil && !isMissingFile(err) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticReadFailed, "stat failed")
		return
	}
	if isRetainedAssetPath(normalized) && r.ctx.AssetStore != nil && text.Storable(normalized) {
		accesslog.HandlerFunc(retainedAssetRoute, func(w http.ResponseWriter, req *http.Request) {
			r.serveRetainedAsset(w, req, strings.TrimPrefix(normalized, "/"))
		}, r.ctx.apiDeps.Shares)(w, req)
		return
	}
	if !isBrowserRoute(normalized) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticNotFound, "not found")
		return
	}
	r.servePage(w, req, filepath.Join(r.ctx.WebDistDir, "index.html"), r.ctx.rumScript)
}

func isMissingFile(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.ENAMETOOLONG) || errors.Is(err, syscall.ENOTDIR)
}

func isRetainedAssetPath(normalized string) bool {
	return isReservedPath(normalized, assetRoots) && !slices.Contains(assetRoots, normalized)
}

func (r *router) serveRetainedAsset(w http.ResponseWriter, req *http.Request, key string) {
	keys := acceptedAssetKeys(key, req.Header.Get("Accept-Encoding"))
	list := strings.Join(keys, "\x00")
	if answered, asset, ok := r.assets.lookup(list, keys); ok {
		writeRetainedAsset(w, req, key, assetEncodingOf(key, answered), asset)
		return
	}
	room, stopWaiting := context.WithTimeout(req.Context(), retainedAssetRoomTimeout)
	err := r.retainedHeld.Acquire(room, MaxRetainedAssetSize)
	stopWaiting()
	if err != nil {
		refuseRetainedAssetAtCap(w, req, key, err)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), retainedAssetFetchTimeout)
	defer cancel()
	held := MaxRetainedAssetSize
	defer func() { r.retainedHeld.Release(held) }()

	answer, pending, err := r.readRetainedAsset(ctx, list, keys)
	if pending != nil {
		go func(held int64) {
			<-pending
			r.retainedHeld.Release(held)
		}(held)
		held = 0
	}
	if errors.Is(err, ErrAssetNotFound) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticNotFound, "not found")
		return
	}
	if refuseWait(w, req, err) {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		refuseRetainedAssetAtCap(w, req, key, err)
		return
	}
	if err != nil {
		if pending == nil || !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: retained asset store failed", append([]any{"key", key}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.AssetStoreUnavailable, "retained asset store unavailable")
		return
	}
	r.retainedHeld.Release(held - int64(len(answer.asset)))
	held = int64(len(answer.asset))
	writeRetainedAsset(w, req, key, assetEncodingOf(key, answer.key), answer.asset)
}

type retainedAnswer struct {
	key   string
	asset []byte
}

func (r *router) readRetainedAsset(ctx context.Context, list string, keys []string) (retainedAnswer, <-chan singleflight.Result, error) {
	read, joined, leave := r.assets.reads.DoChan(ctx, list, func(ctx context.Context) (any, error) {
		if answered, asset, ok := r.assets.lookup(list, keys); ok {
			return retainedAnswer{key: answered, asset: asset}, nil
		}
		readCtx, cancel := context.WithTimeout(ctx, retainedAssetFetchTimeout)
		defer cancel()
		answered, asset, err := r.ctx.AssetStore.GetAsset(readCtx, keys)
		if err != nil {
			return nil, err
		}
		r.assets.Put(assetCacheKey{keys: list, answered: answered}, asset)
		return retainedAnswer{key: answered, asset: asset}, nil
	})
	defer leave()
	select {
	case result := <-read:
		if result.Err != nil {
			return retainedAnswer{}, nil, result.Err
		}
		return result.Val.(retainedAnswer), nil, nil
	case <-joined.Done():
		return retainedAnswer{}, read, joined.Err()
	}
}

func writeRetainedAsset(w http.ResponseWriter, req *http.Request, key, encoding string, asset []byte) {
	w.Header().Set("Cache-Control", assetCacheControl)
	w.Header().Set("Content-Type", contentType(key))
	varyOnAssetEncoding(w.Header(), key)
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}
	http.ServeContent(w, req, key, time.Time{}, bytes.NewReader(asset))
}

func refuseRetainedAssetAtCap(w http.ResponseWriter, req *http.Request, key string, err error) {
	if !accesslog.ClosedByClient(w, err) {
		slog.Warn("dispatch: retained asset refused at the memory cap", "key", key, "cap_bytes", maxRetainedBytesHeld)
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	apirefusal.Write(w, req, apirefusal.V1, apicode.AssetStoreBusy, "retained assets are at their memory cap; retry")
}

func isBrowserRoute(normalized string) bool {
	if isReservedPath(normalized, assetRoots) {
		return false
	}
	if normalized == "/issues" || strings.HasPrefix(normalized, "/issues/") {
		return true
	}
	if strings.HasPrefix(normalized, "/people/") {
		return true
	}
	return !strings.Contains(filepath.Base(normalized), ".")
}

func isReservedPath(normalized string, roots []string) bool {
	for _, root := range roots {
		if normalized == root || strings.HasPrefix(normalized, root+"/") {
			return true
		}
	}
	return false
}

func (r *router) servePage(w http.ResponseWriter, req *http.Request, path string, head []byte) {
	page, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		apirefusal.Write(w, req, apirefusal.V1, apicode.DashboardNotBuilt, "dashboard build not found")
		return
	}
	if err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.StaticReadFailed, "read failed")
		return
	}
	if len(head) != 0 {
		at := bytes.LastIndex(page, []byte("</head>"))
		if at < 0 {
			at = len(page)
		}
		page = slices.Insert(page, at, head...)
	}
	tag := pageTag(page)
	setPageHeaders(w.Header(), req.Host, r.pageScripts.sources(tag, page), pageFramePolicy(req.URL.EscapedPath(), r.ctx.conversationFrame))
	w.Header().Set("Content-Type", contentType(path))
	w.Header().Set("Cache-Control", pageCacheControl)
	w.Header().Set("ETag", `"`+tag+`"`)
	http.ServeContent(w, req, path, time.Time{}, bytes.NewReader(page))
}

func pageTag(page []byte) string {
	sum := sha256.Sum256(page)
	return hex.EncodeToString(sum[:16])
}

// DashboardBuild names the dashboard build (processes.Instance): the pageTag of the compiled
// index.html, independent of any runtime configuration. It is "" when there is no readable index.
func DashboardBuild(webDistDir string) string {
	if webDistDir == "" {
		return ""
	}
	page, err := os.ReadFile(filepath.Join(webDistDir, "index.html"))
	if err != nil {
		return ""
	}
	return pageTag(page)
}

var assetEncodings = []struct{ coding, suffix string }{{"br", ".br"}, {"gzip", ".gz"}}

func compressibleAsset(path string) bool {
	switch filepath.Ext(path) {
	case ".js", ".css", ".svg":
		return true
	}
	return false
}

// CompressedCopyOf reports whether key names a compressed copy the build writes beside an asset
// (assetEncodings), and returns the key of that asset. A copy is named for its asset, not for its
// own bytes, and two compressors write different bytes for one asset, so two builds that share an
// asset can hold different copies of it under one key (dashboard.Publish).
func CompressedCopyOf(key string) (asset string, ok bool) {
	for _, encoding := range assetEncodings {
		if asset, ok := strings.CutSuffix(key, encoding.suffix); ok && compressibleAsset(asset) {
			return asset, true
		}
	}
	return "", false
}

func serveAsset(w http.ResponseWriter, req *http.Request, path string) {
	varyOnAssetEncoding(w.Header(), path)
	keys := acceptedAssetKeys(path, req.Header.Get("Accept-Encoding"))
	for _, copied := range keys[:len(keys)-1] {
		file, err := os.Open(copied)
		if isMissingFile(err) {
			continue
		}
		var info fs.FileInfo
		if err == nil {
			defer file.Close()
			info, err = file.Stat()
		}
		if err != nil {
			w.Header().Del("Cache-Control")
			apirefusal.Write(w, req, apirefusal.V1, apicode.StaticReadFailed, "read failed")
			return
		}
		w.Header().Set("Content-Type", contentType(path))
		w.Header().Set("Content-Encoding", assetEncodingOf(path, copied))
		http.ServeContent(w, req, path, info.ModTime(), file)
		return
	}
	serveFile(w, req, path)
}

func varyOnAssetEncoding(header http.Header, asset string) {
	if compressibleAsset(asset) {
		header.Add("Vary", "Accept-Encoding")
	}
}

func acceptedAssetKeys(key, acceptEncoding string) []string {
	keys := make([]string, 0, len(assetEncodings)+1)
	if compressibleAsset(key) {
		for _, encoding := range assetEncodings {
			if core.AcceptsEncoding(acceptEncoding, encoding.coding) {
				keys = append(keys, key+encoding.suffix)
			}
		}
	}
	return append(keys, key)
}

func assetEncodingOf(key, answered string) string {
	suffix, _ := strings.CutPrefix(answered, key)
	for _, encoding := range assetEncodings {
		if suffix == encoding.suffix {
			return encoding.coding
		}
	}
	return ""
}

func serveFile(w http.ResponseWriter, req *http.Request, path string) {
	w.Header().Set("Content-Type", contentType(path))
	http.ServeFile(w, req, path)
}

func contentType(path string) string {
	switch filepath.Ext(path) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".png":
		return "image/png"
	case ".json":
		return "application/json; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	case ".woff2":
		return "font/woff2"
	default:
		return "application/octet-stream"
	}
}
