package telemetrytest

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const readerFixtureMode = "TELEMETRY_READER_CLEANUP_FIXTURE"

func TestReaderProcessCleanupOwnsTheChildBeforeReadiness(t *testing.T) {
	if mode := os.Getenv(readerFixtureMode); mode != "" {
		stopped := make(chan os.Signal, 1)
		signal.Notify(stopped, syscall.SIGTERM)
		defer signal.Stop(stopped)
		listener, err := net.Listen("tcp", os.Getenv("LEGION_READER_HTTP_ADDRESS"))
		if err != nil {
			t.Fatal(err)
		}
		server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mode != "ready" {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
		})}
		defer server.Close()
		go func() { _ = server.Serve(listener) }()
		fmt.Printf("reader-fixture-pid=%d\n", os.Getpid())
		<-stopped
		fmt.Println("reader-fixture-stopped")
		return
	}

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ready", "give-up"} {
		t.Run(mode, func(t *testing.T) {
			directory := t.TempDir()
			launcher := filepath.Join(directory, "reader")
			quoted := "'" + strings.ReplaceAll(executable, "'", "'\\''") + "'"
			script := "#!/bin/sh\n" + readerFixtureMode + "=" + mode + " exec " + quoted +
				" -test.run='^TestReaderProcessCleanupOwnsTheChildBeforeReadiness$' -test.timeout=30s\n"
			if err := testexec.WriteFile(launcher, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			logPath := filepath.Join(directory, "reader.log")
			log, err := os.Create(logPath)
			if err != nil {
				t.Fatal(err)
			}
			store := &Store{reader: readerSetup{binary: launcher, natsURL: "nats://127.0.0.1:1", log: logPath}}
			var owner testing.TB = t
			failed := make(chan string, 1)
			if mode == "give-up" {
				owner = readerGiveUpTB{T: t, log: logPath, failed: failed}
			}
			returned := make(chan struct{})
			var reader *runningReader
			go func() {
				defer close(returned)
				reader = store.startReaderProcess(owner, "unused.yaml", "127.0.0.1:1", log)
			}()
			pid := readerFixturePID(t, logPath)
			process, err := os.FindProcess(pid)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = process.Kill() })
			testwait.Receive(t, "the reader's readiness result and startup cleanup", returned)
			if mode == "ready" {
				if reader == nil {
					t.Fatal("a ready reader returned no lifecycle handle")
				}
				if err := process.Signal(syscall.Signal(0)); err != nil {
					t.Fatalf("the ready reader stopped before its owner stopped it: %v", err)
				}
				reader.stop(t)
			} else {
				message := testwait.Receive(t, "the readiness wait's give-up", failed)
				if !strings.Contains(message, "gave up waiting for the reader's HTTP server") {
					t.Fatalf("startup failed before the readiness give-up: %s", message)
				}
				if reader != nil {
					t.Fatal("a readiness give-up returned a running reader")
				}
			}
			if err := process.Signal(syscall.Signal(0)); err == nil {
				t.Error("the reader process is still alive after its startup or owner stopped")
			}
			text, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(text), "reader-fixture-stopped") {
				t.Errorf("the reader did not observe SIGTERM before cleanup returned:\n%s", text)
			}
		})
	}
}

type readerGiveUpTB struct {
	*testing.T
	log    string
	failed chan<- string
}

func (t readerGiveUpTB) Deadline() (time.Time, bool) {
	readerFixturePID(t.T, t.log)
	return time.Now().Add(-time.Second), true
}

func (t readerGiveUpTB) Fatalf(format string, args ...any) {
	t.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func readerFixturePID(t *testing.T, log string) int {
	t.Helper()
	return testwait.Until(t, "the reader fixture to report its child pid", func() (int, bool) {
		text, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(text)) {
			if value, ok := strings.CutPrefix(strings.TrimSpace(line), "reader-fixture-pid="); ok {
				pid, err := strconv.Atoi(value)
				if err != nil || pid <= 0 {
					t.Fatalf("the reader fixture reported pid %q: %v", value, err)
				}
				return pid, true
			}
		}
		return 0, false
	})
}
