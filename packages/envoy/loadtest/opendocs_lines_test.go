package main

import (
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

// TestOpenDocsReadsTheLoggingEntriesOfEitherForm: Cloud Logging holds a text line as its entry's
// textPayload and a JSON line as its jsonPayload (logging-forms-ws-doc.json: the first entry of
// logging-prod-ws-doc.json as captured, and its second with that line's fields as the jsonPayload
// logging.NewCloudHandler's line gives), and the read takes a socket of each.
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

// TestOpenDocsReadsDispatchsStderrOfEitherForm: Dispatch's own stderr holds a text line where a
// build of the text form wrote it and a JSON line where one of the JSON form did; each copy of a
// line counts once.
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

func TestOpenDocsReportsDamagedDocumentSocketLinesInEachForm(t *testing.T) {
	textValid := `time=2026-11-30T23:13:00.125Z level=INFO msg="dispatch: request" method=GET route=/ws/doc/{room} path=/ws/doc/252a131a-7989-4c88-bb7a-c40f95917c81 caller_kind=user caller=person-1 status=101 elapsed_ms=57602`
	cloudValid := `{"time":"2026-11-30T23:13:00.126Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/ws/doc/{room}","path":"/ws/doc/490fe638-da20-4710-bcf8-977d6062ada9","caller_kind":"user","caller":"person-1","status":101,"elapsed_ms":58517}`
	cloudPayloadValid := strings.Replace(cloudValid, `"severity":"INFO",`, "", 1)
	slogJSONValid := `{"time":"2026-11-30T23:13:00.127Z","level":"INFO","msg":"dispatch: request","method":"GET","route":"/ws/doc/{room}","path":"/ws/doc/9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d","caller_kind":"user","caller":"person-1","status":101,"elapsed_ms":59000}`

	t.Run("damaged document-socket lines return an error in each form", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			damaged string
		}{
			{"text cut before level", strings.TrimPrefix(textValid, "time=2026-11-30T23:13:00.125Z ")},
			{"text unterminated quote before route", strings.Replace(textValid, "level=INFO", `level="INFO`, 1)},
			{"text stray word before route", strings.Replace(textValid, "level=INFO", "level=INFO stray", 1)},
			{"text duplicate key before route", strings.Replace(textValid, "level=INFO", "level=INFO time=2026-11-30T23:13:00.125Z", 1)},
			{"cloud JSON syntax damage before route", strings.Replace(cloudValid, `"method":"GET",`, `"method":"GET" `, 1)},
			{"cloud JSON unterminated string before route", strings.Replace(cloudValid, `"method":"GET",`, `"method":"GET,`, 1)},
			{"cloud JSON cut at end", cloudValid[:strings.Index(cloudValid, `,"elapsed_ms"`)]},
			{"cloud JSON duplicate route key", strings.Replace(cloudValid, `"path":`, `"route":"/ws/doc/{room}","path":`, 1)},
			{"cloud payload syntax damage before route", strings.Replace(cloudPayloadValid, `"method":"GET",`, `"method":"GET" `, 1)},
			{"slog JSON syntax damage before route", strings.Replace(slogJSONValid, `"method":"GET",`, `"method":"GET" `, 1)},
			{"slog JSON unterminated string before route", strings.Replace(slogJSONValid, `"method":"GET",`, `"method":"GET,`, 1)},
			{"slog JSON cut at end", slogJSONValid[:strings.Index(slogJSONValid, `,"elapsed_ms"`)]},
			{"slog JSON duplicate route key", strings.Replace(slogJSONValid, `"path":`, `"route":"/ws/doc/{room}","path":`, 1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, ok, err := openDocsParseAccessLine("", "dispatch-pod-a", tc.damaged)
				if err == nil {
					t.Errorf("openDocsParseAccessLine returned ok=%t, err=nil for %s; want non-nil error", ok, tc.damaged)
				}
				path := filepath.Join(t.TempDir(), "stderr.log")
				if writeErr := os.WriteFile(path, []byte(textValid+"\n"+tc.damaged+"\n"), 0o644); writeErr != nil {
					t.Fatal(writeErr)
				}
				if _, readErr := openDocsReadAccessLogs([]string{"dispatch-pod-a=" + path}, false); readErr == nil {
					t.Errorf("openDocsReadAccessLogs returned nil error for %s", tc.damaged)
				}
			})
		}
	})

	t.Run("valid forms and unrelated lines pass cleanly", func(t *testing.T) {
		otherText := `time=2026-11-30T23:13:00.128Z level=INFO msg="dispatch: request" method=GET route=/api/v1/whoami path=/api/v1/whoami status=200 elapsed_ms=1`
		otherCloud := `{"time":"2026-11-30T23:13:00.128Z","severity":"INFO","message":"dispatch: request","method":"GET","route":"/api/v1/whoami","path":"/api/v1/whoami","status":200,"elapsed_ms":1}`
		otherSlog := `{"time":"2026-11-30T23:13:00.128Z","level":"INFO","msg":"dispatch: request","method":"GET","route":"/api/v1/whoami","path":"/api/v1/whoami","status":200,"elapsed_ms":1}`
		noteText := `time=2026-11-30T23:13:00.129Z level=INFO msg="dispatch: note" detail="about /ws/doc/{room}"`
		noteCloud := `{"time":"2026-11-30T23:13:00.129Z","severity":"INFO","message":"dispatch: note","detail":"about /ws/doc/{room}"}`
		damagedOtherCloud := otherCloud[:strings.Index(otherCloud, `,"elapsed_ms"`)]
		plain := "gc 1 @0.010s 0%: 0.01+0.1+0.01 ms clock"

		for _, line := range []string{otherText, otherCloud, otherSlog, noteText, noteCloud, damagedOtherCloud, plain} {
			if _, ok, err := openDocsParseAccessLine("", "dispatch-pod-a", line); ok || err != nil {
				t.Errorf("openDocsParseAccessLine(%q) = ok:%t err:%v, want false, nil", line, ok, err)
			}
		}

		path := filepath.Join(t.TempDir(), "stderr.log")
		content := strings.Join([]string{
			textValid,
			cloudValid,
			slogJSONValid,
			otherText,
			otherCloud,
			otherSlog,
			noteText,
			noteCloud,
			damagedOtherCloud,
			plain,
		}, "\n") + "\n"
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := openDocsReadAccessLogs([]string{"dispatch-pod-a=" + path}, false)
		if err != nil {
			t.Fatalf("openDocsReadAccessLogs failed: %v", err)
		}
		var rooms []string
		for _, s := range res.Sockets {
			rooms = append(rooms, s.Room)
		}
		want := []string{
			"252a131a-7989-4c88-bb7a-c40f95917c81",
			"490fe638-da20-4710-bcf8-977d6062ada9",
			"9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d",
		}
		if !slices.Equal(rooms, want) {
			t.Errorf("rooms = %v, want %v", rooms, want)
		}
	})
}
