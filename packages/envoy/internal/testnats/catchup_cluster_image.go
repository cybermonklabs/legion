//go:build natslive

package testnats

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
	"github.com/testcontainers/testcontainers-go"
	tcnats "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"github.com/sjawhar/envoy/internal/testport"
)

const imageMonitorPort nat.Port = "8222/tcp"

const hubImageTagVariable = "LEGION_TEST_NATS_IMAGE_2_15_4"

var catchupImagePorts = []nat.Port{imageClientPort, "6222/tcp", imageMonitorPort}

func init() { startCatchupImages = startCatchupImageMembers }

func startCatchupImageMembers(t testing.TB, image, authorization string) []catchupImage {
	t.Helper()
	members := startCatchupImageContainers(t, image, authorization)
	images := make([]catchupImage, len(members))
	for i, ctr := range members {
		images[i] = catchupImage{url: imagePortURL(t, ctr, imageClientPort, "nats"), monitor: imagePortURL(t, ctr, imageMonitorPort, "http")}
	}
	return images
}

func startCatchupImageContainers(t testing.TB, image, authorization string) []*tcnats.NATSContainer {
	t.Helper()
	image = declaredImage(t, image)
	local, err := localDaemon(context.Background())
	if err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	}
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
	containers := make([]*tcnats.NATSContainer, members)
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
		containers[i] = startCatchupImageMember(t, image, config, nw, i, local)
	}
	return containers
}

func declaredImage(t testing.TB, image string) string {
	t.Helper()
	if image != HubImage || os.Getenv("LEGION_TEST_IMAGES") == "" {
		return image
	}
	tag := os.Getenv(hubImageTagVariable)
	if tag == "" {
		t.Fatalf("the test's target loads images (LEGION_TEST_IMAGES) and names no tag of %s in %s, so Docker would pull it by its digest", HubImage, hubImageTagVariable)
	}
	return tag
}

func startCatchupImageMember(t testing.TB, image, config string, nw *testcontainers.DockerNetwork, i int, local bool) *tcnats.NATSContainer {
	t.Helper()
	publishOn := testport.LoopbackPorts
	if !local {
		publishOn = func(n int) (string, []int, error) { return "", make([]int, n), nil }
	}
	var refused []string
	before := func() string {
		if len(refused) == 0 {
			return ""
		}
		return "\nafter Docker refused, as in use:\n" + strings.Join(refused, "\n")
	}
	for range imageStartTries {
		host, ports, err := publishOn(len(catchupImagePorts))
		if err != nil {
			t.Fatalf("choose loopback ports to publish catch-up cluster member %s on: %v%s", memberName(i), err, before())
		}
		address := "Docker's default binding"
		if host != "" {
			address = fmt.Sprintf("%s ports %v", host, ports)
		}
		ready := left(t)
		ctr, err := tcnats.Run(context.Background(), image,
			testcontainers.WithCmd("-js"),
			tcnats.WithConfigFile(strings.NewReader(config)),
			network.WithNetwork([]string{memberName(i)}, nw),
			testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
				hostConfig.NanoCPUs = 1_000_000_000
				hostConfig.Memory = 512 << 20
				if host == "" {
					return
				}
				hostConfig.PortBindings = nat.PortMap{}
				for j, port := range catchupImagePorts {
					hostConfig.PortBindings[port] = []nat.PortBinding{{HostIP: host, HostPort: strconv.Itoa(ports[j])}}
				}
			}),
			testcontainers.WithWaitStrategyAndDeadline(ready, wait.ForLog("Server is ready").WithStartupTimeout(ready)),
		)
		if testport.AddressInUse(err) {
			refused = append(refused, fmt.Sprintf("%s: %v", address, errors.Join(err, testcontainers.TerminateContainer(ctr))))
			continue
		}
		testcontainers.CleanupContainer(t, ctr)
		if err != nil {
			t.Fatalf("start catch-up cluster member %s on %s at %s: %v%s", memberName(i), image, address, err, before())
		}
		return ctr
	}
	t.Fatalf("start catch-up cluster member %s on %s: Docker refused every one of %d published addresses as in use:\n%s", memberName(i), image, imageStartTries, strings.Join(refused, "\n"))
	return nil
}

func imagePortURL(t testing.TB, ctr *tcnats.NATSContainer, port nat.Port, scheme string) string {
	t.Helper()
	ctx := context.Background()
	info, err := ctr.Inspect(ctx)
	if err != nil {
		t.Fatalf("inspect the NATS container: %v", err)
	}
	if info.NetworkSettings == nil || len(info.NetworkSettings.Ports[port]) == 0 {
		t.Fatalf("the NATS container publishes no %s", port)
	}
	binding := info.NetworkSettings.Ports[port][0]
	host := binding.HostIP
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		if host, err = ctr.Host(ctx); err != nil {
			t.Fatalf("read the Docker daemon's host: %v", err)
		}
	}
	return scheme + "://" + net.JoinHostPort(host, binding.HostPort)
}
