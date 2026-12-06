package apirecord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const token = "go-recorder-fixture-token"
const sentinel = "go-recorder-body-must-not-be-kept"

func recorder(t *testing.T) string {
	t.Helper()
	temp := t.TempDir()
	for key, value := range map[string]string{
		"RUNNER_TEMP": temp, "API_RECORD_TEST": "1", "API_RECORD_TEST_CHANNEL_PID": "",
		"GITHUB_REPOSITORY": "example/project", "GITHUB_REPOSITORY_ID": "42",
		"GITHUB_WORKFLOW_REF": "example/project/.github/workflows/test.yaml@main",
		"GITHUB_EVENT_NAME":   "pull_request", "GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "1",
		"GITHUB_JOB": "test", "INPUT_JOB-WORKFLOW": ".github/workflows/test.yaml", "INPUT_MATRIX": "{}",
		"INPUT_PROVIDER": "", "INPUT_SERVICE-ACCOUNT": "", "INPUT_TABLE": "",
		"INPUT_GITHUB-TOKEN": token, "GH_TOKEN": "", "GITHUB_TOKEN": "", "NODE_OPTIONS": "",
	} {
		t.Setenv(key, value)
	}
	filename, err := filepath.Abs("../../../../.github/actions/api-record/recorder.cjs")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "-e", `require(process.argv[1]).openJob({startUploader:false})`, filename)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("open recorder: %v: %s", err, output)
	}
	return filepath.Join(temp, "api-record")
}

func observations(t *testing.T, dir, kind string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "journal.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row["kind"] == kind {
			rows = append(rows, row)
		}
	}
	return rows
}

func localTransport(t *testing.T, server *httptest.Server) *http.Transport {
	t.Helper()
	base := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}}
	t.Cleanup(base.CloseIdleConnections)
	return base
}

