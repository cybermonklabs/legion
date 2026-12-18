package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

func TestOpenDocsCountsASocketFromOpenToClose(t *testing.T) {
	// Line closes at 10:01:00Z with elapsed_ms=60000, so open=10:00:00Z, close=10:01:00Z.
	line := `time=2026-11-30T10:01:00Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/doc-a caller_kind=user caller=person-1 status=101 elapsed_ms=60000`
	sock, ok, err := openDocsParseAccessLine("2026-11-30T10:01:00.1Z", "dispatch-pod-a", line)
	if err != nil {
		t.Fatalf("parse access line: %v", err)
	}
	if !ok {
		t.Fatalf("expected socket line")
	}
	wantOpen := openDocsTestMustTime(t, "2026-11-30T10:00:00Z")
	wantClose := openDocsTestMustTime(t, "2026-11-30T10:01:00Z")
	if !sock.Open.Equal(wantOpen) {
		t.Fatalf("open = %v, want %v", sock.Open, wantOpen)
	}
	if !sock.Close.Equal(wantClose) {
		t.Fatalf("close = %v, want %v", sock.Close, wantClose)
	}
	// The same socket's line in the JSON form of logging.NewCloudHandler is the same socket.
	jsonLine := `{"time":"2026-11-30T10:01:00Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/ws/doc/{room}","path":"/ws/doc/doc-a","caller_kind":"user","caller":"person-1","status":101,"elapsed_ms":60000}`
	fromJSON, ok, err := openDocsParseAccessLine("2026-11-30T10:01:00.1Z", "dispatch-pod-a", jsonLine)
	if err != nil || !ok {
		t.Fatalf("parse the JSON access line: ok %v, %v", ok, err)
	}
	if fromJSON != sock {
		t.Fatalf("the JSON line gives %+v, the text line %+v", fromJSON, sock)
	}

	cases := []struct {
		name string
		at   string
		want int
	}{
		{name: "before open", at: "2026-11-30T09:59:59.999Z", want: 0},
		{name: "at open counts", at: "2026-11-30T10:00:00Z", want: 1},
		{name: "inside span", at: "2026-11-30T10:00:45Z", want: 1},
		{name: "at close does not count", at: "2026-11-30T10:01:00Z", want: 0},
		{name: "after close", at: "2026-11-30T10:01:15Z", want: 0},
	}
	times := make([]time.Time, len(cases))
	for i, tc := range cases {
		times[i] = openDocsTestMustTime(t, tc.at)
	}
	got := openDocsCountAtTimes([]openDocsSocket{sock}, times)
	for i, tc := range cases {
		if got[i] != tc.want {
			t.Errorf("%s (%s): count = %d, want %d", tc.name, tc.at, got[i], tc.want)
		}
	}
}

func TestOpenDocsCountsADocumentOnceAcrossProcesses(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	client := &openDocsLoggingClient{API: srv.URL, Pace: 0}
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
		t.Fatalf("read logging fixture: %v", err)
	}
	if len(res.Sockets) != 68 {
		t.Fatalf("sockets = %d, want 68", len(res.Sockets))
	}

	// Isolate one room present on both dispatch-pod-a and dispatch-pod-b at 2026-11-30T23:13:15Z.
	const sharedRoom = "1a6c0ef6-148f-467e-8c56-c8d655187033"
	var shared []openDocsSocket
	pods := map[string]bool{}
	at := openDocsTestMustTime(t, "2026-11-30T23:13:15Z")
	for _, s := range res.Sockets {
		if s.Room == sharedRoom && !at.Before(s.Open) && at.Before(s.Close) {
			shared = append(shared, s)
			pods[s.Pod] = true
		}
	}
	if len(pods) < 2 {
		t.Fatalf("expected room %s open on at least 2 pods at %s, got pods %v", sharedRoom, at, pods)
	}

	_, peak := openDocsAnalyzeDay(shared, openDocsTestMustTime(t, "2026-11-30T23:13:00Z"), openDocsTestMustTime(t, "2026-11-30T23:14:00Z"), 15*time.Second)
	if peak.Documents != 1 {
		t.Errorf("documents = %d, want 1 (counted once across %d pods)", peak.Documents, len(pods))
	}
	if peak.ByProcess.Count != len(pods) {
		t.Errorf("by_process.count = %d, want %d", peak.ByProcess.Count, len(pods))
	}
	if peak.Sockets != len(shared) {
		t.Errorf("sockets = %d, want %d", peak.Sockets, len(shared))
	}
}

