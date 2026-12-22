package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	cloudsqlTestProject  = "example-project"
	cloudsqlTestInstance = "dispatch-example"
)

var (
	cgWinStart = time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC)
	cgWinEnd   = cgWinStart.Add(10 * time.Minute)
)

// cloudsqlStepDir is a step directory whose meta.json holds the test window.
func cloudsqlStepDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	meta, err := json.Marshal(metaFile{Step: "cloudsql", WindowStart: cgWinStart, WindowEnd: cgWinEnd})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestCloudSQLCPURefusesAMetadataServerWithNoToken: a pod whose identity gives no access token
// says so, rather than reading Cloud Monitoring without one.
func TestCloudSQLCPURefusesAMetadataServerWithNoToken(t *testing.T) {
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no service account", http.StatusNotFound)
	}))
	t.Cleanup(metadata.Close)
	err := runCloudSQLCPU([]string{
		"-step", cloudsqlStepDir(t), "-project", cloudsqlTestProject, "-instance", cloudsqlTestInstance,
		"-api", "http://127.0.0.1:1", "-token-url", metadata.URL,
	})
	if err == nil || !strings.Contains(err.Error(), "no access token") {
		t.Fatalf("want a refusal naming the missing access token, got %v", err)
	}
}