func TestEachRequestThroughTheTransportIsRecorded(t *testing.T) {
	dir := recorder(t)
	type request struct{ method, host, uri, body, auth string }
	var trace []request
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		// This independent upstream has accepted the send: its start must already exist.
		if got := len(observations(t, dir, "request_start")); got != len(trace)+1 {
			t.Errorf("upstream sees %d starts before send %d", got, len(trace)+1)
		}
		trace = append(trace, request{r.Method, r.Host, r.URL.RequestURI(), string(body), r.Header.Get("Authorization")})
		for key, value := range map[string]string{"Resource": "core", "Limit": "15000", "Remaining": "14999", "Used": "1", "Reset": "1800000000"} {
			w.Header().Set("X-RateLimit-"+key, value)
		}
		w.Header().Set("X-Unsafe", token)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, sentinel)
	}))
	defer server.Close()
	client := &http.Client{Transport: New(localTransport(t, server))}
	for _, host := range []string{"api.github.com", "uploads.github.com"} {
		req, err := http.NewRequest(http.MethodPost, "http://"+host+"/repos/acme/repo/releases?private=value", strings.NewReader(sentinel))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil || string(body) != sentinel || resp.StatusCode != 201 || resp.Header.Get("X-Unsafe") != token {
			t.Fatalf("response changed: status %d, body %q, error %v", resp.StatusCode, body, readErr)
		}
		if req.URL.Host != host || req.Header.Get("Authorization") != "Bearer "+token {
			t.Fatal("request changed")
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(trace) != 2 {
		t.Fatalf("trace = %v", trace)
	}
	for i, host := range []string{"api.github.com", "uploads.github.com"} {
		if trace[i] != (request{"POST", host, "/repos/acme/repo/releases?private=value", sentinel, "Bearer " + token}) {
			t.Fatalf("upstream request changed: %+v", trace[i])
		}
	}
	rows := observations(t, dir, "response")
	if len(rows) != len(trace) {
		t.Fatalf("responses = %d, trace = %d", len(rows), len(trace))
	}
	for _, row := range rows {
		for key, want := range map[string]string{"client": "go", "status": "201", "rate_resource": "core", "rate_limit": "15000", "rate_remaining": "14999", "rate_used": "1", "rate_reset": "1800000000", "budget_owner_kind": "actions_repository", "budget_owner_id": "42", "route": "/repos/{owner}/{repo}/releases"} {
			if row[key] != want {
				t.Errorf("%s = %v, want %s", key, row[key], want)
			}
		}
	}
	if err := filepath.WalkDir(dir, func(filename string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && (strings.HasSuffix(filename, ".jsonl") || strings.HasSuffix(filename, ".json")) {
			data, readErr := os.ReadFile(filename)
			if readErr != nil {
				t.Error(readErr)
			}
			for _, value := range []string{token, sentinel, "private=value", "X-Unsafe"} {
				if strings.Contains(string(data), value) {
					t.Errorf("recorder kept %q", value)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTransportFailuresKeepTheirStartAndAnErrorResponse(t *testing.T) {
	dir := recorder(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer server.Close()
	req, _ := http.NewRequest(http.MethodPost, "http://api.github.com/repos/acme/repo/releases", nil)
	resp, err := New(localTransport(t, server)).RoundTrip(req)
	if err == nil || resp != nil {
		t.Fatalf("RoundTrip = %v, %v; want original transport error", resp, err)
	}
	starts, answers := observations(t, dir, "request_start"), observations(t, dir, "response")
	if len(starts) != 1 || len(answers) != 1 || answers[0]["status"] != nil || answers[0]["response_at"] != nil {
		t.Fatalf("starts = %v, answers = %v", starts, answers)
	}
}

// recorderLockWait is how long recorder.cjs's withLock waits for a held sequence lock before it
// gives up: an observer that waits for the lock cannot end on its own sooner than this.
const recorderLockWait = 11 * time.Second

// A live process holds the real recorder's sequence lock at each observer boundary. The probe
// reports the recorder's first EEXIST, not just process startup, before cancellation.
func TestACancelledRequestReturnsWithoutWaitingForTheRecorderLock(t *testing.T) {
	for _, phase := range []string{"start", "response", "error"} {
		t.Run(phase, func(t *testing.T) {
			dir := recorder(t)
			lock := filepath.Join(dir, "sequence.lock")
			held := fmt.Sprintf(`{"pid":%d,"token":"apirecord-test-holder"}`, os.Getpid())
			hold := func() error { return os.WriteFile(lock, []byte(held), 0o600) }
			if phase == "start" {
				if err := hold(); err != nil {
					t.Fatal(err)
				}
			}
			var sent atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				sent.Add(1)
				if err := hold(); err != nil {
					t.Error(err)
					http.Error(w, "lock unavailable", http.StatusInternalServerError)
					return
				}
				if phase == "error" {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					_ = conn.Close()
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			base := localTransport(t, server)

			fifo := filepath.Join(dir, "observer-blocked")
			if err := syscall.Mkfifo(fifo, 0o600); err != nil {
				t.Fatal(err)
			}
			lockJSON, _ := json.Marshal(lock)
			fifoJSON, _ := json.Marshal(fifo)
			probe := filepath.Join(dir, "lock-probe.cjs")
			script := fmt.Sprintf(`const fs = require('node:fs');
const open = fs.openSync;
let announced = false;
fs.openSync = function(file, flags, ...args) {
  try { return open.call(this, file, flags, ...args); }
  catch (err) {
    if (!announced && file === %s && flags === 'wx' && err.code === 'EEXIST') {
      announced = true;
      fs.writeFileSync(%s, String(process.pid));
    }
    throw err;
  }
};
`, lockJSON, fifoJSON)
			if err := os.WriteFile(probe, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NODE_OPTIONS", "--require="+strconv.Quote(probe))
			ctx, cancel := context.WithCancel(context.Background())
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://api.github.com/repos/acme/repo/releases", nil)
			if err != nil {
				t.Fatal(err)
			}
			type result struct {
				resp *http.Response
				err  error
			}
			done, finished := make(chan result, 1), make(chan struct{})
			announced, read := make(chan string, 1), make(chan struct{})
			go func() {
				defer close(read)
				data, err := os.ReadFile(fifo)
				if err == nil {
					announced <- strings.TrimSpace(string(data))
				}
			}()
			go func() {
				defer close(finished)
				resp, err := New(base).RoundTrip(req)
				done <- result{resp, err}
			}()
			// Release the actual lock and any waiting FIFO reader even on a failed old-code
			// control, then join both goroutines before the test directory disappears.
			t.Cleanup(func() {
				cancel()
				_ = os.Remove(lock)
				if f, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
					_ = f.Close()
				}
				<-finished
				<-read
				select {
				case r := <-done:
					if r.resp != nil {
						_ = r.resp.Body.Close()
					}
				default:
				}
			})
			var pid int
			select {
			case text := <-announced:
				if pid, err = strconv.Atoi(text); err != nil {
					t.Fatalf("observer announced %q: %v", text, err)
				}
			case r := <-done:
				if r.resp != nil {
					_ = r.resp.Body.Close()
				}
				t.Fatalf("RoundTrip returned before the recorder waited for its lock: %v", r.err)
			}
			cancel()
			var r result
			select {
			case r = <-done:
			case <-time.After(recorderLockWait):
				t.Fatalf("RoundTrip still waits for the held recorder lock %s after its request was cancelled", recorderLockWait)
			}
			if r.resp != nil {
				t.Cleanup(func() { _ = r.resp.Body.Close() })
			}
			wantSent := int32(1)
			switch phase {
			case "start":
				wantSent = 0
				if r.resp != nil || !errors.Is(r.err, context.Canceled) {
					t.Fatalf("RoundTrip = %v, %v; want context.Canceled before send", r.resp, r.err)
				}
			case "response":
				if r.err != nil || r.resp == nil || r.resp.StatusCode != http.StatusNoContent {
					t.Fatalf("RoundTrip = %v, %v; want the original 204 response", r.resp, r.err)
				}
			case "error":
				if r.resp != nil || r.err == nil || errors.Is(r.err, context.Canceled) {
					t.Fatalf("RoundTrip = %v, %v; want the original upstream error", r.resp, r.err)
				}
			}
			if got := sent.Load(); got != wantSent {
				t.Fatalf("upstream received %d requests, want %d", got, wantSent)
			}
			if text, err := os.ReadFile(lock); err != nil || string(text) != held {
				t.Fatalf("lock = %q, %v; RoundTrip must return while the test still holds it", text, err)
			}
			if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("observer %d is still running after RoundTrip returned: %v", pid, err)
			}
			if starts := observations(t, dir, "request_start"); len(starts) != int(wantSent) {
				t.Fatalf("starts = %v; want %d before cancellation", starts, wantSent)
			}
			if answers := observations(t, dir, "response"); len(answers) != 0 {
				t.Fatalf("terminal observer wrote through a held lock: %v", answers)
			}
		})
	}
}

func TestNonAPIHostsAndAnUnreadyRecorderPassThrough(t *testing.T) {
	dir := recorder(t)
	var count atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		_, _ = fmt.Fprint(w, r.URL.Path)
	}))
	defer server.Close()
	client := &http.Client{Transport: New(localTransport(t, server))}
	for _, target := range []string{server.URL + "/asset", "http://api.github.com/rate_limit"} {
		if strings.Contains(target, "api.github.com") {
			if err := os.Remove(filepath.Join(dir, "ready")); err != nil {
				t.Fatal(err)
			}
		}
		resp, err := client.Get(target)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if count.Load() != 2 || len(observations(t, dir, "request_start")) != 0 {
		t.Fatalf("trace = %d requests; bypass produced a record", count.Load())
	}
}
