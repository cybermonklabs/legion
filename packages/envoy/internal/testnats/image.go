//go:build natslive

package testnats

import (
	"net"
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/testbridge"
	"github.com/sjawhar/envoy/testcheckout"
)

const hubImageLoaded = "LEGION_TEST_NATS_HUB_IMAGE"

// StartHubImage runs HubImage's server on config, with JetStream, and answers its URL on Docker's
// default bridge, where the container publishes no port. It logs the tested checkout's revision
// first, so that the log of a refused or failed start names it too.
func StartHubImage(t testing.TB, config string) string {
	t.Helper()
	t.Logf("candidate_revision=%s", testcheckout.Revision(buildversion.String()))
	image := loadedHubImage(t)
	testbridge.RequireReaperOff(t)
	const configPath = "/etc/nats/nats-server.conf"
	ctx, ready := Context(t), left(t)
	hub, err := tcnats.Run(ctx, image,
		testcontainers.WithCmd("-c", configPath, "-js"),
		testcontainers.WithFiles(testcontainers.ContainerFile{Reader: strings.NewReader(config), ContainerFilePath: configPath, FileMode: 0o644}),
		testcontainers.WithHostConfigModifier(func(host *container.HostConfig) {
			host.NanoCPUs = 1_000_000_000
			host.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	)
	testcontainers.CleanupContainer(t, hub)
	if err != nil {
		t.Fatalf("start NATS on %s: %v", image, err)
	}
	address, err := testbridge.Address(ctx, hub, testbridge.DefaultBridge)
	if err != nil {
		t.Fatalf("read the NATS container's bridge address: %v", err)
	}
	return "nats://" + net.JoinHostPort(address, "4222")
}

// loadedHubImage is the tag that a Bazel target loads for its tests, which must be the pull of
// HubImage's digest, and HubImage itself under go test.
func loadedHubImage(t testing.TB) string {
	t.Helper()
	loaded := os.Getenv(hubImageLoaded)
	if loaded == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel did not set " + hubImageLoaded + " to the tag of the image that this target loads")
		}
		return HubImage
	}
	_, digest, ok := strings.Cut(HubImage, "@sha256:")
	if !ok || len(digest) < 8 {
		t.Fatalf("HubImage is %s, which names no sha256 digest", HubImage)
	}
	if !strings.Contains(loaded, digest[:8]) {
		t.Fatalf("%s names %s, the image this target loads, and its tag lacks %s, the start of HubImage's digest: load the pull of that digest", hubImageLoaded, loaded, digest[:8])
	}
	return loaded
}
