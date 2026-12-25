package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestOpenDocsReadsBothFormsOfTheSocketLine(t *testing.T) {
	textLine := `time=2026-12-18T17:42:20Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/doc-a caller_kind=user caller=person-1 status=101 elapsed_ms=60000`
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join("testdata", "requestlines", "json", name+".line.json"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(b))
	}
	jsonLine := read("ws-doc")
	nonRequests := map[string]string{
		"JSON wrong message":   strings.Replace(jsonLine, `"message":"dispatch: request"`, `"message":"dispatch: request warning"`, 1),
		"JSON missing message": strings.Replace(jsonLine, `"message":"dispatch: request",`, "", 1),
		"JSON nested message":  strings.Replace(jsonLine, `"message":"dispatch: request"`, `"details":{"message":"dispatch: request"}`, 1),
		"text wrong message":   strings.Replace(textLine, `msg="dispatch: request"`, `msg="dispatch: request warning"`, 1),
		"text missing message": strings.Replace(textLine, `msg="dispatch: request" `, "", 1),
	}
	for name, line := range nonRequests {
		t.Run(name, func(t *testing.T) {
			if sock, ok, err := openDocsParseAccessLine("", "dispatch-pod-a", line); err != nil || ok {
				t.Errorf("non-request socket = %+v, accepted = %t (%v)", sock, ok, err)
			}
		})
	}
	jsonRoom := "00000000-0000-4000-8000-000000000001"
	jsonClose := openDocsTestMustTime(t, "2026-12-18T17:42:23.583981246Z")
	check := func(t *testing.T, sockets []openDocsSocket) {
		t.Helper()
		if len(sockets) != 2 {
			t.Fatalf("sockets = %+v, want the text line's and the JSON line's", sockets)
		}
		var fromJSON *openDocsSocket
		for i := range sockets {
			if sockets[i].Room == jsonRoom {
				fromJSON = &sockets[i]
			}
		}
		if fromJSON == nil || fromJSON.Status != 101 || fromJSON.ElapsedMS != 2078 || !fromJSON.Close.Equal(jsonClose) ||
			!fromJSON.Open.Equal(jsonClose.Add(-2078*time.Millisecond)) || fromJSON.Caller != "person-1@example.com" {
			t.Errorf("the JSON line's socket = %+v, want room %s, 101, 2078 ms closing at %s, person-1@example.com", fromJSON, jsonRoom, jsonClose)
		}
	}

	t.Run("a raw access log", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "dispatch.log")
		lines := []string{textLine, jsonLine, read("ws-live")}
		for _, line := range nonRequests {
			lines = append(lines, line)
		}
		log := strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(path, []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := openDocsReadAccessLogs([]string{"dispatch-pod-a=" + path}, false)
		if err != nil {
			t.Fatal(err)
		}
		check(t, res.Sockets)
	})

	t.Run("Cloud Logging", func(t *testing.T) {
		var envelope []struct {
			JSONPayload json.RawMessage `json:"jsonPayload"`
		}
		b, err := os.ReadFile(filepath.Join("testdata", "requestlines", "json", "ws-doc.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &envelope); err != nil {
			t.Fatal(err)
		}
		entries := []map[string]any{
			{"textPayload": textLine, "timestamp": "2026-12-18T17:42:20.1Z", "resource": map[string]any{"labels": map[string]string{"pod_name": "dispatch-pod-a"}}},
			{"jsonPayload": envelope[0].JSONPayload, "timestamp": "2026-12-18T17:42:23.583981246Z", "resource": map[string]any{"labels": map[string]string{"pod_name": "dispatch-pod-b"}}},
		}
		for _, line := range nonRequests {
			entry := map[string]any{"textPayload": line}
			if strings.HasPrefix(line, "{") {
				entry = map[string]any{"jsonPayload": json.RawMessage(line)}
			}
			entries = append(entries, entry)
		}
		page, err := json.Marshal(map[string]any{"entries": entries})
		if err != nil {
			t.Fatal(err)
		}
		var filter string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req openDocsLogListRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			filter = req.Filter
			_, _ = w.Write(page)
		}))
		defer srv.Close()
		client := &openDocsLoggingClient{API: srv.URL}
		res, err := client.read(context.Background(), openDocsLogReadParams{
			Project: "example-project",
			openDocsLogFilter: openDocsLogFilter{
				Namespace: "dispatch", Container: "envoy-dispatch",
				From: openDocsTestMustTime(t, "2026-12-18T17:00:00Z"), To: openDocsTestMustTime(t, "2026-12-18T18:00:00Z"),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		check(t, res.Sockets)
		if want := `(textPayload:"route=/ws/doc/{room}" OR jsonPayload.route="/ws/doc/{room}")`; !strings.Contains(filter, want) {
			t.Errorf("the filter %s has no %s", filter, want)
		}
	})
	t.Run("JSON encoded inside a string", func(t *testing.T) {
		encoded, err := json.Marshal(jsonLine)
		if err != nil {
			t.Fatal(err)
		}
		sock, ok, err := openDocsParseAccessLine("", "dispatch-pod-b", string(encoded))
		if err != nil || !ok || sock.Room != jsonRoom || sock.Status != 101 || sock.ElapsedMS != 2078 || !sock.Close.Equal(jsonClose) {
			t.Errorf("encoded JSON socket = %+v, accepted = %t (%v)", sock, ok, err)
		}
	})
}
