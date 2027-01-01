package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestStorestateReturnsDDLTransportErrorBeforeAnotherProbe(t *testing.T) {
	t.Parallel()
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) != 1 {
			w.WriteHeader(http.StatusOK)
			return
		}
		statement, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || string(statement) != "SYSTEM SYNC DATABASE REPLICA events" {
			t.Errorf("first request = %s %q, read error = %v", r.Method, statement, err)
		}
		connection, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("drop the DDL response: %v", err)
			return
		}
		if err := connection.Close(); err != nil {
			t.Errorf("close the DDL connection: %v", err)
		}
	}))
	defer server.Close()
	client := telemetry.NewClient(server.URL, telemetrytest.Admin)
	err := settle(t.Context(), client, nil)
	t.Logf("settle error=%v requests=%d", err, requests.Load())
	if !errors.Is(err, io.EOF) || requests.Load() != 1 {
		t.Errorf("want the original transport EOF and exactly one request, got error %v after %d requests", err, requests.Load())
	}
}

func TestStorestateStartsBackoffAfterFailedProbeReturns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var probes int
		var failedAt time.Time
		err := await(t.Context(), nil, "the fixture to be ready", func(context.Context) (bool, error) {
			probes++
			if probes == 1 {
				time.Sleep(150 * time.Millisecond)
				failedAt = time.Now()
				return false, nil
			}
			got := time.Since(failedAt)
			t.Logf("retry started %s after the failed probe returned", got)
			if got != 100*time.Millisecond {
				t.Errorf("want 100ms backoff after the failed probe, got %s", got)
			}
			return true, nil
		})
		if err != nil || probes != 2 {
			t.Errorf("want success on the second probe, got error %v after %d probes", err, probes)
		}
	})
}

//nolint:paralleltest // serve and the HTTP clients share http.DefaultTransport, whose idle connections server cleanup closes.
func TestStorestateReturnsWhenClickHouseEndsDuringDDLReadiness(t *testing.T) {
	dir := t.TempDir()
	gate, launcher := filepath.Join(dir, "gate"), filepath.Join(dir, "server.sh")
	if err := syscall.Mkfifo(gate, 0o600); err != nil {
		t.Fatal(err)
	}
	signal, err := os.OpenFile(gate, os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = signal.Close() }()
	if err := os.WriteFile(launcher, []byte("read -r _ < \"$GATE\" || exit 1\necho \"stand-in server ended\"\nexit 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, "server.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	var mu sync.Mutex
	var pings int
	var statements []string
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ping" {
			mu.Lock()
			pings++
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read a statement: %v", err)
		}
		if r.Method != http.MethodPost || string(body) != "SYSTEM SYNC DATABASE REPLICA events" {
			t.Errorf("readiness request = %s %q, want the database replica sync", r.Method, body)
		}
		mu.Lock()
		statements = append(statements, string(body))
		probes := len(statements)
		mu.Unlock()
		w.Header().Set("X-ClickHouse-Exception-Code", "159")
		http.Error(w, "the events database is not ready", http.StatusInternalServerError)
		if probes == 2 {
			if _, err := signal.Write([]byte("end\n")); err != nil {
				t.Errorf("end the stand-in server: %v", err)
			}
		}
	}))
	defer endpoint.Close()
	admin := telemetry.NewClient(endpoint.URL, telemetrytest.Admin)
	ctx := testwait.Context(t)
	err = serve(launcher, []string{"PATH=/usr/bin:/bin", "GATE=" + gate}, log, endpoint.URL, func(ended <-chan error) error {
		return settle(ctx, admin, ended)
	})
	mu.Lock()
	defer mu.Unlock()
	t.Logf("pings=%d statements=%q error=%v", pings, statements, err)
	const want = "ClickHouse ended while waiting for the events database to take DDL after its restart: exit status 7"
	if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "stand-in server ended") {
		t.Fatalf("serve returned %v, want %q with the server's log", err, want)
	}
	if pings == 0 || len(statements) < 2 {
		t.Fatalf("the server ended before settlement observed pending DDL: %d pings, %d statements", pings, len(statements))
	}
	for _, statement := range statements {
		if statement != "SYSTEM SYNC DATABASE REPLICA events" {
			t.Fatalf("settlement ran %q after its wait failed", statement)
		}
	}
}

//nolint:paralleltest // awaitServer and serve share http.DefaultTransport, whose idle connections server cleanup closes.
func TestStorestateRetriesStartupTransportErrorsAndHTTPFailures(t *testing.T) {
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/ping" {
			t.Errorf("startup request = %s %s, want GET /ping", r.Method, r.URL.Path)
		}
		switch requests.Add(1) {
		case 1:
			connection, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("drop the first ping response: %v", err)
				return
			}
			if err := connection.Close(); err != nil {
				t.Errorf("close the first ping connection: %v", err)
			}
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()
	if err := awaitServer(server.URL, nil); err != nil {
		t.Fatalf("startup did not recover after a transport EOF and HTTP 503: %v", err)
	}
	if got := requests.Load(); got != 3 {
		t.Fatalf("startup sent %d requests, want a dropped response, HTTP 503, then HTTP 200", got)
	}
}
