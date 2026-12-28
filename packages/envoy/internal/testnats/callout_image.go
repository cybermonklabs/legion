//go:build natslive

package testnats

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

var imageServerAddress = regexp.MustCompile(`Listening for client connections on (127\.0\.0\.1:\d+)`)

// StartHubImageServerWithCallout runs the nats-server extracted from the hub image on loopback.
func StartHubImageServerWithCallout(t testing.TB, keys CalloutKeys, static ...StaticUser) string {
	t.Helper()
	t.Logf("candidate_revision=%s", testcheckout.Revision(buildversion.String()))
	const variable = "TESTNATS_HUB_IMAGE_SERVER"
	binary := os.Getenv(variable)
	if binary == "" {
		t.Fatalf("%s names no nats-server extracted from the hub image; run this test with Bazel", variable)
	}
	if !filepath.IsAbs(binary) {
		if root := os.Getenv("TEST_SRCDIR"); root != "" {
			binary = filepath.Join(root, filepath.FromSlash(binary))
		} else {
			t.Fatalf("%s names a relative path without TEST_SRCDIR: %q", variable, binary)
		}
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "nats.conf")
	if err := os.WriteFile(config, []byte(CalloutConfig(keys, static...)), 0o600); err != nil {
		t.Fatal(err)
	}
	process := cmdtest.Start(t, "the pinned hub image's nats-server", exec.Command(
		binary, "-c", config, "-a", "127.0.0.1", "-p", "-1", "-js", "-sd", filepath.Join(dir, "store"),
	))
	process.WaitForOutput(t, "Server is ready")
	output := process.Output.String()
	address := imageServerAddress.FindStringSubmatch(output)
	if len(address) != 2 {
		t.Fatalf("the hub image server did not announce a loopback listener:\n%s", output)
	}
	url := "nats://" + address[1]
	requireReplacedRelease(t, "the nats-server at "+binary, url)
	awaitSeed(t, url, keys.ServiceSeed)
	return url
}
