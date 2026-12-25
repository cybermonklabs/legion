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
		images[i] = catchupImage{url: imagePortURL(t, ctr, imageClientPort, "nats"), monitor: imagePortURL(t, ctr, imageMonitorPort, "http"), config: catchupImageConfig(i, authorization)}
	}
	return images
}

func startCatchupImageContainers(t testing.TB, image, authorization string) []*tcnats.NATSContainer {
	t.Helper()
	image = declaredImage(t, image)
	publishOn, err := imagePublishing(context.Background())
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
	containers := make([]*tcnats.NATSContainer, catchupImageMembers)
	for i := range catchupImageMembers {
		containers[i] = startCatchupImageMember(t, image, catchupImageConfig(i, authorization), nw, i, publishOn)
	}
	return containers
}

const catchupImageMembers = 3

// catchupImageConfig is the configuration file of member i of an image catch-up cluster: its name,
// its monitoring port, its routes to the other members on the cluster's Docker network, and
// authorization, the accounts every member takes.
func catchupImageConfig(i int, authorization string) string {
	routes := make([]string, catchupImageMembers)
	for k := range catchupImageMembers {
		routes[k] = fmt.Sprintf("%q", "nats-route://"+net.JoinHostPort(memberName(k), "6222"))
	}
	return fmt.Sprintf(`server_name: %q
http: %d
cluster {
  name: "envoy-test"
  listen: "0.0.0.0:6222"
  no_advertise: true
  routes: [ %s ]
}
`, memberName(i), imageMonitorPort.Int(), strings.Join(routes, ", ")) + authorization
}

// imagePublishing is how an image member publishes its ports: on loopback ports of the test's host
// where the Docker daemon is local, and on the address the test reaches a remote daemon at, each
// port of Docker's choosing (publishingFor).
func imagePublishing(ctx context.Context) (func(n int) (string, []int, error), error) {
	provider, err := testcontainers.NewDockerProvider()
	if err != nil {
		return nil, err
	}
	defer func() { _ = provider.Close() }()
	host, err := provider.DaemonHost(ctx)
	if err != nil {
		return nil, err
	}
	return publishingFor(host)
}

// publishingFor is how a member publishes its ports where the Docker daemon is at daemonHost:
// loopback ports of the test's host for a local daemon, and the daemon's own address, of a name the
// first it resolves to, for a remote one, never every interface, where any host would reach the
// members' no_auth_user, which may read JetStream's replies.
func publishingFor(daemonHost string) (func(n int) (string, []int, error), error) {
	ip := net.ParseIP(daemonHost)
	if daemonHost == "localhost" || (ip != nil && ip.IsLoopback()) {
		return testport.LoopbackPorts, nil
	}
	if ip == nil {
		resolved, err := net.LookupIP(daemonHost)
		if err != nil || len(resolved) == 0 {
			return nil, fmt.Errorf("resolve the Docker daemon's host %q: %w", daemonHost, errors.Join(err, errors.New("no address")))
		}
		ip = resolved[0]
	}
	if ip.IsUnspecified() {
		return nil, fmt.Errorf("the Docker daemon's host %s names every interface, not one address to publish on", daemonHost)
	}
	address := ip.String()
	return func(n int) (string, []int, error) { return address, make([]int, n), nil }, nil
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

func startCatchupImageMember(t testing.TB, image, config string, nw *testcontainers.DockerNetwork, i int, publishOn func(n int) (string, []int, error)) *tcnats.NATSContainer {
	t.Helper()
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
		address := fmt.Sprintf("%s ports %v", host, ports)
		ready := left(t)
		ctr, err := tcnats.Run(context.Background(), image,
			testcontainers.WithCmd("-js"),
			tcnats.WithConfigFile(strings.NewReader(config)),
			network.WithNetwork([]string{memberName(i)}, nw),
			testcontainers.WithHostConfigModifier(func(hostConfig *container.HostConfig) {
				hostConfig.NanoCPUs = 1_000_000_000
				hostConfig.Memory = 512 << 20
				hostConfig.PortBindings = nat.PortMap{}
				for j, port := range catchupImagePorts {
					hostPort := ""
					if ports[j] != 0 {
						hostPort = strconv.Itoa(ports[j])
					}
					hostConfig.PortBindings[port] = []nat.PortBinding{{HostIP: host, HostPort: hostPort}}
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
