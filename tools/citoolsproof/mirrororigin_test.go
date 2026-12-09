package citoolsproof

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	mirrorTestPull  = "dummy-pull-canary"
	mirrorTestPush  = "dummy-push-canary"
	mirrorTestBasic = "ZHVtbXktYWN0b3I6ZHVtbXktc2VjcmV0"
)

type mirrorTestFixture struct {
	mirrorDirectory string
	mirrorServer    *httptest.Server
}

func mirrorTestSetup(t *testing.T, backend string) mirrorTestFixture {
	t.Helper()
	dir := t.TempDir()
	server := httptest.NewServer(NewMirrorOrigin(dir, backend, mirrorTestPull, mirrorTestPush, mirrorTestBasic))
	t.Cleanup(server.Close)
	return mirrorTestFixture{mirrorDirectory: dir, mirrorServer: server}
}

func mirrorTestRead(t *testing.T, fixture mirrorTestFixture, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(fixture.mirrorDirectory, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestMirrorOriginRequestLogCanaries(t *testing.T) {
	fixture := mirrorTestSetup(t, "")
	for _, credential := range []string{"none", "Bearer " + mirrorTestPull, "Bearer " + mirrorTestPush, "Basic " + mirrorTestBasic, "Basic other-canary"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, fixture.mirrorServer.URL+"/not-found?secret=query-canary", nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if credential != "none" {
			request.Header.Set("Authorization", credential)
		}
		response, err := fixture.mirrorServer.Client().Do(request)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		_, readErr := io.Copy(io.Discard, response.Body)
		closeErr := response.Body.Close()
		cancel()
		if readErr != nil || closeErr != nil || response.StatusCode != http.StatusNotFound {
			t.Fatalf("read=%v close=%v status=%d", readErr, closeErr, response.StatusCode)
		}
	}
	log := []byte(mirrorTestRead(t, fixture, "requests.log"))
	for _, canary := range []string{mirrorTestPull, mirrorTestPush, mirrorTestBasic, "other-canary", "query-canary"} {
		if bytes.Contains(log, []byte(canary)) {
			t.Errorf("request log leaked dummy credential or query: %q", canary)
		}
	}
}

// TestMirrorOriginRelayOfACancelledRequest reads the request log after a relayed blob GET and
// then the same GET cancelled before the front reached the registry behind it. The front records
// nothing of a relay it could not finish, so the second line must say relay-failed rather than
// repeat the status and served bytes of the first.
func TestMirrorOriginRelayOfACancelledRequest(t *testing.T) {
	blob := []byte("disposable blob bytes\n")
	digest := "sha256:" + regSHA(blob)
	registry := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(blob)
	}))
	t.Cleanup(registry.Close)
	fixture := mirrorTestSetup(t, registry.URL)
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		if cancelled {
			cancel()
		}
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v2/example/ci/blobs/"+digest, nil)
		request.Header.Set("Authorization", "Bearer "+mirrorTestPull)
		fixture.mirrorServer.Config.Handler.ServeHTTP(httptest.NewRecorder(), request)
		cancel()
	}
	want := "GET blob " + digest + " pull-token 200 " + digest + "\nGET blob " + digest + " pull-token relay-failed\n"
	if log := mirrorTestRead(t, fixture, "requests.log"); log != want {
		t.Fatalf("request log %q, want %q", log, want)
	}
}
