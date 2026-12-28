//go:build natslive

package testnats

import (
	"cmp"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testbridge"
)

const hubImageLoaded = "LEGION_TEST_NATS_HUB_IMAGE"

// StartHubImage runs HubImage's server on config, with JetStream, and answers its URL on Docker's
// default bridge, where the container publishes no port.
func StartHubImage(t testing.TB, config string) string {
	t.Helper()
	testbridge.RequireReaperOff(t)
	const configPath = "/etc/nats/nats-server.conf"
	ctx, ready, image := Context(t), left(t), loadedHubImage()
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
		t.Fatal(err)
	}
	return "nats://" + net.JoinHostPort(address, "4222")
}

// loadedHubImage is the image that this tree builds, which a Bazel target loads for its tests, and
// HubImage under go test. //bazel/images/nats-hub:nats_hub_image_test holds the two to one digest.
func loadedHubImage() string { return cmp.Or(os.Getenv(hubImageLoaded), HubImage) }
