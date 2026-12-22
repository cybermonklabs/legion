package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func openDocsTestMustTime(t *testing.T, s string) time.Time {
	t.Helper()
	tm, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatalf("parse time %q: %v", s, err)
	}
	return tm.UTC()
}

func TestOpenDocsDayFollowsTheLoggingPages(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc-paged.json"))
	if err != nil {
		t.Fatalf("read paged fixture: %v", err)
	}
	var pages []struct {
		Entries       []json.RawMessage `json:"entries"`
		NextPageToken string            `json:"nextPageToken"`
	}
	if err := json.Unmarshal(raw, &pages); err != nil {
		t.Fatalf("decode paged fixture: %v", err)
	}
	if len(pages) != 4 {
		t.Fatalf("fixture pages = %d, want 4", len(pages))
	}

	var gotPages []int
	expectedToken := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v2/entries:list" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("expected no Authorization header when -api is set, got %q", r.Header.Get("Authorization"))
		}
		var req struct {
			ResourceNames []string `json:"resourceNames"`
			Filter        string   `json:"filter"`
			OrderBy       string   `json:"orderBy"`
			PageSize      int      `json:"pageSize"`
			PageToken     string   `json:"pageToken"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if req.PageToken != expectedToken {
			t.Errorf("pageToken = %q, want %q", req.PageToken, expectedToken)
			http.Error(w, "unexpected token", http.StatusBadRequest)
			return
		}
		idx := len(gotPages)
		if idx >= len(pages) {
			t.Errorf("extra request past last page")
			http.Error(w, "too many pages", http.StatusBadRequest)
			return
		}
		gotPages = append(gotPages, idx)
		expectedToken = pages[idx].NextPageToken
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pages[idx])
	}))
	defer srv.Close()

	client := &openDocsLoggingClient{API: srv.URL, Pace: 0, KeepLines: true}
	res, err := client.read(context.Background(), openDocsLogReadParams{
		Project: "example-project",
		openDocsLogFilter: openDocsLogFilter{
			Namespace: "dispatch",
			Container: "envoy-dispatch",
			From:      openDocsTestMustTime(t, "2026-11-30T23:13:00Z"),
			To:        openDocsTestMustTime(t, "2026-11-30T23:15:00Z"),
		},
	})
	if err != nil {
		t.Fatalf("read paged logging: %v", err)
	}
	if len(gotPages) != 4 {
		t.Fatalf("pages read = %d (%v), want 4", len(gotPages), gotPages)
	}
	if len(res.AllLines) != 71 {
		t.Errorf("raw entries = %d, want 71", len(res.AllLines))
	}
	if len(res.Sockets) != 68 {
		t.Errorf("distinct sockets = %d, want 68", len(res.Sockets))
	}
	if res.DroppedCopies != 3 {
		t.Errorf("dropped copies = %d, want 3", res.DroppedCopies)
	}
}
