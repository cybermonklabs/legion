//go:build natslive

package testnats

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testbridge"
)

const imageClientPort = "4222"

const imageConfigPath = "/etc/nats/nats-server.conf"

func startImage(t testing.TB, image, config string, serverArgs []string) string {
	t.Helper()
	testbridge.RequireReaperOff(t)
	ctx := context.Background()
	ready := left(t)
	ctr, err := tcnats.Run(ctx, image,
		testcontainers.WithCmd(append([]string{"-c", imageConfigPath}, serverArgs...)...),
		testcontainers.WithFiles(testcontainers.ContainerFile{
			Reader:            strings.NewReader(config),
			ContainerFilePath: imageConfigPath,
			FileMode:          0o644,
		}),
		testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
			hostConfig.NanoCPUs = 1_000_000_000
			hostConfig.Memory = 512 << 20
		}),
		testbridge.NoPublish(),
		testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
	)
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatalf("start NATS on %s: %v", image, err)
	}
	address, err := testbridge.Address(ctx, ctr, testbridge.DefaultBridge)
	if err != nil {
		t.Fatalf("read the NATS container's address: %v", err)
	}
	return "nats://" + net.JoinHostPort(address, imageClientPort)
}
