package main

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats/cmd/natsimage/helper"
)

func TestReleaseProcessPublishesReadyEndpointsAndStops(t *testing.T) {
	const release = "2.15.4"
	if binary, err := serverOf(release); err != nil || binary == "" {
		t.Fatalf("need the pinned nats-server to test process mode: %q, %v", binary, err)
	}
	logDir := t.TempDir()
	work := t.TempDir()
	t.Setenv("TMPDIR", work)
	log, err := os.CreateTemp(logDir, "nats-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	reply, stop, err := startRelease(t.Context(), helper.StartArgs{Release: release, Log: log.Name()}, log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Error(err)
		}
	})
	entries, err := os.ReadDir(work)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one server directory: %v, %v", entries, err)
	}

	endpoint, err := url.Parse(reply.URL)
	if err != nil || endpoint.Scheme != "nats" {
		t.Fatalf("invalid client URL %q: %v", reply.URL, err)
	}
	conn, err := net.DialTimeout("tcp", endpoint.Host, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "INFO ") {
		t.Fatalf("expected NATS INFO at %s: %q, %v", endpoint.Host, line, err)
	}
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get(reply.Monitor + "/varz")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var info struct {
		Version   string          `json:"version"`
		JetStream json.RawMessage `json:"jetstream"`
	}
	if err := json.NewDecoder(response.Body).Decode(&info); err != nil || response.StatusCode != http.StatusOK || info.Version != release || len(info.JetStream) == 0 || string(info.JetStream) == "null" {
		t.Fatalf("invalid NATS monitoring response: HTTP %d, version %q, JetStream %s, %v", response.StatusCode, info.Version, info.JetStream, err)
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, entries[0].Name())); !os.IsNotExist(err) {
		t.Fatalf("server directory survived Stop: %v", err)
	}
	if next, err := net.DialTimeout("tcp", endpoint.Host, time.Second); err == nil {
		_ = next.Close()
		t.Fatal("NATS accepted another connection after Stop")
	}

	badLog, err := os.CreateTemp(logDir, "bad-nats-*")
	if err != nil {
		t.Fatal(err)
	}
	defer badLog.Close()
	_, badStop, err := startRelease(t.Context(), helper.StartArgs{Release: release, Log: badLog.Name(), Config: "not valid { ["}, badLog)
	if badStop != nil {
		_ = badStop()
	}
	if err == nil || !strings.Contains(err.Error(), "before it was ready") || !strings.Contains(err.Error(), "Parse error") {
		t.Fatalf("invalid startup did not report the server's error log: %v", err)
	}
}