// TestOpenDocsReadsTheLoggingEntriesOfEitherForm: Cloud Logging holds a text line of an earlier
// build as its entry's textPayload and a JSON line of this one as its jsonPayload
// (logging-forms-ws-doc.json: the first entry of logging-prod-ws-doc.json as captured, and its
// second with that line's fields as the jsonPayload logging.NewCloudHandler's line gives), and the
// read takes a socket of each.
func TestOpenDocsReadsTheLoggingEntriesOfEitherForm(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-forms-ws-doc.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	client := &openDocsLoggingClient{API: srv.URL, Pace: 0}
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
		t.Fatalf("read logging fixture: %v", err)
	}
	if len(res.Sockets) != 2 {
		t.Fatalf("sockets = %d, want the text entry's and the JSON entry's: %+v", len(res.Sockets), res.Sockets)
	}
	closed := openDocsTestMustTime(t, "2026-11-30T23:13:00.126Z")
	want := openDocsSocket{
		Timestamp: openDocsTestMustTime(t, "2026-11-30T23:13:00.126429336Z"),
		Pod:       "dispatch-pod-a",
		Room:      "490fe638-da20-4710-bcf8-977d6062ada9",
		Status:    http.StatusSwitchingProtocols,
		ElapsedMS: 58517,
		Caller:    "person-1",
		HasCaller: true,
		Open:      closed.Add(-58517 * time.Millisecond),
		Close:     closed,
	}
	if res.Sockets[0].Room != "252a131a-7989-4c88-bb7a-c40f95917c81" || res.Sockets[1] != want {
		t.Errorf("sockets %+v, want the text entry's room 252a131a-7989-4c88-bb7a-c40f95917c81, then %+v", res.Sockets, want)
	}
}

func TestOpenDocsIgnoresRefusedUpgrades(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-refused.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer srv.Close()

	client := &openDocsLoggingClient{API: srv.URL, Pace: 0, KeepLines: true}
	res, err := client.read(context.Background(), openDocsLogReadParams{
		Project: "example-project",
		openDocsLogFilter: openDocsLogFilter{
			Namespace: "dispatch",
			Container: "envoy-dispatch",
			From:      openDocsTestMustTime(t, "2026-11-30T04:00:00Z"),
			To:        openDocsTestMustTime(t, "2026-12-01T04:00:00Z"),
		},
	})
	if err != nil {
		t.Fatalf("read refused fixture: %v", err)
	}
	if len(res.Sockets) != 0 {
		t.Errorf("sockets = %d, want 0 (401 and 503 are refused upgrades)", len(res.Sockets))
	}
	if res.RefusedCount != 15 {
		t.Errorf("refused count = %d, want 15", res.RefusedCount)
	}
	if len(res.AllLines) != 15 {
		t.Errorf("all lines = %d, want 15", len(res.AllLines))
	}
}

