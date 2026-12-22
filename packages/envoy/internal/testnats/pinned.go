package testnats

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// PinnedRelease names a server executable declared by Bazel's nats_servers tool.
type PinnedRelease string

const (
	PinnedLegacy PinnedRelease = "TESTNATS_SERVER_2_10_29"
	PinnedHub    PinnedRelease = "TESTNATS_SERVER_2_15_4"
)

var pinnedClientAddress = regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`)

// StartPinnedConfig starts the selected nats-server executable with config and the supplied
// arguments. It keeps the JetStream store in the test's directory and binds a kernel-assigned
// loopback port. The test end stops the process. The returned URL has answered an unauthenticated
// client, admitting it when anonymous is true and refusing it otherwise.
func StartPinnedConfig(t testing.TB, release PinnedRelease, config string, serverArgs []string, anonymous bool) (*cmdtest.Process, string) {
	t.Helper()
	server, uri := StartPinned(t, release, config, serverArgs)
	awaitAuth(t, uri, anonymous)
	return server, uri
}

// StartPinned waits for the server to listen, without trying to authenticate. For callout tests,
// the test must connect its authorization service before clients can be admitted.
func StartPinned(t testing.TB, release PinnedRelease, config string, serverArgs []string) (*cmdtest.Process, string) {
	t.Helper()
	binary := os.Getenv(string(release))
	if !filepath.IsAbs(binary) {
		t.Fatalf("%s must name the absolute path of the pinned nats-server", release)
	}
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write nats-server configuration: %v", err)
	}
	args := append([]string{"-c", configPath}, serverArgs...)
	args = append(args, "-a", "127.0.0.1", "-p", "-1", "-sd", dir)
	server := cmdtest.Start(t, string(release), exec.Command(binary, args...))
	server.WaitForOutput(t, "Server is ready")
	output := server.Output.String()
	address := pinnedClientAddress.FindStringSubmatch(output)
	if address == nil {
		t.Fatalf("the NATS server reported no loopback client address:\n%s", output)
	}
	return server, "nats://" + address[1]
}
