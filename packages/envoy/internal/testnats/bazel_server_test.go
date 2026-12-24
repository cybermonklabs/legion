//go:build bazel

package testnats

import (
	"os"
	"testing"
)

const bazelServerURLEnv = "LEGION_TEST_NATS_URL"

// The nats-server every //bazel/nats service runs, //bazel/tools:nats_server_2_15_4, announces
// the release Envoy's go.mod requires and the start of the commit its replace names, as the stamp
// rule stamps the module's server library through MODULE.bazel's patch.
func TestTheBazelServerAnnouncesTheReplacedRelease(t *testing.T) {
	url := os.Getenv(bazelServerURLEnv)
	if url == "" {
		t.Fatalf("%s names no server: run this test as //packages/envoy/internal/testnats:testnats_bazel_test, which starts //bazel/nats:server", bazelServerURLEnv)
	}
	version, commit := replacedRelease(t)
	announcedVersion, announcedCommit := serverAnnounces(t, url)
	if announcedVersion != version || announcedCommit != commit[:7] {
		t.Errorf("the //bazel/nats server at %s announces version %q and git_commit %q in its INFO; %s requires nats-server v%s and replaces it with the fork at %s",
			url, announcedVersion, announcedCommit, envoyGoMod, version, commit)
	}
}
