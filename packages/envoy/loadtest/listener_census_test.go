package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

func TestTheListenerCensusCountsEachShape(t *testing.T) {
	t.Parallel()
	productionSessions := censusFixture[listenerwire.SessionInfo](t, "listener-sessions.json")
	productionInterests := censusFixture[listenerwire.InterestRow](t, "listener-interests.json")
	stackSessions := censusFixture[listenerwire.SessionInfo](t, "listener-sessions-unresponsive.json")
	stackEnded := censusFixture[listenerwire.InterestRow](t, "listener-interests-ended.json")
	stackStopped := censusFixture[listenerwire.InterestRow](t, "listener-interests-stopped.json")

	for _, tc := range []struct {
		name      string
		sessions  []listenerwire.SessionInfo
		interests []listenerwire.InterestRow
		want      listenerCounts
	}{
		{"redacted production", productionSessions, productionInterests,
			listenerCounts{LiveSessions: 3, ListedRows: 2, EndedRows: 2, Topics: 9}},
		{"stack at 03:07:19Z", stackSessions, stackEnded,
			listenerCounts{LiveSessions: 1, UnresponsiveSessions: 1, ListedRows: 2, EndedRows: 1, Topics: 9}},
		// At 04:06:21Z only c3 (the second session of the earlier listing) was still listed.
		{"stack at 04:06:21Z", stackSessions[1:], stackStopped,
			listenerCounts{LiveSessions: 1, ListedRows: 1, StoppedRows: 2, Topics: 7}},
		{"empty lists", []listenerwire.SessionInfo{}, []listenerwire.InterestRow{}, listenerCounts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := listenerCensus(tc.sessions, tc.interests)
			if err != nil || got.counts != tc.want {
				t.Fatalf("counts = %+v, error = %v; want %+v", got.counts, err, tc.want)
			}
		})
	}

	t.Run("range and new ends", func(t *testing.T) {
		var series listenerCensusSeries
		start := time.Date(2026, time.December, 3, 3, 0, 0, 0, time.UTC)
		for _, read := range []struct {
			at        time.Duration
			sessions  []listenerwire.SessionInfo
			interests []listenerwire.InterestRow
		}{
			{0, productionSessions, productionInterests},
			// One ended row persists, one disappears and b2 appears: the count of ended rows
			// stays the same but one session newly ended.
			{3 * time.Minute, stackSessions, append(stackEnded, productionInterests[2])},
			// a1 is now unlisted but already stopped; neither stopped row is a new end.
			{8 * time.Minute, stackSessions[1:], stackStopped},
		} {
			sample, err := listenerCensus(read.sessions, read.interests)
			if err != nil {
				t.Fatal(err)
			}
			series.add(start.Add(read.at), sample)
		}
		got := series.report()
		want := listenerCountRanges{
			LiveSessions: listenerCountRange{1, 3}, UnresponsiveSessions: listenerCountRange{0, 1},
			ListedRows: listenerCountRange{1, 2}, EndedRows: listenerCountRange{0, 2},
			StoppedRows: listenerCountRange{0, 2}, Topics: listenerCountRange{7, 10},
		}
		if got.Ranges != want || got.EndsPerMinute != 0.125 || got.Reads != 3 || got.Date != "2026-12-03" {
			t.Fatalf("report = %+v; want ranges %+v, 1 new end in 8 minutes, 3 reads on 2026-12-03", got, want)
		}
	})

	t.Run("unknown state", func(t *testing.T) {
		_, err := listenerCensus([]listenerwire.SessionInfo{{SessionID: "example", State: "hibernating"}}, nil)
		if err == nil || !strings.Contains(err.Error(), "hibernating") {
			t.Fatalf("error = %v; want a refusal naming hibernating", err)
		}
	})

	t.Run("whole production-sized HTTP list", func(t *testing.T) {
		const rows, size = 2197, 1681375
		row, err := json.Marshal(productionSessions[0])
		if err != nil {
			t.Fatal(err)
		}
		var body bytes.Buffer
		body.Grow(size)
		body.WriteByte('[')
		for i := range rows {
			if i != 0 {
				body.WriteByte(',')
			}
			id := fmt.Sprintf("00000123-4567-89ab-0000-%012x", i+1)
			body.Write(bytes.ReplaceAll(row, []byte(productionSessions[0].SessionID), []byte(id)))
		}
		if body.Len() >= size {
			t.Fatalf("fixture rows take %d bytes before padding; want fewer than %d", body.Len(), size)
		}
		body.WriteString(strings.Repeat(" ", size-body.Len()-1))
		body.WriteByte(']')
		server := censusHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/sessions?include=unresponsive" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(body.Bytes())
		})
		client := listenerclient.Client{URL: server.URL, HTTP: server.Client()}
		sessions, err := client.SessionList(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got, err := listenerCensus(sessions, nil)
		if err != nil || got.counts != (listenerCounts{LiveSessions: rows}) {
			t.Fatalf("counts after reading %d bytes = %+v, error = %v; want %d live sessions", body.Len(), got.counts, err, rows)
		}
	})

	for _, tc := range []struct {
		name, body, want string
	}{
		{"cut array", `[{"session_id":"example"}`, "decode"},
		{"16 MiB exactly", "[]" + strings.Repeat(" ", (16<<20)-2), "16 MiB"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := censusHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tc.body))
			})
			client := listenerclient.Client{URL: server.URL, HTTP: server.Client()}
			if _, err := client.SessionList(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("SessionList error = %v; want a refusal naming %q", err, tc.want)
			}
			if _, err := client.InterestList(t.Context()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("InterestList error = %v; want a refusal naming %q", err, tc.want)
			}
		})
	}

	t.Run("command writes only counts", func(t *testing.T) {
		const token = "listener-census-test-token"
		var calls []string
		sessionBody := readTestFixture(t, "listener-sessions-unresponsive.json")
		interestBody := readTestFixture(t, "listener-interests-ended.json")
		server := censusHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+token {
				t.Error("request is not a GET with the token file's bearer")
				http.Error(w, "unexpected request", http.StatusBadRequest)
				return
			}
			calls = append(calls, r.URL.RequestURI())
			switch r.URL.RequestURI() {
			case "/v1/sessions?include=unresponsive":
				_, _ = w.Write(sessionBody)
			case "/v1/interests/":
				_, _ = w.Write(interestBody)
			default:
				http.NotFound(w, r)
			}
		})
		tokenFile := credentialFileAt(t, "listener-token", token+"\n")
		out := filepath.Join(t.TempDir(), "census.json")
		before := time.Now().UTC().Format(time.DateOnly)
		if err := runListenerCensus([]string{"--listener", server.URL, "--token-file", tokenFile, "--reads", "2", "--every", "1ms", "--out", out}); err != nil {
			t.Fatal(err)
		}
		server.Close()
		if got, want := strings.Join(calls, " "), "/v1/sessions?include=unresponsive /v1/interests/ /v1/sessions?include=unresponsive /v1/interests/"; got != want {
			t.Errorf("listener requests = %q; want %q", got, want)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{token, stackSessions[0].SessionID, stackSessions[0].MachineID, stackSessions[0].Topics[1]} {
			if bytes.Contains(b, []byte(secret)) {
				t.Fatal("census file contains a bearer, session id, machine id or topic")
			}
		}
		var got listenerCensusReport
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		after := time.Now().UTC().Format(time.DateOnly)
		want := listenerCountRanges{
			LiveSessions: listenerCountRange{1, 1}, UnresponsiveSessions: listenerCountRange{1, 1},
			ListedRows: listenerCountRange{2, 2}, EndedRows: listenerCountRange{1, 1}, Topics: listenerCountRange{9, 9},
		}
		if got.Ranges != want || got.Reads != 2 || got.EndsPerMinute != 0 || (got.Date != before && got.Date != after) {
			t.Fatalf("report = %+v; want ranges %+v, 2 reads, no new ends and today's UTC date", got, want)
		}
	})

	t.Run("command refuses without printing bearer", func(t *testing.T) {
		const token = "listener-census-echo-token"
		server := censusHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/sessions" {
				_, _ = fmt.Fprintf(w, `[{ "state": %q }]`, r.Header.Get("Authorization"))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		})
		tokenFile := credentialFileAt(t, "listener-token", token)
		out := filepath.Join(t.TempDir(), "census.json")
		err := runListenerCensus([]string{"--listener", server.URL, "--token-file", tokenFile, "--reads", "1", "--out", out})
		if err == nil || !strings.Contains(err.Error(), "unknown session state") || strings.Contains(err.Error(), token) {
			t.Fatal("the command must refuse an unknown state without repeating the bearer")
		}
		if _, err := os.Stat(out); !os.IsNotExist(err) {
			t.Errorf("report file after failed read: stat error = %v; want file not to exist", err)
		}
	})
}

func censusFixture[T any](t *testing.T, name string) []T {
	t.Helper()
	var rows []T
	readFixtureJSON(t, filepath.Join("testdata", name), &rows)
	return rows
}

func readTestFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func readFixtureJSON(t *testing.T, path string, dst any) {
	t.Helper()
	if err := readJSONFile(path, dst); err != nil {
		t.Fatal(err)
	}
}

func censusHTTPServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(handler)
	if err := server.Listener.Close(); err != nil {
		if closeErr := listener.Close(); closeErr != nil {
			t.Error(closeErr)
		}
		t.Fatal(err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server
}
