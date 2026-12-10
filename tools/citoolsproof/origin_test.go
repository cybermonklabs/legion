package citoolsproof

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type originTestLog struct{ records chan []byte }

func (origin *originTestLog) Write(data []byte) (int, error) {
	origin.records <- bytes.Clone(data)
	return len(data), nil
}

func TestOriginRequestLogCanaries(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "raw"), []byte("the probe binary\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tree := &PayloadTree{Directory: dir, Rows: []PayloadRow{{Name: "raw", PrimarySource: "github-release", Primary: "https://example.invalid/raw"}}}
	log := &originTestLog{records: make(chan []byte, 1)}
	server := httptest.NewServer(NewOrigin(tree, filepath.Join(dir, "control"), log))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/github/releases/raw?ignored=query-canary", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer dummy-header-canary")
	request.Header.Set("Private-Token", "dummy-private-canary")
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := io.Copy(io.Discard, response.Body)
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("read=%v close=%v", readErr, closeErr)
	}
	var line []byte
	select {
	case line = <-log.records:
	case <-ctx.Done():
		t.Fatal("request produced no origin record")
	}
	var record OriginRecord
	if err := json.Unmarshal(line, &record); err != nil {
		t.Fatalf("invalid JSON-lines record %q: %v", line, err)
	}
	if bytes.Contains(line, []byte("dummy-header-canary")) || bytes.Contains(line, []byte("dummy-private-canary")) || bytes.Contains(line, []byte("query-canary")) {
		t.Fatalf("request values leaked: %s", line)
	}
	if !record.RequestHeaders.Authorization || !record.RequestHeaders.PrivateToken || record.RequestHeaders.Cookie || record.RequestHeaders.ProxyAuthorization {
		t.Fatalf("wrong header booleans: %+v", record.RequestHeaders)
	}
}