func TestOpenDocsDropsACopiedEntry(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc.json"))
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	var page struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if len(page.Entries) == 0 {
		t.Fatalf("empty fixture")
	}
	// Feed the first entry twice through Cloud Logging.
	dupBody, err := json.Marshal(map[string]any{
		"entries": []json.RawMessage{page.Entries[0], page.Entries[0]},
	})
	if err != nil {
		t.Fatalf("marshal dup page: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(dupBody)
	}))
	defer srv.Close()

	client := &openDocsLoggingClient{API: srv.URL, Pace: 0, KeepLines: true}
	res, err := client.read(context.Background(), openDocsLogReadParams{
		Project: "example-project",
		openDocsLogFilter: openDocsLogFilter{
			Namespace: "dispatch",
			Container: "envoy-dispatch",
			From:      openDocsTestMustTime(t, "2026-11-30T23:12:00Z"),
			To:        openDocsTestMustTime(t, "2026-11-30T23:14:00Z"),
		},
	})
	if err != nil {
		t.Fatalf("read dup page: %v", err)
	}
	if len(res.Sockets) != 1 {
		t.Fatalf("logging sockets = %d, want 1", len(res.Sockets))
	}
	if res.DroppedCopies != 1 {
		t.Errorf("dropped copies = %d, want 1", res.DroppedCopies)
	}
	if len(res.AllLines) != 2 {
		t.Errorf("all lines (for -lines-out) = %d, want 2", len(res.AllLines))
	}
	_, peak := openDocsAnalyzeDay(res.Sockets, openDocsTestMustTime(t, "2026-11-30T23:12:00Z"), openDocsTestMustTime(t, "2026-11-30T23:14:00Z"), 15*time.Second)
	if peak.Documents != 1 || peak.Sockets != 1 {
		t.Errorf("peak = (%d docs, %d sockets), want (1, 1)", peak.Documents, peak.Sockets)
	}

	// Write AllLines (2 identical lines) to a gzipped extract file and read back: still 1 socket.
	gzPath := filepath.Join(t.TempDir(), "dup.jsonl.gz")
	f, err := os.Create(gzPath)
	if err != nil {
		t.Fatalf("create gz: %v", err)
	}
	gz := gzip.NewWriter(f)
	for _, l := range res.AllLines {
		b, _ := json.Marshal(l)
		_, _ = gz.Write(append(b, '\n'))
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gz: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close file: %v", err)
	}
	extractRes, err := openDocsReadLinesFile(gzPath, false)
	if err != nil {
		t.Fatalf("read extract gz: %v", err)
	}
	if len(extractRes.Sockets) != 1 {
		t.Errorf("extract sockets = %d, want 1", len(extractRes.Sockets))
	}

	// Also verify raw access-log dedup: same line of same process gives 1 socket.
	rawPath := filepath.Join(t.TempDir(), "stderr.log")
	rawLine := `time=2026-11-30T23:13:00.125Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/252a131a-7989-4c88-bb7a-c40f95917c81 caller_kind=user caller=person-1 status=101 elapsed_ms=57602`
	if err := os.WriteFile(rawPath, []byte(rawLine+"\n"+rawLine+"\n"), 0o644); err != nil {
		t.Fatalf("write raw log: %v", err)
	}
	rawRes, err := openDocsReadAccessLogs([]string{"dispatch-pod-a=" + rawPath}, false)
	if err != nil {
		t.Fatalf("read raw log: %v", err)
	}
	if len(rawRes.Sockets) != 1 {
		t.Errorf("raw log sockets = %d, want 1", len(rawRes.Sockets))
	}
}

