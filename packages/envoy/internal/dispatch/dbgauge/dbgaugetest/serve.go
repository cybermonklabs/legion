// Package dbgaugetest replays the Cloud SQL gauge's captured answers, and holds the readings a
// person read from them and a reading that passes every guard, for the tests that judge readings.
package dbgaugetest

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
)

// Admit and Refuse name the two captures under testdata, each scrubbed as testdata/README.md
// says: production's instance at a quiet hour, which the guards admit at their default bar, and
// again later, which they refuse at RefuseBar.
const (
	Admit  = "admit"
	Refuse = "refuse"
)

//go:embed testdata
var captures embed.FS

// tokenPath is where the replay answers the metadata server's token request, and token the access
// token it answers; a capture never holds the token it was read with.
const (
	tokenPath = "/computeMetadata/v1/instance/service-accounts/default/token"
	token     = "capture-token"
)

// Serve starts a server that answers as Google answered the capture: the metadata server's token,
// and each request the capture recorded, with its status and its file. capture is Admit, Refuse
// or the directory of a copy (CopyCapture). A request the capture did not record fails the test
// and is answered 400, so a reader that asks another question than the captured one is not
// answered from the capture. The gauge it returns reads that server, with the capture's pageSize,
// and its Now is the capture's time, so its windows are the captured ones.
func Serve(t testing.TB, capture string) dbgauge.CloudSQL {
	t.Helper()
	files, err := captureFS(capture)
	if err != nil {
		t.Fatal(err)
	}
	data, err := fs.ReadFile(files, dbgauge.CaptureRecordFile)
	if err != nil {
		t.Fatalf("the capture %s: %v", capture, err)
	}
	var record dbgauge.CaptureRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("the capture %s's %s: %v", capture, dbgauge.CaptureRecordFile, err)
	}
	gauge, err := dbgauge.ParseConnectionName(record.ConnectionName)
	if err != nil {
		t.Fatalf("the capture %s: %v", capture, err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tokenPath {
			if r.Header.Get("Metadata-Flavor") != "Google" {
				http.Error(w, "Missing Metadata-Flavor:Google header.", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"access_token":"`+token+`","expires_in":3599,"token_type":"Bearer"}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("the replay of %s was asked %s without the access token", capture, r.URL.Path)
			http.Error(w, "no access token", http.StatusUnauthorized)
			return
		}
		for _, request := range record.Requests {
			if request.Method != r.Method || request.Path != r.URL.Path || !sameQuery(request.Query, r.URL.Query()) {
				continue
			}
			body, err := fs.ReadFile(files, request.File)
			if err != nil {
				t.Errorf("the replay of %s: %v", capture, err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=UTF-8")
			w.WriteHeader(request.Status)
			_, _ = w.Write(body)
			return
		}
		t.Errorf("the capture %s recorded no request %s %s?%s", capture, r.Method, r.URL.Path, r.URL.RawQuery)
		http.Error(w, "the capture recorded no such request", http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	gauge.Client = server.Client()
	gauge.MonitoringBase = server.URL
	gauge.AdminBase = server.URL
	gauge.TokenURL = server.URL + tokenPath
	gauge.PageSize = record.PageSize
	gauge.Now = func() time.Time { return record.CapturedAt }
	return gauge
}

// CopyCapture copies the capture Admit or Refuse names into a directory of the test's own and
// returns it, for a test that changes one answer and serves the copy.
func CopyCapture(t testing.TB, capture string) string {
	t.Helper()
	files, err := captureFS(capture)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), capture)
	if err := os.CopyFS(dir, files); err != nil {
		t.Fatal(err)
	}
	return dir
}

// CopyAnswering copies the capture as CopyCapture does, with the answer kept in file made status
// and an error body, as Google answers a refused read.
func CopyAnswering(t testing.TB, capture, file string, status int) string {
	t.Helper()
	dir := CopyCapture(t, capture)
	path := filepath.Join(dir, dbgauge.CaptureRecordFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var record dbgauge.CaptureRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	found := false
	for i := range record.Requests {
		if record.Requests[i].File == file {
			record.Requests[i].Status, found = status, true
		}
	}
	if !found {
		t.Fatalf("the capture %s recorded no answer in %s", capture, file)
	}
	if data, err = json.Marshal(record); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	body := fmt.Appendf(nil, `{"error": {"code": %d, "message": %q}}`, status, http.StatusText(status))
	if err := os.WriteFile(filepath.Join(dir, file), body, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// captureFS is the files of a capture: an embedded one by its name, or a directory.
func captureFS(capture string) (fs.FS, error) {
	if filepath.IsAbs(capture) {
		return os.DirFS(capture), nil
	}
	if capture != Admit && capture != Refuse {
		return nil, errors.New("a capture is " + Admit + ", " + Refuse + " or an absolute directory, not " + capture)
	}
	return fs.Sub(captures, "testdata/"+capture)
}

// sameQuery reports whether two queries hold the same parameters with the same values.
func sameQuery(recorded, asked url.Values) bool {
	return len(recorded) == len(asked) && maps.EqualFunc(recorded, asked, slices.Equal)
}
