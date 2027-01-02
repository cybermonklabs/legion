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
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheListenerCensusCountsEachShape(t *testing.T) {
	t.Parallel()
	productionSessions := censusFixture[listenerwire.SessionInfo](t, "listener-sessions.json")
	stackSessions := censusFixture[listenerwire.SessionInfo](t, "listener-sessions-unresponsive.json")

	for _, tc := range []struct {
		name     string
		sessions []listenerwire.SessionInfo
		want     listenerCounts
	}{
		{"redacted production", productionSessions, listenerCounts{LiveSessions: 3, Topics: 13}},
		{"stack with an unresponsive session", stackSessions, listenerCounts{LiveSessions: 1, UnresponsiveSessions: 1, Topics: 6}},
		{"empty list", []listenerwire.SessionInfo{}, listenerCounts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := listenerCensus(tc.sessions)
			if err != nil || got != tc.want {
				t.Fatalf("counts = %+v, error = %v; want %+v", got, err, tc.want)
			}
		})
	}

	t.Run("ranges of more reads", func(t *testing.T) {
		var got listenerCensusReport
		start := time.Date(2026, time.December, 3, 23, 58, 0, 0, time.UTC)
		for i, sessions := range [][]listenerwire.SessionInfo{productionSessions, stackSessions, stackSessions[1:]} {
			counts, err := listenerCensus(sessions)
			if err != nil {
				t.Fatal(err)
			}
			got.add(start.Add(time.Duration(i)*5*time.Minute), counts)
		}
		want := listenerCensusReport{Date: "2026-12-03", Reads: 3, Ranges: listenerCountRanges{
			LiveSessions: listenerCountRange{1, 3}, UnresponsiveSessions: listenerCountRange{0, 1}, Topics: listenerCountRange{3, 13},
		}}
		if got != want {
			t.Fatalf("report = %+v; want %+v", got, want)
		}
	})

	t.Run("unknown state", func(t *testing.T) {
		_, err := listenerCensus([]listenerwire.SessionInfo{{SessionID: "example", State: "hibernating"}})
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
		client := newListenerClient(server.URL, "", server.Client())
		sessions, err := client.Sessions(t.Context(), listenerclient.SessionsQuery{Unresponsive: true})
		if err != nil {
			t.Fatal(err)
		}
		got, err := listenerCensus(sessions)
		if err != nil || got != (listenerCounts{LiveSessions: rows, Topics: rows * len(productionSessions[0].Topics)}) {
			t.Fatalf("counts after reading %d bytes = %+v, error = %v; want %d live sessions", body.Len(), got, err, rows)
		}
	})

	t.Run("one byte past 16 MiB", func(t *testing.T) {
		const want = "16777216 bytes"
		server := censusHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("[]" + strings.Repeat(" ", (16<<20)-1)))
		})
		client := newListenerClient(server.URL, "", server.Client())
		if _, err := client.Sessions(t.Context(), listenerclient.SessionsQuery{Unresponsive: true}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Sessions error = %v; want one naming %q", err, want)
		}
	})

	t.Run("command writes only counts", func(t *testing.T) {
		const token = "listener-census-test-token"
		var calls []string
		sessionBody := readTestFixture(t, "listener-sessions-unresponsive.json")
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
		if got, want := strings.Join(calls, " "), "/v1/sessions?include=unresponsive /v1/sessions?include=unresponsive"; got != want {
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
			LiveSessions: listenerCountRange{1, 1}, UnresponsiveSessions: listenerCountRange{1, 1}, Topics: listenerCountRange{6, 6},
		}
		if got.Ranges != want || got.Reads != 2 || (got.Date != before && got.Date != after) {
			t.Fatalf("report = %+v; want ranges %+v, 2 reads and today's UTC date", got, want)
		}
	})

	t.Run("command refuses without printing bearer", func(t *testing.T) {
		const token = "listener-census-echo-token"
		server := censusHTTPServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprintf(w, `[{ "state": %q }]`, r.Header.Get("Authorization"))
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
