//go:build natslive

package testnats

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

const imageMonitorPort nat.Port = "8222/tcp"

func init() { startCatchupImages = startCatchupImageMembers }

func startCatchupImageMembers(t testing.TB, image, authorization string) []catchupImage {
	t.Helper()
	nw, err := network.New(context.Background())
	if err != nil {
		t.Fatalf("make the Docker network of the catch-up cluster: %v", err)
	}
	// Cleanup runs in reverse order, so the network must outlive its members.
	t.Cleanup(func() {
		if err := nw.Remove(context.Background()); err != nil {
			t.Errorf("remove the Docker network of the catch-up cluster: %v", err)
		}
	})
	const members = 3
	routes := make([]string, members)
	for i := range members {
		routes[i] = fmt.Sprintf("%q", "nats-route://"+net.JoinHostPort(memberName(i), "6222"))
	}
	images := make([]catchupImage, members)
	for i := range members {
		config := fmt.Sprintf(`server_name: %q
http: %d
cluster {
  name: "envoy-test"
  listen: "0.0.0.0:6222"
  no_advertise: true
  routes: [ %s ]
}
`, memberName(i), imageMonitorPort.Int(), strings.Join(routes, ", ")) + authorization
		ready := left(t)
		ctr, err := tcnats.Run(context.Background(), image,
			testcontainers.WithCmd("-js"),
			tcnats.WithConfigFile(strings.NewReader(config)),
			network.WithNetwork([]string{memberName(i)}, nw),
			testcontainers.WithHostConfigModifier(func(config *container.HostConfig) {
				config.NanoCPUs = 1_000_000_000
				config.Memory = 512 << 20
			}),
			testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
		)
		testcontainers.CleanupContainer(t, ctr)
		if err != nil {
			t.Fatalf("start catch-up cluster member %s on %s: %v", memberName(i), image, err)
		}
		url, err := ctr.ConnectionString(context.Background())
		if err != nil {
			t.Fatalf("read the client URL of catch-up cluster member %s: %v", memberName(i), err)
		}
		images[i] = catchupImage{url: url, monitor: imageMonitorURL(t, ctr)}
	}
	return images
}

func imageMonitorURL(t testing.TB, ctr testcontainers.Container) string {
	t.Helper()
	ctx := context.Background()
	host, err := ctr.Host(ctx)
	if err != nil {
		t.Fatalf("read the Docker daemon's host: %v", err)
	}
	port, err := ctr.MappedPort(ctx, imageMonitorPort)
	if err != nil {
		t.Fatalf("read the published port of %s: %v", imageMonitorPort, err)
	}
	return "http://" + net.JoinHostPort(host, port.Port())
}
