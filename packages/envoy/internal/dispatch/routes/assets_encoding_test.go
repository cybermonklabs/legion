package routes

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// An asset of another build goes out in the encoding the browser takes when that build published
// its sibling (dashboard.Publish stores every file of the assets directory): the store is asked in
// one call for each key the browser takes, best first, and answers the first it holds. The answer
// carries the type of the file the browser asked for, never the sibling's, which would be one a
// browser refuses to run as a module script. A build published before its siblings were written
// holds none, so its asset goes out as it is after that one call, and a second request for it asks
// the store nothing.
func TestStaticHandlerSendsARetainedAssetInTheEncodingTheCallerTakes(t *testing.T) {
	// Not parallel: it replaces the process's default logger (logtest.SetDefault).
	var logs bytes.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, nil))
	const plain, brotli = "console.log('previous build')", "previous build in brotli"
	handler, context := newTestRouter(t)
	context.WebDistDir = t.TempDir()
	get := func(path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Accept-Encoding", "br, gzip")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}
	checkHeaders := func(t *testing.T, path string, recorder *httptest.ResponseRecorder, encoding string) {
		t.Helper()
		if got := recorder.Header().Get("Content-Encoding"); got != encoding {
			t.Errorf("%s under br, gzip: Content-Encoding %q, want %q", path, got, encoding)
		}
		if got := recorder.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
			t.Errorf("%s under br, gzip: Content-Type %q, want text/javascript; charset=utf-8", path, got)
		}
		if !varies(recorder.Header(), "Accept-Encoding") {
			t.Errorf("%s under br, gzip: Vary %q, want it to name Accept-Encoding", path, recorder.Header().Values("Vary"))
		}
		if got := recorder.Header().Get("Cache-Control"); got != assetCacheControl {
			t.Errorf("%s under br, gzip: Cache-Control %q, want %q", path, got, assetCacheControl)
		}
	}

	withSibling := &fakeAssetStore{assets: map[string]string{"assets/old.js": plain, "assets/old.js.br": brotli}}
	context.AssetStore = withSibling
	old := get("/assets/old.js")
	if old.Code != http.StatusOK || old.Body.String() != brotli {
		t.Fatalf("/assets/old.js under br, gzip: status %d body %q, want 200 %q", old.Code, old.Body.String(), brotli)
	}
	checkHeaders(t, "/assets/old.js", old, "br")
	if want := [][]string{{"assets/old.js.br", "assets/old.js.gz", "assets/old.js"}}; !slices.EqualFunc(withSibling.calls, want, slices.Equal) {
		t.Errorf("/assets/old.js: the store was asked %q, want %q", withSibling.calls, want)
	}

	withoutSibling := &fakeAssetStore{assets: map[string]string{"assets/older.js": plain}}
	context.AssetStore = withoutSibling
	for range 2 {
		older := get("/assets/older.js")
		if older.Code != http.StatusOK || older.Body.String() != plain {
			t.Fatalf("/assets/older.js under br, gzip: status %d body %q, want 200 %q", older.Code, older.Body.String(), plain)
		}
		checkHeaders(t, "/assets/older.js", older, "")
	}
	if want := [][]string{{"assets/older.js.br", "assets/older.js.gz", "assets/older.js"}}; !slices.EqualFunc(withoutSibling.calls, want, slices.Equal) {
		t.Errorf("/assets/older.js twice: the store was asked %q, want %q, one call for both requests", withoutSibling.calls, want)
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var record struct {
			Level string `json:"level"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Level == "ERROR" {
			t.Errorf("an ERROR record for an asset the store answered: %s", line)
		}
	}
}

// A compressed copy the filesystem fails to open, here one the server may not read, is the same
// 500 as an unreadable build, never kept for an asset's year, and never a quiet fall back to the
// plain file: a copy the build wrote and the server cannot read is a broken build.
func TestStaticHandlerAnswers500WhenACompressedCopyCannotBeRead(t *testing.T) {
	t.Parallel()
	webDist := t.TempDir()
	if err := os.MkdirAll(filepath.Join(webDist, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(webDist, "assets", "index-abc.js.br")
	for file, mode := range map[string]os.FileMode{filepath.Join(webDist, "assets", "index-abc.js"): 0o600, copied: 0} {
		// Masked so no mode here holds an execute bit (testexec.Unguarded): neither file runs.
		if err := os.WriteFile(file, bytes.Repeat([]byte("/"), 2048), mode&0o666); err != nil {
			t.Fatal(err)
		}
	}
	if file, err := os.Open(copied); !errors.Is(err, os.ErrPermission) {
		if err == nil {
			file.Close()
		}
		t.Skipf("open of a file with no permissions answered %v, not a permission error (running as root?)", err)
	}
	handler, context := newTestRouter(t)
	context.WebDistDir = webDist

	request := httptest.NewRequest(http.MethodGet, "/assets/index-abc.js", nil)
	request.Header.Set("Accept-Encoding", "br, gzip")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("unreadable brotli copy: status %d body %q, want 500", recorder.Code, recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "" {
		t.Errorf("unreadable brotli copy: Cache-Control %q, want none", got)
	}
	if got := recorder.Header().Get("Content-Encoding"); got != "" {
		t.Errorf("unreadable brotli copy: Content-Encoding %q, want none", got)
	}
}
