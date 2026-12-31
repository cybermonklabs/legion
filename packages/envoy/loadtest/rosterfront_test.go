package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestRosterFrontListsOnlyAskedSessionsAndResolvesThem(t *testing.T) {
	t.Parallel()
	var refused atomic.Bool
	real := rosterFrontSession("real", time.Now().UnixMilli())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer listener-token" {
			t.Errorf("the upstream got Authorization %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("X-Listener", "kept")
		if refused.Load() {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":"refilling"}`)
			return
		}
		switch {
		case r.URL.Path == "/v1/sessions":
			rows := []listenerwire.SessionInfo{}
			if !r.URL.Query().Has("ids") || slices.Contains(strings.Split(r.URL.Query().Get("ids"), ","), "real") {
				rows = append(rows, real)
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.URL.Path == "/v1/registry/real":
			_ = json.NewEncoder(w).Encode(real)
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"no live session","state":"gone"}`)
		default:
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.Copy(w, r.Body)
		}
	}))
	defer upstream.Close()
	up, _ := url.Parse(upstream.URL)
	front := newRosterFront(up, rosterFrontPadIDs(4), 4, newLogger("test", io.Discard))
	server := httptest.NewServer(front)
	defer server.Close()
	client := dispatchenvoy.New(server.URL, dispatchenvoy.WithToken("listener-token"))
	rows, err := client.Sessions(context.Background())
	if err != nil || len(rows) != 4 {
		t.Fatalf("Dispatch's client listed %d sessions: %v", len(rows), err)
	}
	for _, id := range []string{"real", "ses-list-00000", "unknown"} {
		row, err := client.Session(context.Background(), id)
		if id == "unknown" {
			if !errors.Is(err, dispatchenvoy.ErrNotFound) {
				t.Fatalf("unknown session: %v", err)
			}
		} else if err != nil || row.SessionID != id || row.State != "live" {
			t.Fatalf("Dispatch's client read %s as %+v: %v", id, row, err)
		}
	}
	request := func(method, path, body string) (int, http.Header, []byte) {
		t.Helper()
		req, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer listener-token")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header, b
	}
	for _, query := range []string{"ids=real,ses-list-00000,unknown&include=unresponsive", "ids=real,ses-list-00000,ses-list-00000,unknown&dir=work&title=load"} {
		status, _, body := request(http.MethodGet, "/v1/sessions?"+query, "")
		var picked []dispatchenvoy.Session
		if err := json.Unmarshal(body, &picked); err != nil || status != 200 || len(picked) != 2 {
			t.Fatalf("ids= answered %d %s: %v", status, body, err)
		}
		for _, row := range picked {
			if row.SessionID != "real" && row.SessionID != "ses-list-00000" {
				t.Fatalf("ids= answered an unasked session: %+v", row)
			}
		}
	}
	status, headers, body := request(http.MethodPatch, "/unrelated?x=1&x=2", "streamed body")
	if status != 202 || string(body) != "streamed body" || headers.Get("X-Listener") != "kept" {
		t.Fatalf("unrelated route: %d %s %v", status, body, headers)
	}
	refused.Store(true)
	for _, path := range []string{"/v1/sessions", "/v1/sessions?ids=ses-list-00000", "/v1/registry/ses-list-00000"} {
		status, headers, body := request(http.MethodGet, path, "")
		if status != 503 || headers.Get("Retry-After") != "3" || string(body) != `{"error":"refilling"}` {
			t.Fatalf("refusal at %s: %d %s %v", path, status, body, headers)
		}
	}
}

func TestRosterFrontAddsNoSessionThatTheListenerLists(t *testing.T) {
	t.Parallel()
	gone := rosterFrontSession("copy-b", 1)
	gone.State = "unresponsive"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]listenerwire.SessionInfo{rosterFrontSession("registered", 1), gone})
	}))
	defer upstream.Close()
	up, _ := url.Parse(upstream.URL)
	front := newRosterFront(up, []string{"copy-a", "copy-b", "copy-c"}, rosterFrontAll, newLogger("test", io.Discard))
	for _, path := range []string{"/v1/sessions?include=unresponsive", "/v1/sessions?title=load", "/v1/sessions?ids=registered,copy-a,copy-b,copy-c"} {
		rec := httptest.NewRecorder()
		front.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil {
			t.Fatalf("%s answered %s: %v", path, rec.Body.Bytes(), err)
		}
		var ids []string
		for _, row := range rows {
			ids = append(ids, row.SessionID)
		}
		if !slices.Equal(ids, []string{"registered", "copy-b", "copy-a", "copy-c"}) || rows[1].State != "unresponsive" {
			t.Errorf("%s lists %v, copy-b %s; want each session once and copy-b as the listener lists it", path, ids, rows[1].State)
		}
	}
}

func TestRosterFrontRefreshesLastSeenAfterAMinute(t *testing.T) {
	t.Parallel()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `[]`) }))
	defer upstream.Close()
	up, _ := url.Parse(upstream.URL)
	front := newRosterFront(up, rosterFrontPadIDs(4), rosterFrontAll, newLogger("test", io.Discard))
	now := time.Unix(1_800_000_000, 0)
	front.now = func() time.Time { return now }
	read := func() []dispatchenvoy.Session {
		t.Helper()
		rec := httptest.NewRecorder()
		front.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/sessions", nil))
		var rows []dispatchenvoy.Session
		if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 4 {
			t.Fatalf("list: %s: %v", rec.Body.Bytes(), err)
		}
		return rows
	}
	before := read()
	encoded := front.encoded
	_ = read()
	if &encoded[0] != &front.encoded[0] {
		t.Fatal("the added list was encoded twice in one second")
	}
	now = now.Add(2 * time.Minute)
	for k, row := range read() {
		if age := now.UnixMilli() - row.LastSeen; age < 0 || age >= 90_000 || row.LastSeen <= before[k].LastSeen {
			t.Fatalf("last_seen is %d ms old, before %d and now %d", age, before[k].LastSeen, row.LastSeen)
		}
	}
}

func TestRosterFrontRefusesBadOptions(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"-listen", ":8783", "-upstream", "file:///tmp/listener"}, {"-listen", ":8783", "-upstream", "http://listener:9020", "-pad", "-1"}, {"-listen", ":8783", "-upstream", "http://listener:9020", "-sessions", "missing", "-pad", "3"}} {
		if _, err := rosterFrontArgs(args); err == nil {
			t.Errorf("took invalid options %v", args)
		}
	}
}
