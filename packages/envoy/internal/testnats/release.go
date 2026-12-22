package testnats

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// ReleaseOptions sets the optional inputs of StartRelease. StoreDir is empty for a new store;
// give the same directory to a second server to reopen the first server's JetStream data.
type ReleaseOptions struct {
	StoreDir string
	Monitor  bool
}

// ReleaseServer is a pinned nats-server process and its kernel-assigned loopback endpoints.
type ReleaseServer struct {
	*cmdtest.Process
	URL        string
	MonitorURL string
}

var (
	releaseClientAddr  = regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`)
	releaseMonitorAddr = regexp.MustCompile(`Starting http monitor on (127\.0\.0\.1:\d+)`)
)

// StartRelease runs the pinned server declared by the test's Bazel target. It waits for the
// server's readiness notice without making a client connection, so it can start a callout hub
// before its authorization service connects.
func StartRelease(t testing.TB, config string, opts ReleaseOptions) *ReleaseServer {
	t.Helper()
	return startRelease(t, "TESTNATS_SERVER_2_15_4", config, opts)
}

// StartLegacyRelease runs the pinned 2.10.29 server for compatibility tests.
func StartLegacyRelease(t testing.TB) *ReleaseServer {
	t.Helper()
	return startRelease(t, "TESTNATS_SERVER_2_10_29", "", ReleaseOptions{})
}

func startRelease(t testing.TB, variable, config string, opts ReleaseOptions) *ReleaseServer {
	t.Helper()
	binary := os.Getenv(variable)
	if binary == "" {
		t.Fatalf("%s must name the pinned nats-server", variable)
	}
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write the NATS config: %v", err)
	}
	store := opts.StoreDir
	if store == "" {
		store = filepath.Join(dir, "store")
	}
	args := []string{"-c", configPath, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", store}
	if opts.Monitor {
		args = append(args, "-m", "-1")
	}
	process := cmdtest.Start(t, "the pinned NATS server", exec.Command(binary, args...))
	process.WaitForOutput(t, "Server is ready")
	log := process.Output.String()
	address := releaseClientAddr.FindStringSubmatch(log)
	if address == nil {
		t.Fatalf("the NATS server reported no loopback client address:\n%s", log)
	}
	server := &ReleaseServer{Process: process, URL: "nats://" + address[1]}
	if opts.Monitor {
		monitor := releaseMonitorAddr.FindStringSubmatch(log)
		if monitor == nil {
			t.Fatalf("the NATS server reported no monitor address:\n%s", log)
		}
		server.MonitorURL = "http://" + monitor[1]
	}
	return server
}

// StartReleaseConfig also checks that a client with no credential is admitted or refused as
// configured. A callout whose service is not connected yet must use StartRelease instead.
func StartReleaseConfig(t testing.TB, config string, anonymous bool) (*ReleaseServer, string) {
	t.Helper()
	server := StartRelease(t, config, ReleaseOptions{})
	awaitAuth(t, server.URL, anonymous)
	return server, server.URL
}
