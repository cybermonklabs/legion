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
