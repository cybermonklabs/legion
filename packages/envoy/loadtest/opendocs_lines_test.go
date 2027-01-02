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
	frontLost := func(line string) string { return line[strings.Index(line, "INFO")+2:] }
	nonRequests := map[string]string{
		"JSON wrong message":   strings.Replace(jsonLine, `"message":"dispatch: request"`, `"message":"dispatch: request warning"`, 1),
		"JSON missing message": strings.Replace(jsonLine, `"message":"dispatch: request",`, "", 1),
		"JSON nested message":  strings.Replace(jsonLine, `"message":"dispatch: request"`, `"details":{"message":"dispatch: request"}`, 1),
		"JSON escaped message": strings.Replace(jsonLine, `"message":"dispatch: request"`, `"message":"dispatch: note","detail":"\"message\":\"dispatch: request\""`, 1),
		"JSON wrong, no front": frontLost(strings.Replace(jsonLine, `"message":"dispatch: request"`, `"message":"dispatch: request warning"`, 1)),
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
	encoded, err := json.Marshal(jsonLine)
	if err != nil {
		t.Fatal(err)
	}
	encodedText, err := json.Marshal(textLine)
	if err != nil {
		t.Fatal(err)
	}
	for name, line := range map[string]string{
		"text": textLine[:strings.Index(textLine, " status=")], "JSON": jsonLine[:len(jsonLine)-20], "encoded JSON": string(encoded[:len(encoded)-20]),
		"encoded text":             string(encodedText[:len(encodedText)-20]),
		"JSON that lost its front": frontLost(jsonLine), "JSON behind another writer's partial line": "gc 52 @0.554s 28%: 0.18" + jsonLine,
		"JSON behind a partial JSON line": `{"time":"2026-12-18T17:42:13Z","severity":"ERROR","message":"dispatch: stream wri` + jsonLine,
	} {
		t.Run("a damaged request line, "+name, func(t *testing.T) {
			if sock, ok, err := openDocsParseAccessLine("", "dispatch-pod-a", line); err == nil || ok {
				t.Errorf("a damaged request line read as %+v, accepted = %t, with no error", sock, ok)
			}
		})
	}
	jsonRoom := "00000000-0000-4000-8000-000000000001"
	jsonClose := openDocsTestMustTime(t, "2026-12-18T17:42:23.583981246Z")
	check := func(t *testing.T, sockets []openDocsSocket, count int) {
		t.Helper()
		if len(sockets) != count {
			t.Fatalf("sockets = %+v, want %d request sockets", sockets, count)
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
		check(t, res.Sockets, 2)
	})

	t.Run("Cloud Logging", func(t *testing.T) {
		entry := func(line, pod string, structured bool) openDocsLogEntry {
			e := openDocsLogEntry{Timestamp: "2026-12-18T17:42:24Z"}
			e.Resource.Labels = map[string]string{"pod_name": pod}
			if structured {
				e.JSONPayload = json.RawMessage(line)
			} else {
				e.TextPayload = line
			}
			return e
		}
		encodedRoom := "00000000-0000-4000-8000-000000000002"
		entries := []openDocsLogEntry{
			entry(textLine, "dispatch-pod-a", false),
			entry(jsonLine, "dispatch-pod-b", true),
			entry(strings.Replace(jsonLine, jsonRoom, encodedRoom, 1), "dispatch-pod-c", false),
			entry(read("ws-live"), "dispatch-pod-d", true),
			entry(read("ws-live"), "dispatch-pod-d", false),
			entry(strings.Replace(textLine, "route=/ws/doc/{room}", "route=/ws/live", 1), "dispatch-pod-d", false),
		}
		for _, line := range nonRequests {
			entries = append(entries, entry(line, "dispatch-pod-d", false))
			if strings.HasPrefix(line, "{") {
				entries = append(entries, entry(line, "dispatch-pod-d", true))
			}
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req openDocsLogListRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode Logging request: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if want := `(textPayload:"/ws/doc/{room}" OR jsonPayload.route="/ws/doc/{room}")`; !strings.Contains(req.Filter, want) {
				t.Errorf("the outgoing Logging filter %s does not hold %s", req.Filter, want)
			}
			var page []map[string]any
			for _, e := range entries {
				var object struct{ Route string }
				_ = json.Unmarshal(e.JSONPayload, &object)
				if strings.Contains(e.TextPayload, openDocsDocRoute) || object.Route == openDocsDocRoute {
					record := map[string]any{"timestamp": e.Timestamp, "resource": e.Resource}
					if len(e.JSONPayload) > 0 {
						record["jsonPayload"] = e.JSONPayload
					} else {
						record["textPayload"] = e.TextPayload
					}
					page = append(page, record)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": page})
		}))
		defer srv.Close()
		client := &openDocsLoggingClient{API: srv.URL, KeepLines: true}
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
		check(t, res.Sockets, 3)
		var encoded *openDocsSocket
		for i := range res.Sockets {
			if res.Sockets[i].Room == encodedRoom {
				encoded = &res.Sockets[i]
			}
		}
		if encoded == nil || encoded.Pod != "dispatch-pod-c" || encoded.Status != 101 ||
			encoded.ElapsedMS != 2078 || !encoded.Close.Equal(jsonClose) ||
			!encoded.Open.Equal(jsonClose.Add(-2078*time.Millisecond)) || encoded.Caller != "person-1@example.com" {
			t.Errorf("JSON-in-textPayload socket = %+v, want room %s on dispatch-pod-c, 101, 2078 ms closing at %s, person-1@example.com", encoded, encodedRoom, jsonClose)
		}
		if len(res.AllLines) != 3 || res.DroppedCopies != 0 || res.RefusedCount != 0 {
			t.Errorf("socket census = %d extracted, %d copies, %d refused; want 3, 0, 0", len(res.AllLines), res.DroppedCopies, res.RefusedCount)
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
