//go:build control_s3

package files_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/tests3"
)

// The control targets of //bazel/seaweedfs:server: the S3 write and read of the repair's
// TestS3AgainstAnS3CompatibleServer (s3_server_test.go), whose Postgres backfill stays a product
// case of the existing files_test, and the c-isolation case. Both start from assignedSeaweed.

// assignedSeaweed is the target's own SeaweedFS service, read before tests3.Start or the SDK can
// name another endpoint: TESTS3_ENDPOINT names svcinit's assigned S3 port on 127.0.0.1, the timing
// file holds exactly one seaweedready process-start and process-ready pair, both of the pid that
// runs weed with that S3 port, and the first GET / of the test answers with no retry, as
// TestTheServerAcceptsBeforeTheTestStarts asks of Postgres. The running server's log is kept in
// the undeclared outputs (control-seaweedfs.log). It fails, never skips, on a missing input.
func assignedSeaweed(t *testing.T) string {
	t.Helper()
	endpoint := os.Getenv("TESTS3_ENDPOINT")
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Port() == "" {
		t.Fatalf("TESTS3_ENDPOINT %q names no S3 port on 127.0.0.1", endpoint)
	}
	var ports map[string]string
	if err := json.Unmarshal([]byte(os.Getenv("ASSIGNED_PORTS")), &ports); err != nil {
		t.Fatalf("ASSIGNED_PORTS is no JSON object of ports: %v", err)
	}
	if assigned := ports["@@//bazel/seaweedfs:server.s3"]; assigned != parsed.Port() {
		t.Fatalf("TESTS3_ENDPOINT names port %s, and svcinit assigned the S3 port %q", parsed.Port(), assigned)
	}
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if outputs == "" {
		t.Fatal("TEST_UNDECLARED_OUTPUTS_DIR is unset: Bazel keeps the server's timing lines there")
	}
	text, err := os.ReadFile(filepath.Join(outputs, "services-start.jsonl"))
	if err != nil {
		t.Fatalf("read the timing file: %v", err)
	}
	parts := map[string]int{}
	pid := 0
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		var row struct {
			Service string `json:"service"`
			Part    string `json:"part"`
			PID     int    `json:"pid"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("decode a timing line: %v", err)
		}
		if row.Service != "seaweedfs" {
			continue
		}
		parts[row.Part]++
		if row.PID <= 0 || (pid != 0 && row.PID != pid) {
			t.Fatalf("the seaweedfs timing lines name pids %d and %d, want one server", pid, row.PID)
		}
		pid = row.PID
	}
	if len(parts) != 2 || parts["process-start"] != 1 || parts["process-ready"] != 1 {
		t.Fatalf("the timing file holds the seaweedfs parts %v, want one process-start and one process-ready of seaweedready", parts)
	}
	command, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil || !bytes.Contains(command, []byte("\x00-s3.port="+parsed.Port()+"\x00")) {
		t.Fatalf("pid %d, which seaweedready timed, is no running weed on S3 port %s (%v)", pid, parsed.Port(), err)
	}
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	response, err := client.Get(endpoint + "/")
	if err != nil {
		t.Fatalf("the first GET / of the assigned S3 port, with no retry: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
		t.Fatalf("the first GET / of the assigned S3 port answered %s", response.Status)
	}
	log, err := os.ReadFile(os.Getenv("TESTS3_LOG"))
	if err != nil {
		t.Fatalf("read the running server's log: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outputs, "control-seaweedfs.log"), log, 0o600); err != nil {
		t.Fatalf("keep the running server's log: %v", err)
	}
	return endpoint
}

// The repair's S3 write and read against the target's own server.
func TestControlS3RoundTrip(t *testing.T) {
	// Not parallel: it sets environment variables for the whole process (tests3.Start).
	assigned := assignedSeaweed(t)
	const bucket = "example-files-bucket"
	if endpoint := tests3.Start(t, bucket); endpoint != assigned {
		t.Fatalf("tests3.Start answered %s, not the assigned server %s", endpoint, assigned)
	}
	ctx := context.Background()
	store, err := files.NewS3(ctx, bucket)
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	if err := store.Healthy(ctx); err != nil {
		t.Fatalf("Healthy: %v", err)
	}

	body := bytes.Repeat([]byte("seaweed "), 400_000) // 3.2 MB, past one TCP window and the SDK's buffers
	sha := files.SHA256(body)
	if err := store.Put(ctx, sha, "application/octet-stream; charset=binary", body); err != nil {
		t.Fatalf("Put: %v", err)
	}
	// Read it from the assigned service independently of the SDK's endpoint: a client that wrote to
	// another server leaves this object absent here.
	client := &http.Client{Timeout: time.Minute, Transport: &http.Transport{}}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(assigned, "/")+"/"+bucket+"/"+files.Key(sha), nil)
	if err != nil {
		t.Fatalf("assigned service request: %v", err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("read the client's object from the assigned service: %v", err)
	}
	assignedBody, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusOK || !bytes.Equal(assignedBody, body) {
		t.Fatalf("assigned service read: status %d, %d bytes, %v; want 200 and %d identical bytes",
			response.StatusCode, len(assignedBody), readErr, len(body))
	}
	t.Logf("files: independently read %d bytes from the assigned SeaweedFS service", len(assignedBody))
	if err := store.Put(ctx, sha, "application/octet-stream", body); err != nil {
		t.Fatalf("second Put of the same bytes: %v", err)
	}
	object, err := store.Get(ctx, sha)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got, err := io.ReadAll(object.Body)
	_ = object.Body.Close()
	if err != nil || object.Size != int64(len(body)) || !bytes.Equal(got, body) {
		t.Fatalf("Get read %d bytes (size %d, %v), want %d identical bytes", len(got), object.Size, err, len(body))
	}
	if _, err := store.Get(ctx, strings.Repeat("ab", 32)); !errors.Is(err, files.ErrNotFound) {
		t.Fatalf("Get of an absent hash: %v, want ErrNotFound", err)
	}
	// The server refuses a body that does not hash to the checksum the store sends with it.
	if err := store.Put(ctx, files.SHA256([]byte("other")), "text/plain", []byte("the bytes")); err == nil {
		t.Fatal("the server stored a body under a hash that is not its own")
	}
}

// The target's own SeaweedFS answers on its assigned port, and the outside host is refused under
// block-network and reached in the copy of the target without it (CONTROL_NETWORK).
func TestSeaweedNetworkIsolation(t *testing.T) {
	assignedSeaweed(t)
	const outsideHost = "api.github.com:443"
	outside, err := net.DialTimeout("tcp", outsideHost, 10*time.Second)
	if err == nil {
		_ = outside.Close()
	}
	switch network := os.Getenv("CONTROL_NETWORK"); network {
	case "blocked":
		if err == nil {
			t.Fatalf("the target under block-network reached %s", outsideHost)
		}
	case "unblocked":
		if err != nil {
			t.Fatalf("the copy without block-network did not reach %s: %v", outsideHost, err)
		}
	default:
		t.Fatalf("CONTROL_NETWORK is %q, want blocked or unblocked", network)
	}
	t.Logf("CONTROL_NETWORK=%s: the own server answered on its assigned port; the dial of %s ended with %v", os.Getenv("CONTROL_NETWORK"), outsideHost, err)
}
