package api

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func runSearchTaskOriginCases(t *testing.T) []searchTaskOriginRecord {
	t.Helper()
	counter := &statementCounter{}
	// Raw versions must not be superseded by a settlement of the empty seed room.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: counter, settle: time.Hour})
	records, err := observeSearchTaskOrigins(t.Context(), io.Discard, handler, database, served, counter, searchTaskOriginDir, "")
	if err != nil {
		if records == nil {
			t.Fatal(err)
		}
		t.Error(err)
	}
	return records
}

func searchTaskOriginRead(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(searchTaskOriginDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func searchTaskOriginReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	if err := readOriginJSON(path, into); err != nil {
		t.Fatal(err)
	}
}
