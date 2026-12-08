package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestFirstPassingSeaweedCheckRecordsOneStart(t *testing.T) {
	// Not parallel: check reads the process environment, as the service health command does.
	launcher, err := filepath.Abs("../../../bazel/seaweedfs/weed_server.sh")
	if err != nil {
		t.Fatal(err)
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	truePath, err = filepath.Abs(truePath)
	if err != nil {
		t.Fatal(err)
	}
	type handoff struct {
		pid            int
		began, started int64
	}
	type part struct {
		Service string  `json:"service"`
		Part    string  `json:"part"`
		Seconds float64 `json:"seconds"`
		PID     int     `json:"pid"`
	}
	read := func(t *testing.T, path string) []byte {
		t.Helper()
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	absent := func(t *testing.T, path string) {
		t.Helper()
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: stat = %v, want no file", path, err)
		}
	}
	launch := func(t *testing.T, tmp string) handoff {
		t.Helper()
		// Run the real launcher's preparation/reset and exec handoff, with true as its
		// short-lived exec target. The HTTP listener below exercises check independently;
		// capture-readiness.sh exercises this launcher with the actual pinned weed.
		command := exec.CommandContext(t.Context(), "bash", launcher)
		command.Env = append(os.Environ(),
			"RUNFILES_DIR="+filepath.Dir(truePath), "WEED="+filepath.Base(truePath),
			"SOCKETS="+tmp, "LOG="+filepath.Join(tmp, "launcher.log"))
		command.WaitDelay = 10 * time.Second
		before := time.Now().UnixMicro()
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("launcher: %v\n%s", err, output)
		}
		after := time.Now().UnixMicro()
		var got handoff
		if n, err := fmt.Sscan(string(read(t, filepath.Join(tmp, "seaweedfs.started"))), &got.pid, &got.began, &got.started); err != nil || n != 3 {
			t.Fatalf("read launcher handoff: %d fields, %v", n, err)
		}
		if got.pid != command.Process.Pid || got.began < before || got.started < got.began || got.started > after {
			t.Fatalf("handoff = %+v, want pid %d and preparation/exec boundaries within [%d, %d]", got, command.Process.Pid, before, after)
		}
		absent(t, filepath.Join(tmp, "seaweedfs.timed"))
		absent(t, filepath.Join(tmp, "seaweedfs.timing-error"))
		return got
	}
	pair := func(t *testing.T, text []byte, start handoff, before, after time.Time) {
		t.Helper()
		lines := bytes.Split(bytes.TrimSpace(text), []byte{'\n'})
		if len(lines) != 2 {
			t.Fatalf("timing has %d lines, want one complete pair:\n%s", len(lines), text)
		}
		var got [2]part
		for i, line := range lines {
			if err := json.Unmarshal(line, &got[i]); err != nil {
				t.Fatal(err)
			}
			if got[i].Service != "seaweedfs" || got[i].PID != start.pid {
				t.Fatalf("part %d = %+v, want service seaweedfs, pid %d", i, got[i], start.pid)
			}
		}
		started := time.UnixMicro(start.started)
		if got[0].Part != "process-start" || got[0].Seconds != started.Sub(time.UnixMicro(start.began)).Seconds() {
			t.Fatalf("start part = %+v, does not match the preparation/exec handoff %+v", got[0], start)
		}
		if got[1].Part != "process-ready" || got[1].Seconds < before.Sub(started).Seconds() || got[1].Seconds > after.Sub(started).Seconds() {
			t.Fatalf("ready part = %+v, want readiness after exec within [%v, %v]", got[1], before, after)
		}
	}

	for _, status := range []int{http.StatusOK, http.StatusNoContent} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			tmp, outputs := t.TempDir(), t.TempDir()
			t.Setenv("TEST_TMPDIR", tmp)
			t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
			cluster := filepath.Join(tmp, "seaweedfs")
			timing := filepath.Join(outputs, "services-start.jsonl")
			first := launch(t, tmp)
			var response atomic.Int32
			response.Store(http.StatusServiceUnavailable)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(int(response.Load()))
			}))
			defer server.Close()
			port := strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
			if err := check([]string{port}); err == nil || !strings.Contains(err.Error(), "503") {
				t.Fatalf("failed health response: %v, want 503 failure", err)
			}
			absent(t, timing)
			absent(t, cluster+".timed")
			absent(t, cluster+".timing-error")

			response.Store(int32(status))
			before := time.Now()
			if err := check([]string{port}); err != nil {
				t.Fatalf("first passing check: %v", err)
			}
			after := time.Now()
			text := read(t, timing)
			pair(t, text, first, before, after)
			if err := check([]string{port}); err != nil {
				t.Fatalf("repeated passing check: %v", err)
			}
			if got := read(t, timing); !bytes.Equal(got, text) {
				t.Fatalf("recheck changed the first pair:\n%s", got)
			}

			// A restart must clear both old result markers, but keep the old output pair.
			if err := os.WriteFile(cluster+".timing-error", []byte("old start failed"), 0o600); err != nil {
				t.Fatal(err)
			}
			restarted := launch(t, tmp)
			if restarted.pid == first.pid {
				t.Fatalf("restart kept the old pid %d", first.pid)
			}
			before = time.Now()
			if err := check([]string{port}); err != nil {
				t.Fatalf("restarted process's check: %v", err)
			}
			after = time.Now()
			got := read(t, timing)
			if !bytes.HasPrefix(got, text) {
				t.Fatalf("restart changed the old pair:\n%s", got)
			}
			pair(t, got[len(text):], restarted, before, after)
			if err := check([]string{port}); err != nil {
				t.Fatalf("restarted process's repeated check: %v", err)
			}
			if repeated := read(t, timing); !bytes.Equal(repeated, got) {
				t.Fatalf("restart recheck duplicated a pair:\n%s", repeated)
			}
		})
	}

	t.Run("timing write failure persists until restart", func(t *testing.T) {
		tmp, outputs := t.TempDir(), t.TempDir()
		t.Setenv("TEST_TMPDIR", tmp)
		t.Setenv("TEST_UNDECLARED_OUTPUTS_DIR", outputs)
		cluster := filepath.Join(tmp, "seaweedfs")
		timing := filepath.Join(outputs, "services-start.jsonl")
		launch(t, tmp)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()
		port := strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port)
		// A directory in place of the output file refuses append even as root.
		if err := os.Mkdir(timing, 0o700); err != nil {
			t.Fatal(err)
		}
		appendErr := check([]string{port})
		if appendErr == nil {
			t.Fatal("check passed although its timing append failed")
		}
		failure := read(t, cluster+".timing-error")
		absent(t, cluster+".timed")
		if err := os.Remove(timing); err != nil {
			t.Fatal(err)
		}
		if err := check([]string{port}); err == nil || !strings.Contains(err.Error(), appendErr.Error()) {
			t.Fatalf("retry after repairing output: %v, want the earlier append failure", err)
		}
		absent(t, timing)
		absent(t, cluster+".timed")
		if got := read(t, cluster+".timing-error"); !bytes.Equal(got, failure) {
			t.Fatalf("retry replaced the original failure: %q", got)
		}
		restarted := launch(t, tmp)
		before := time.Now()
		if err := check([]string{port}); err != nil {
			t.Fatalf("new start inherited the earlier append failure: %v", err)
		}
		pair(t, read(t, timing), restarted, before, time.Now())
	})
}
