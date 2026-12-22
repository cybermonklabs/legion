//go:build natslive

package testnats

import (
	"os"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// LoadedHubImage returns the tag Bazel's loader gives the pinned hub image. Docker would try
// to pull the digest itself again because loading a tarball does not register a registry digest.
func LoadedHubImage(t testing.TB) string {
	t.Helper()
	const key = "LEGION_TEST_TESTNATS_HUB_IMAGE"
	tag := os.Getenv(key)
	if tag == "" {
		return HubImage
	}
	_, digest, _ := strings.Cut(HubImage, "@sha256:")
	if !strings.HasSuffix(tag, "-"+digest[:8]) {
		t.Fatalf("%s=%q does not name the loaded copy of %s", key, tag, HubImage)
	}
	return tag
}

// StartHubImage runs the NATS server's release image for a probe that executes inside the
// container. It does not publish ports on the host.
func StartHubImage(t testing.TB, config string, serverArgs []string) testcontainers.Container {
	t.Helper()
	const configPath = "/etc/nats/nats-server.conf"
	image := LoadedHubImage(t)
	ready := left(t)
	ctr, err := testcontainers.Run(t.Context(), image,
		testcontainers.WithCmd(append([]string{"-c", configPath}, serverArgs...)...),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(config),
			ContainerFilePath: configPath,
			FileMode:          0o644,
		}),
		testcontainers.WithHostConfigModifier(func(cfg *container.HostConfig) {
			cfg.NanoCPUs = 1_000_000_000
			cfg.Memory = 512 << 20
		}),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start NATS on %s: %v", image, err)
	}
	return ctr
}