// TestOpenDocsReadsDispatchsStderrOfEitherForm: Dispatch's own stderr holds a text line where an
// earlier build wrote it and a JSON line where this one did; each copy of a line counts once.
func TestOpenDocsReadsDispatchsStderrOfEitherForm(t *testing.T) {
	text := `time=2026-11-30T23:13:00.125Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/252a131a-7989-4c88-bb7a-c40f95917c81 caller_kind=user caller=person-1 status=101 elapsed_ms=57602`
	jsonLine := `{"time":"2026-11-30T23:13:00.126Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/ws/doc/{room}","path":"/ws/doc/490fe638-da20-4710-bcf8-977d6062ada9","caller_kind":"user","caller":"person-1","status":101,"elapsed_ms":58517}`
	other := `{"time":"2026-11-30T23:13:00.127Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/whoami","path":"/api/v1/whoami","status":200,"elapsed_ms":1}`
	path := filepath.Join(t.TempDir(), "stderr.log")
	if err := os.WriteFile(path, []byte(strings.Join([]string{text, jsonLine, other, text, jsonLine}, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write raw log: %v", err)
	}
	res, err := openDocsReadAccessLogs([]string{"dispatch-pod-a=" + path}, false)
	if err != nil {
		t.Fatalf("read raw log: %v", err)
	}
	var rooms []string
	for _, s := range res.Sockets {
		rooms = append(rooms, s.Room)
	}
	if want := []string{"252a131a-7989-4c88-bb7a-c40f95917c81", "490fe638-da20-4710-bcf8-977d6062ada9"}; !slices.Equal(rooms, want) || res.DroppedCopies != 2 {
		t.Errorf("rooms %v with %d copies dropped, want %v with 2", rooms, res.DroppedCopies, want)
	}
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

func TestOpenDocsDayReadsTheCapturedLoggingPages(t *testing.T) {
	prodRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-prod-ws-doc.json"))
	if err != nil {
		t.Fatalf("read prod fixture: %v", err)
	}
	viewRaw, err := os.ReadFile(filepath.Join("testdata", "opendocs", "logging-view-ws-doc.json"))
	if err != nil {
		t.Fatalf("read view fixture: %v", err)
	}

	const wholeView = "projects/example-project/locations/global/buckets/example-bucket/views/example-view"
	var gotResourceNames [][]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ResourceNames []string `json:"resourceNames"`
			Filter        string   `json:"filter"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		gotResourceNames = append(gotResourceNames, req.ResourceNames)
		w.Header().Set("Content-Type", "application/json")
		if len(req.ResourceNames) == 1 && req.ResourceNames[0] == wholeView {
			_, _ = w.Write(viewRaw)
			return
		}
		_, _ = w.Write(prodRaw)
	}))
	defer srv.Close()

	client := &openDocsLoggingClient{API: srv.URL, Pace: 0}
	from := openDocsTestMustTime(t, "2026-11-30T23:13:00Z")
	to := openDocsTestMustTime(t, "2026-11-30T23:15:00Z")

	prodRes, err := client.read(context.Background(), openDocsLogReadParams{
		Project: "example-project",
		openDocsLogFilter: openDocsLogFilter{
			Namespace: "dispatch",
			Container: "envoy-dispatch",
			From:      from,
			To:        to,
		},
	})
	if err != nil {
		t.Fatalf("read prod: %v", err)
	}
	viewRes, err := client.read(context.Background(), openDocsLogReadParams{
		Project: "example-project",
		View:    wholeView,
		openDocsLogFilter: openDocsLogFilter{
			Namespace: "dispatch",
			Container: "envoy-dispatch",
			From:      from,
			To:        to,
		},
	})
	if err != nil {
		t.Fatalf("read view: %v", err)
	}

	if len(gotResourceNames) != 2 {
		t.Fatalf("requests = %d, want 2", len(gotResourceNames))
	}
	if strings.Join(gotResourceNames[0], ",") != "projects/example-project" {
		t.Errorf("default resourceNames = %v, want [projects/example-project]", gotResourceNames[0])
	}
	if strings.Join(gotResourceNames[1], ",") != wholeView {
		t.Errorf("view resourceNames = %v, want [%s]", gotResourceNames[1], wholeView)
	}
	if len(prodRes.Sockets) != 68 || len(viewRes.Sockets) != 68 {
		t.Fatalf("sockets prod=%d view=%d, want 68 each", len(prodRes.Sockets), len(viewRes.Sockets))
	}
	for i := range prodRes.Sockets {
		if prodRes.Sockets[i] != viewRes.Sockets[i] {
			t.Fatalf("socket[%d] mismatch:\nprod: %+v\nview: %+v", i, prodRes.Sockets[i], viewRes.Sockets[i])
		}
	}

	// Refuse a view that does not match the whole view shape.
	if _, err := client.read(context.Background(), openDocsLogReadParams{
		Project: "example-project",
		View:    "example-view",
		openDocsLogFilter: openDocsLogFilter{
			Namespace: "dispatch",
			Container: "envoy-dispatch",
			From:      from,
			To:        to,
		},
	}); err == nil {
		t.Errorf("expected error for short view name, got nil")
	}
}
